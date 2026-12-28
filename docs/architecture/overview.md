# Architecture overview

- **Status:** living document, updated with every architectural change
- **Last updated:** 2026-12-07

Servera turns one or more Linux servers into a Railway-like platform: push code or pick
an image, get running services with domains, TLS, private networking, databases, backups
and logs. It is self-hosted only.

## Components

```
                    ┌──────────────────────────── control plane ───────────────────────────┐
  browser / CLI ──▶ │ servera-server (Go)                                                    │
  / MCP agent       │  • REST API /api/v1 + embedded dashboard (React)                       │
                    │  • auth (sessions, API tokens), RBAC, audit log                         │
                    │  • deployer: build → deploy → health → switch traffic                  │
                    │  • planner: computes each node's desired state                         │
                    │  • scheduler: cron services, backups, retention; auto-deploy poller    │
                    │  • hub: one WebSocket per node agent                                    │
                    │                       │                                                │
                    │             PostgreSQL (servera-db): the single source of truth        │
                    └──────────────────────────────────▲─────────────────────────────────────┘
                                                       │ agent dials out (WebSocket, token auth)
             ┌──────────────────────── every node ─────┴──────────────────────────────────────┐
             │ servera-agent (Go)                                                             │
             │  • converges Docker to the desired state (containers, networks, volumes)      │
             │  • health checks, crash/OOM detection, CPU/memory stats                       │
             │  • builds with BuildKit (Railpack or Dockerfile)                               │
             │  • configures the edge proxy; answers on-demand TLS "ask" locally              │
             │  • backups/restores (pg_dump, mysqldump, mongodump, RDB), log streaming        │
             │  • interactive exec for `servera ssh` / `connect` via the control plane        │
             │                                                                                │
             │ servera-edge (Caddy)  ports 80/443, automatic HTTPS, routes → containers       │
             │ servera-buildkit      image builds                                             │
             │ Docker Engine         workloads: srv-<service>-<deployment>-<replica>          │
             └────────────────────────────────────────────────────────────────────────────────┘
```

## Data model

```
workspace ─┬─ members (owner/admin/member/viewer)
           └─ project ─┬─ environment (production, staging, …)
                       └─ service ── service_instance (per environment: config JSON, node)
                                       ├─ variables (encrypted; service or shared; ${{Svc.VAR}} references)
                                       ├─ deployments (frozen config + encrypted resolved env + image)
                                       ├─ domains (generated or custom, target port)
                                       ├─ volumes (pinned to a node)
                                       └─ backups (location, size, sha256)
```

Every mutating API call is authorized against the workspace role and written to `audit_log`.

## Reconciliation model

The control plane never tells an agent "start container X". It sends the **complete desired
state** of the node (networks, volumes, workloads with a config hash, routes). The agent
converges to it: creates missing objects, replaces containers whose hash changed, removes
managed objects that are no longer desired. It does this on every change and every 30
seconds, and the control plane re-sends the state every 15 seconds.

Consequences:
- Lost messages, agent restarts and control-plane restarts are harmless.
- Workloads keep running and the proxy keeps serving the **last known good routes** while
  the control plane is unreachable.
- Manual changes on a host (a deleted container) are repaired automatically.
- Imperative work (builds, backups, log streams) uses request/response messages with ids.

## Deployment pipeline

```
[waiting] ─▶ queued ─▶ building ─▶ [pre-deploy command] ─▶ deploying ─▶ active
    │           │          │                                   │
 skipped        └──────────┴──────── failed / cancelled ◀──────┘   (the previous deployment keeps serving)
```

A push to a service that waits for CI starts as `waiting` until the commit's GitHub checks pass,
and ends as `skipped` when one fails or a newer push replaces it (guides/github.md, Wait for checks).

1. **Claim** the oldest queued deployment (`FOR UPDATE SKIP LOCKED`); cancel older queued ones.
2. **Place** it: a service with a volume stays on the volume's node; otherwise the current node
   or the least-loaded online node.
3. **Resolve variables** (shared + service + Servera-provided, references expanded) and freeze
   them, encrypted, into the deployment. Changing a variable affects the next deploy only.
4. **Build** on the node: shallow clone of the exact commit, Railpack or Dockerfile via BuildKit,
   image loaded into the node's Docker. Prebuilt images are pulled instead.
5. **Pre-deploy command** (migrations), or else the `release:` line of the `Procfile` that Railpack built the version from, in a one-off container on the environment network.
6. **Deploy**: new containers start next to the old ones (zero downtime). Services with a
   volume stop the old container first, so two database processes never share a data directory. Services that
   share a volume (ADR 0138) each do that for themselves.
   A database image is checked against the data before that (ADR 0027): one that cannot open it
   fails the deployment while the old container still runs. If the new container still does not
   become healthy, the deployment that was live is restored (a new deployment with trigger
   `restore`, its image and settings unchanged; the data was not touched) and
   `deployment.restored` is sent. A failed restore is not retried.
7. **Health**: HTTP health path → 2xx, else TCP port open, else running for 3 s.
8. **First visit** ([ADR 0105](../adr/0105-the-first-visitor.md)): the agent of the new containers'
   server opens the pages people open most on both versions, inside the environment's network, and
   looks for secrets anybody could read. A page that worked and is broken ends the deployment as
   failed (`check` on it says why); a check that cannot be made is skipped. Not for a first
   deployment, a service with a volume or without a domain, functions and cron jobs. The agents
   count the pages from the proxy's access log, in memory; `service_pages` keeps the counts.
9. **Switch**: the deployment becomes active, routes move to it, the previous one drains for
   `drainSeconds` and is removed.

## Networking

- One Docker bridge network per environment per node: `servera-env-<environment id>`.
  Services of different projects/environments cannot reach each other.
- Private DNS names on that network: `<service>` and `<service>.servera.internal`, plus
  `<service>.railway.internal` in projects imported from Railway
  ([ADR 0068](../adr/0068-railway-names-for-imports-only.md)).
- The names belong to the service's **address holder** ([ADR 0028](../adr/0028-stable-service-addresses.md)),
  not to its containers: a small container per service and node with an address pinned for its
  life, which forwards every TCP and UDP port in the kernel to the replicas that serve now (on this
  node, or on another through the mesh). Deploys, restarts, rebuilds and moves change only where it
  forwards, so a name never stops resolving and never changes address, whatever a client caches.
  While nothing runs (the moment a database restarts) a connection is refused at once and the
  client's retry reaches the same address. Creating a service pushes every node its desired state,
  so the holders exist, and the name resolves, before the first container starts on any node. `scripts/client-matrix-test.sh` checks this with
  long-running clients in Node, Bun, Python, Go and Java, and nginx.
- `servera-edge6`, with IPv6 only and the edge alone on it, where a server has a public IPv6 address: visitors over IPv6
  then come with their own address ([ADR 0136](../adr/0136-visitors-over-ipv6.md)).
- The edge proxy and the agent join every environment network on their node to route and
  health-check. The proxy's admin API listens on a **unix socket**, never on a network, so
  workloads cannot reconfigure it.
- Multi-node: a WireGuard mesh (`servera0`, `10.127.0.N`) between nodes; each environment network gets a
  routable /24 from its node's `10.(128+N).0.0/16`; a firewall chain admits mesh traffic into an
  environment only from the same environment on other nodes; per-node TCP proxies give remote services
  their private names. See [ADR 0011](../adr/0011-multi-node.md) and [Several servers](../guides/servers.md).

## Durability

See [ADR 0007](../adr/0007-data-durability.md). Today:
- Database templates enable **daily logical backups** by default (14-day retention).
- Manual backups, one-click restore with a **checksum check** and an automatic **safety backup**
  taken before every restore.
- Deleting a database service or a project takes a **final backup first**; if it fails, nothing
  is deleted, and the dashboard says why and offers to delete without that backup. Services and
  volumes are soft-deleted.
- Backups are written to a temporary file, fsynced and linked into place; an existing backup
  is never overwritten.
Next: continuous WAL archiving + point-in-time recovery, off-site copies (S3/SFTP), replicas
with failover, automated restore drills.

## Security

The [security model](security.md) lists the trust boundaries and the controls behind each one
(builds, control plane, runtime) with the tests that check them.

## Repository layout

| Path | Contents |
|---|---|
| `cmd/servera-server`, `cmd/servera-agent`, `cmd/servera` | binaries (control plane, node agent, CLI + MCP server) |
| `internal/cli` | `servera` CLI and its MCP server; clients of the public API ([ADR 0012](../adr/0012-cli-and-mcp.md)) |
| `internal/server` | API, store (all SQL), hub, planner, deployer, scheduler, auto-deploy |
| `internal/agent` | runtime (Docker), builder (BuildKit/Railpack), edge (Caddy), ops (logs, backups) |
| `internal/protocol`, `internal/wire` | agent ↔ control plane messages and transport |
| `internal/model` | service configuration types and validation |
| `internal/db/migrations` | SQL migrations (embedded) |
| `web/` | dashboard (React, embedded into the server binary) |
| `deploy/` | Dockerfile, local development stack |
| `scripts/` | dev helpers, end-to-end tests (smoke, durability, multi-node, CLI/MCP) |
| `docs/` | documentation, embedded into the CLI for `search-docs` / `fetch-docs` |
