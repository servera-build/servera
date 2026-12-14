# Roadmap

Servera is a production product, not a prototype. Every milestone ships something that is
tested, secure by default, observable, documented and upgradeable. Milestones are ordered so
that each one builds on finished work; nothing is "fixed later".

Development is **local-first**: everything up to M11 is built and tested on a developer
machine (Docker + an Ubuntu VM that mirrors production). The production server is bought
only when we are ready to migrate real projects (M12).

Status: ✅ done · 🚧 in progress · ⏳ next · ○ planned

---

## Product principles

1. **Self-hosted only.** Servera is software you install on your own servers. There is no
   hosted Servera Cloud. A single installation can still have many users and teams.
2. **No data loss.** Durability beats convenience and speed. Every piece of state (databases,
   volumes, the control plane itself) has replication and/or off-site backups, restores are
   tested automatically, and destructive actions are guarded and reversible where possible.
3. **Scales with the hardware you add.** Start on one server; add nodes at any time (scale out),
   move services and volumes between nodes, or move to a bigger server (scale up) without
   redesign or downtime for the platform.
4. **Railway-class experience.** Push-to-deploy, one-click databases, domains with automatic TLS,
   and a dashboard that is better designed than the one it replaces.

---

## Definition of done (applies to every milestone)

A milestone is done only when all of these hold:

- **Tested:** unit tests, integration tests against real dependencies (Docker, Postgres), and
  end-to-end tests for user-facing flows. CI is green.
- **Secure by default:** threat model updated; no secrets in logs; least privilege; inputs
  validated; dependencies scanned.
- **Observable:** structured logs, metrics and health endpoints for every new component.
- **Recoverable:** state that matters is backed up and restore is tested.
- **Upgradeable:** schema migrations are forward-only and expand/contract (each release works on the next one's schema), and upgrades are tested from every earlier release ([ADR 0021](adr/0021-upgrade-compatibility.md)).
- **Documented:** user docs, operator docs and ADRs for decisions that are hard to reverse.

---

## Current state (2026-12-13): public preview, v0.1.0-rc.14

The repository is public under Apache-2.0, release candidates are published with signed images, and
a staging installation runs on a real server. The work covers most of M1-M11; each milestone below
lists what is done (✅) and what remains.

- ✅ Control plane: projects, environments (with copy), services, per-environment config,
  encrypted variables with references, deployments with logs, domains, volumes, backups,
  users/sessions/API tokens, RBAC, audit log
- ✅ Node agent: desired-state reconciliation, health checks, crash/OOM detection, metrics,
  builds (Railpack/Dockerfile via BuildKit), edge configuration, log streaming, backups/restores
- ✅ Zero-downtime deploys, rollback/redeploy, cancel, pre-deploy commands, cron services
- ✅ Databases (Postgres, Valkey/Redis, MySQL, MongoDB) with daily backups by default,
  restore with checksum + safety backup, final backup before delete
- ✅ Auto-deploy on new commits (polling, works without a public URL)
- ✅ Railway importer: plan preview and import of every environment, each with its own services and branches (services, settings, variables with
  references, domains, volumes, databases with their credentials) + database data import from a URL
  ([guide](guides/import-from-railway.md))
- ✅ Database tab: browse and edit Postgres, MySQL and MariaDB tables, MongoDB documents and Redis
  keys, read-only queries by default, health findings with fixes, Postgres extensions
  ([guide](guides/databases.md), [ADR 0026](adr/0026-database-browser.md)); ○ PgBouncer connection pooling;
  🚧 high availability: Postgres with a standby and automatic takeover (beta), MySQL and MongoDB next
  (M12.5)
- 🚧 Database images ([ADR 0027](adr/0027-database-images.md)): ✅ Servera's PostgreSQL 16/17/18
  images with ~95 extensions, built, tested and signed per release; ✅ version choice and a stable
  collation for new databases; ✅ declared extensions (loaded at start when needed, created after each
  deploy, in `servera.ts` too); ✅ rebuilds (image family, major upgrade, collation) with verification,
  Roll Back and Finish, and image updates; ✅ custom images with compatibility checks; ✅ Valkey bundle with data checks; ✅ MySQL and MariaDB LTS releases with in-place upgrades and data checks; ✅ pinned images, image updates and the version catalog with end-of-support warnings ([ADR 0029](adr/0029-pinned-images-and-version-catalog.md)); ○ MongoDB
  versions
- ✅ Moving from Railway: the move kept with the project, verified data copies of Postgres, MySQL,
  MariaDB, Redis and MongoDB (rows counted on both sides), a guided cutover (pause Railway's apps, last copy, DNS through Cloudflare, certificates)
  with Move Back ([ADR 0025](adr/0025-moving-from-railway.md)); ○ continuous replication until the
  switch for large databases; ○ automated volume copy of apps
- ✅ Dashboard: projects, Railway-style canvas, service panel (deployments, live build/runtime logs, a terminal into the container,
  variables with references suggested as they are typed, metrics, settings, domains, volumes, backups, data import),
  environments, shared variables, connection lines between services, undeployed-change states, observability dashboards per environment, a central searchable log store per environment, nodes, ⌘K palette, Railway import wizard, dark/light themes
- ✅ Off-site backups (SFTP / S3, age-encrypted) with recovery key, continuous WAL archiving and
  point-in-time recovery for Postgres into a new service ([backups guide](guides/backups.md))
- ✅ Daily control-plane database backups and a tested disaster-recovery runbook
  ([disaster recovery](guides/disaster-recovery.md))
- ✅ Installer for Ubuntu 24.04/26.04 ([installation guide](guides/installation.md)); tested on a fresh
  VM and on a real server (staging)
- ✅ GitHub App via one-click manifest flow: private repositories, verified webhooks with watch paths,
  commit statuses, repository listing ([GitHub guide](guides/github.md))
- ✅ Starting a project from one palette: a GitHub repository (the GitHub App's, or a pasted URL), a
  database, a template, a Docker image, a bucket, an import from Railway or an empty project
  ([guide](guides/new-project.md))
- ✅ Templates: n8n, Uptime Kuma, Umami, Metabase, Gitea, Ghost, WordPress, Directus, Vaultwarden,
  NocoDB and GlitchTip with the databases they need, wired by references
  ([ADR 0030](adr/0030-stacks.md)); ✅ each a Compose file in `templates/`, tested on every change
  ([ADR 0040](adr/0040-templates-as-compose-files.md)); ✅ from the CLI (`servera add -t`) and the
  MCP tools; ○ a larger catalog (~40 apps people ask for); ○ save a project as a template
- ✅ Pull request previews: an environment per open pull request of the same repository, empty
  databases with new passwords, its own domains, deleted on close; webhook and polling, a limit,
  commit statuses and a pull request comment ([ADR 0041](adr/0041-pull-request-previews.md),
  [guide](guides/previews.md)); ○ previews for forks after approval; ○ variables kept out of previews;
  ○ seeding a preview from a chosen backup
- ✅ Importing a Docker Compose file: ordinary services, managed databases, previewed on a canvas
  ([ADR 0038](adr/0038-docker-compose-import.md), [guide](guides/compose.md))
- ✅ One stable private name and address per service across deploys, restarts and moves, checked
  with long-running clients ([ADR 0028](adr/0028-stable-service-addresses.md))
- ✅ Canvases laid out by how requests flow, with Arrange
- ✅ Multi-node: join command, WireGuard mesh with routed subnets and cross-node isolation, proxies for
  private names across nodes, edge routing to any node, placement, cordon/drain, moving services and
  volumes with checksummed transfer ([multi-node guide](guides/multi-node.md), [ADR 0011](adr/0011-multi-node.md))
- ✅ `servera` CLI with Railway's commands and flags (device login, `up` from a local directory,
  logs, variables, `run`/`shell`, `ssh`/`connect` into containers, domains, volumes, backups, PITR,
  `api`) and a local MCP server with Railway's tool names plus Postgres tuning tools
  ([CLI guide](guides/cli.md), [MCP guide](guides/mcp.md), [parity matrix](research/railway-cli-mcp-parity.md),
  [ADR 0012](adr/0012-cli-and-mcp.md))
- ✅ An Agents page with a set-up prompt for AI agents, a CLI installer served by every installation,
  and `mcp install` for Claude Code, Cursor, VS Code, Codex, Gemini CLI and Windsurf ([guide](guides/agents.md))
- ✅ TCP proxies with Railway's variables and `*_PUBLIC_URL` connection strings ([guide](guides/tcp-proxy.md));
  ✅ TLS for databases, with a certificate clients can verify and Require TLS
  ([ADR 0037](adr/0037-tls-for-tcp-proxies.md))
- ✅ HTTP logs with request IDs, request/error-rate/latency metrics ([guide](guides/http-logs.md))
- ✅ Webhooks (Slack, Discord, signed JSON) for deploy, crash, OOM, backup and monitor events, with
  names, custom headers and per-environment scope, and metric monitors ([alerts guide](guides/alerts.md))
- ✅ Project settings pages: environments (add, rename, delete), project-only tokens for CI and AI
  agents, a Danger Zone for services and the project ([experience design](design/experience.md))
- ✅ Database password rotation with dependent redeploys ([guide](guides/database-passwords.md))
- ✅ File browse/download for services and volumes from the CLI
- ✅ Config as code: typed `servera.ts` (or `servera.json`) and `railway.json` ([guide](guides/config-as-code.md))
- ✅ Scoped API tokens with revocation ([guide](guides/api-tokens.md))
- ✅ Automated restore drills (weekly, off-site copy first, alert on failure) ([backups](guides/backups.md#restore-drills))
- ✅ Stored metrics history (7 days) for nodes and services
- ✅ Notification channels (Slack, Discord, Telegram, email, webhook) and platform alerts
- ✅ Signed multi-arch release images, CLI release binaries, upgrades with database backup and automatic
  rollback ([upgrading](guides/upgrading.md), [ADR 0015](adr/0015-releases-and-upgrades.md))
- ✅ Build isolation: escaping symlinks removed, scoped Git credentials, per-service caches, private
  BuildKit ([ADR 0016](adr/0016-build-isolation.md))
- ✅ Security hardening from the first review: setup token, outbound request guard (SSRF), sign-in
  limits per address and account, session lifetime, CLI login phishing protection, scoped
  installation endpoints, container limits, CSP ([security model](architecture/security.md))
- ✅ Buckets: S3-compatible object storage on Garage, one bucket and key per environment, hourly
  encrypted off-site copies with restore ([guide](guides/buckets.md), [ADR 0017](adr/0017-object-storage.md))
- ✅ Language guides with tested examples: Node, Python, Go, PHP, Ruby, Java, Rust, static,
  Dockerfile ([languages](guides/languages.md), `scripts/languages-test.sh`)
- ✅ Experience redesign: black-and-white visual language, sidebar window, Overview, inspector with an
  Overview section, System Settings–style settings ([experience design](design/experience.md))
- ⏳ Next: shared certificates across nodes, network/DNS logs

## Road to 1.0

Servera is an open-source alternative to Railway for anyone who runs their own servers. 1.0 is
the release people can bet a business on: what it does, it does reliably, and upgrading never
loses data. The release candidates move toward it on four tracks; 1.0 ships when every ○ below is ✅.

**Reliability**
- ✅ Upgrades from the previous release tested on every release (`scripts/upgrade-path-test.sh`);
  ○ from every earlier 1.x once 1.0 is out
- ○ Highly available Postgres out of beta: a long run under load, and the three-node nemesis on the
  dev stack (M12.5 step 2)
- ○ Control-plane Postgres major-version upgrades
- ○ An external security review, and its findings fixed

**Adoption**
- ✅ One-command install, checked on Hetzner, DigitalOcean and Vultr
- ○ A documentation site built from `docs/`, searchable
- ○ A short demo of the first deploy, from install to a running app

**Breadth**
- ✅ GitLab and Gitea/Forgejo as well as GitHub: the repository picker, private builds, deploys on
  push and commit statuses ([guide](guides/git-servers.md), [ADR 0044](adr/0044-gitlab-gitea-forgejo.md))
- ✅ Merge request previews and Wait for CI on GitLab, Gitea and Forgejo
  ([ADR 0045](adr/0045-previews-and-ci-on-every-git-host.md))
- 🚧 25 or more templates, most from contributors: 33 today, 13 of them from contributors
  ([templates/README.md](../templates/README.md))
- ○ Sign-in through an identity provider (OIDC) for teams

**Community**
- ✅ Contributors' pull requests reviewed and tested end to end ([CONTRIBUTING.md](../CONTRIBUTING.md))
- ✅ Good first issues open for newcomers: twelve templates; ○ guides
- ○ GitHub Discussions for questions
- ○ A regular release cadence

From 1.0 on, the API (`/api/v1`), the CLI's commands and flags, `servera.ts` and the template format
change only in ways that keep working, and anything to remove is deprecated for a release first.

---

## M0: Research and decisions ✅

- ✅ Analysis of the Railway workload and bill that started the project (kept private)
- ✅ Server and OS selection (ADR [0001](adr/0001-hosting-provider.md), [0002](adr/0002-operating-system.md))
- ✅ Competitive landscape ([competitive-landscape.md](research/competitive-landscape.md))
- ✅ Component evaluation ([component-evaluation.md](research/component-evaluation.md))
- ✅ Railway feature and data-model map ([railway-feature-map.md](research/railway-feature-map.md))
- ✅ Architecture overview ([architecture/overview.md](architecture/overview.md))
- ✅ Core ADRs 0003-0009 (stack, orchestration, edge/TLS, builds, durability, state, networking)
- ✅ License: Apache-2.0 ([ADR 0010](adr/0010-license.md))
- ✅ Threat model v1 ([security model](architecture/security.md))
- ○ Product name/domain registration

**Exit:** all core ADRs accepted; architecture overview reviewed.

## M1: Engineering foundation

- Monorepo layout, Go workspace, web app workspace, shared API schema
- CI: lint, unit and integration tests, build, container images, SBOM, dependency and secret scanning
- Local dev environment: one command brings up the control plane, an agent, the edge proxy,
  a registry and a builder on Docker; an Ubuntu 26.04 VM acts as a "remote node"
- Release process: semantic versioning, signed artifacts, changelog
- Contributor docs: `CONTRIBUTING.md`, code style, commit conventions, `SECURITY.md`

**Exit:** a fresh clone runs the full stack locally with one command, CI enforces quality gates.

## M2: Node agent and container runtime

- Agent enrollment with one-time join token → mTLS identity; agent dials out to the control plane
- Container lifecycle: create, start, stop, replace (zero-downtime), restart policies, resource limits
- Volumes: create, attach, resize, usage reporting
- Health checks, crash detection, OOM detection, event stream to the control plane
- Log shipping and metrics collection per container
- Reconciliation: the agent converges to the desired state it receives, survives restarts and network loss

**Exit:** the control plane can run, update and roll back a container on a remote node without downtime.

## M3: Control plane

- Data model: workspace → project → environment → service → deployment; volumes; variables
- Users, teams, roles (owner/admin/member/viewer), API tokens, sessions; ✅ two-step sign-in with
  recovery codes, password changes, session list and recovery on the server
  ([guide](guides/account-security.md), [ADR 0034](adr/0034-account-security.md)); ○ passkeys
- ✅ Workspaces: switch, create, rename, delete, move projects between them, and an installation
  administrator apart from workspace owners ([guide](guides/workspaces.md),
  [ADR 0042](adr/0042-workspaces.md)); ✅ members and invitations by link or email
  ([ADR 0043](adr/0043-workspace-members-and-invitations.md)); ○ more than one installation administrator
- Desired-state store and scheduler (which node runs what): node capacity, placement rules,
  draining a node, moving services and volumes between nodes
- Control-plane state is replicated and backed up; the platform survives the loss of any single node once there are three or more
- Durable job queue for builds, deploys, backups
- Variables: service, shared, references (`${{Postgres.DATABASE_URL}}`), encrypted at rest
- Environments: create, clone, delete; staged changes and "deploy" commit model
- Audit log for every mutating action
- Public API (versioned) that the dashboard, CLI and MCP server all use

**Exit:** every operation available through the API, authorized, audited and covered by tests.

## M4: Build pipeline

- GitHub App: install, repo access, push and PR webhooks, commit statuses
- Builders: Railpack (zero-config), Dockerfile, static sites ([ADR 0048](adr/0048-static-builder.md)), prebuilt image (public and private registries)
- Monorepo support: root directory, watch paths
- Build cache, build logs streamed live, build timeouts and resource limits
- Internal registry with garbage collection
- Deploy on push, wait-for-CI, manual deploys, rollbacks, pre-deploy commands

**Exit:** pushing to GitHub builds and deploys any of our 12 current projects locally.

## M5: Networking and edge

- Edge proxy with automatic TLS; generated domains (`<service>.<base-domain>`)
- 🚧 Custom domains with on-demand certificates; ✅ DNS and certificate checks with the record to create ([guide](guides/domains.md)); ✅ set up through Cloudflare's API with Move Back ([ADR 0023](adr/0023-cloudflare-dns.md)); ○ bring your own Domain Connect template (no stored DNS credential, approval on the provider's screen; after M12); ○ other DNS providers' APIs; wildcard support
- Private networking between a project's services with internal DNS names
- Cross-node encrypted mesh
- ✅ TCP proxies for databases and non-HTTP services ([guide](guides/tcp-proxy.md))
- ✅ HTTP access logs and request metrics ([guide](guides/http-logs.md))
- 🚧 Abuse protection at the edge: ✅ header and idle timeouts against slow clients
  ([guide](guides/domains.md#limits-at-the-edge)); ○ per-address request limits

**Exit:** a service is reachable on a custom domain with valid TLS and talks privately to its database on another node.

## M6: Data services and backups

- One-click Postgres, MySQL, Redis, MongoDB with sensible defaults and volumes
- ✅ Continuous WAL archiving and point-in-time recovery for Postgres; ✅ binlog-based for MySQL and
  MariaDB ([ADR 0036](adr/0036-mysql-point-in-time-recovery.md))
- Optional replicas on another node with automatic failover (high availability)
- Scheduled backups to S3-compatible storage / SFTP (Hetzner Storage Box), 3-2-1 policy, retention, encryption
- ✅ One-click restore into the same or a new service; ✅ restore drills run automatically and alert on failure
- ✅ Backups of app volumes, scheduled, off-site and restorable ([ADR 0035](adr/0035-volume-backups.md));
  ○ snapshots where the disk supports them; ○ incremental backups for large volumes
- Guard rails: soft delete with a grace period for services, volumes and databases; confirmation
  and automatic final backup before any destructive action

**Exit:** a node is destroyed in a drill; its databases fail over or are restored to the last
second (RPO ≈ 0 with replicas, minutes without) from off-site storage.

## M7: Observability and alerting

- ✅ Logs: deploy, build, HTTP (in memory, 24 h) with search and filters; ⏳ retention/archiving
- ✅ Metrics: CPU and memory per service, CPU/memory/disk/load per node, stored per minute for 7 days
  (✅ HTTP metrics 24 h); ⏳ network throughput
- ✅ Monitors and alerts through project webhooks and installation-wide channels: Slack, Discord, Telegram,
  email, signed webhooks ([alerts](guides/alerts.md))
- ✅ Platform alerts: node offline, disk low, memory pressure, failed control-plane backup
- Platform self-monitoring: control plane, agents, edge, disks, RAID, backups

**Exit:** a crashing service, a full disk or a failed backup raises an alert within a minute.

## M8: Dashboard

- Design system based on the reference designs (to be provided)
- Project canvas, service panels, deployments, variables, domains, metrics, logs, settings
- Real-time updates, keyboard navigation, accessibility (WCAG 2.2 AA)
- Onboarding: first project from a GitHub repo in under two minutes (✅ the new-project palette
  deploys a repository, an image or a template in one step); ✅ welcome steps after setup and a
  setup checklist on Projects, read from the real state
- ✅ Brand mark, favicon and app icons, with the opening animation and loader ([ADR 0024](adr/0024-brand-mark.md))
- ○ GitHub as "Connect GitHub": one button that creates this installation's private GitHub App
  and goes straight on to installing it, in words that say what happens (a self-hosted server
  cannot share one central app, so each installation registers its own); today it reads as
  "Create GitHub App" and stops after creation

**Exit:** every M2-M7 capability is usable from the dashboard; usability-tested with real projects.

## M9: CLI, config as code and agent tooling

- ✅ CLI: login, link, up, deploy, logs, variables, run commands with project env, shell into service,
  database shells, backups, PITR; command names and flags follow the Railway CLI
- ✅ MCP server for AI agents, backed by the public API (local stdio, Railway tool names)
- ✅ Scoped API tokens (projects, role ceiling, expiry), listing and revocation ([guide](guides/api-tokens.md))
- ✅ Config as code: `servera config pull/plan/apply` with `servera.json`, and `railway.json`/`railway.toml`
  honoured at build time ([guide](guides/config-as-code.md), [ADR 0013](adr/0013-config-as-code.md))
- ✅ `service files` / `volume files` browse and download
- ⏳ Webhooks ✅ (see M7), API SDK (its OpenAPI document grows one route group at a time,
  [ADR 0046](adr/0046-openapi-from-declared-routes.md); services, deployments and databases are
  in it, and each installation serves it at `/api/v1/openapi.json`)
- Remaining Railway CLI/MCP gaps are tracked in the [parity matrix](research/railway-cli-mcp-parity.md)

**Exit:** an AI agent can create, deploy and debug a project end to end with the MCP server.

## M10: Railway importer

- Read a Railway project through Railway's public API: services, sources, build/deploy settings,
  variables and references, domains, volumes, cron, health checks, replicas
- Recreate it in Servera with a dry-run diff before applying
- Data migration: Postgres (`pg_dump`/`pg_restore` or logical replication for near-zero downtime),
  MySQL, Redis, MongoDB, volume contents
- Guided DNS cutover and rollback plan

**Exit:** a full Railway project with a database is imported, verified and cut over with minimal downtime.

## M11: Installer and operations

- ✅ One-line installer for Ubuntu 24.04/26.04 LTS (single node), join command for extra nodes;
  ✅ offline installs and internal TLS; ✅ tested on a fresh Ubuntu 26.04 VM (`scripts/vm-install-test.sh`)
- ✅ Host bootstrap and hardening: SSH keys only, firewall, unattended upgrades, Docker, RAID and SMART
  alerts ([Disks](guides/disks.md)); ✅ Hetzner production guide ([guide](guides/hetzner.md))
- ✅ Servera self-upgrade with rollback; ✅ control-plane backup and disaster-recovery runbook
- ✅ Upgrade compatibility ([ADR 0021](adr/0021-upgrade-compatibility.md)): expand/contract migrations
  checked in CI, upgrades apply the new stack definition, latest version by default, update notice in
  the dashboard, upgrade test from every earlier release with an app probed throughout, CHANGELOG with
  upgrade notes
- ○ Upgrades without restarting the edge (Caddy) when its definition changes
- ○ Control-plane Postgres major-version upgrades (18 → 19)
- ✅ One-click upgrades from the dashboard ([ADR 0022](adr/0022-one-click-upgrades.md)): upgrader
  container started by the agent, progress that survives the restart, owner password and the
  release's own images by digest, worker nodes upgraded one at a time; ○ later, optional automatic
  patch upgrades in a maintenance window
- Operator documentation

**Exit:** a clean Ubuntu VM goes from zero to a working Servera in one command; upgrade and DR drills pass.

## M12: Production rollout (our own projects)

- 🚧 Buy the server: AX42-1 in FSN1 ordered 2026-12-08, Storage Box BX11 in HEL1 ([ADR 0001](adr/0001-hosting-provider.md))
- Install with the M11 installer, configure off-site backups
- Migrate projects in waves, lowest risk first: static/stateless → apps with databases → critical
- Run each wave in parallel with Railway until verified; cut DNS; decommission on Railway
- Post-migration review: costs, incidents, lessons

**Exit:** all projects run on Servera; the Railway subscription is cancelled.

## M12.5: Resilience across nodes 🚧

Adding servers should mean a lost server does not take the apps down, not only more capacity.

- ✅ **Step 1: stateless services survive the loss of a node** ([ADR 0031](adr/0031-surviving-a-node-loss.md)):
  ✅ image copies between nodes over the mesh, moves and drains run the same image
  (`scripts/image-copy-test.sh`); ✅ replicas spread across nodes (`scripts/replica-spread-test.sh`);
  ✅ a silent node unrouted after 15 s and dropped after 45 s; ✅ a lost node's stateless services run
  again elsewhere from their image copy (`scripts/node-loss-test.sh`); ✅ image garbage collection
  every 6 hours (`scripts/image-gc-test.sh`); ✅ where each replica runs, in the service panel;
  ✅ deleted volumes and the copies moves leave removed a day later
  ([ADR 0039](adr/0039-removing-deleted-volumes.md), `scripts/volume-gc-test.sh`)
- 🚧 **Step 2: highly available Postgres** ([ADR 0032](adr/0032-postgres-high-availability.md),
  [guide](guides/high-availability.md)): ✅ a standby on another node, synchronous with a fallback
  that never blocks the database (`scripts/standby-test.sh`); ✅ confirmed takeover when the
  database's server is lost, no acknowledged commit lost, fenced when the server returns
  (`scripts/failover-test.sh`); ✅ point-in-time recovery to times after a takeover (a base backup on
  the new server at once); ✅ recovery to times before a takeover from off-site copies, the standby's
  own archive filling what the lost node never shipped (`scripts/takeover-pitr-test.sh`); ✅ the
  standby following the database's image, settings and extensions, in PostgreSQL's order
  (`scripts/standby-follow-test.sh`); 🚧 automatic takeover with three or more nodes, or two and a
  witness ([ADR 0033](adr/0033-automatic-takeover.md)): ✅ the protocol and its register checked
  with TLA+ (`scripts/tla-check.sh`, in CI); ✅ the register, the guard and the command gate in Go,
  in a deterministic fault simulation (`internal/takeover`, in CI); ✅ the agents' voters on the
  mesh, the guard on real Postgres, the control plane's takeover and the dashboard switch
  (`scripts/takeover-test.sh`: power cut, server cut off, standby lost, agent restart); ○ the
  takeover, with a three-node nemesis on the dev stack; ✅ on real servers (`scripts/takeover-real-test.sh`:
  three providers in three countries, power cuts and network cuts, three runs in a row); 🚧 72 hours
  under load, with a random nemesis on those servers (`scripts/takeover-soak-test.sh`, running)
- ○ **Step 2b: highly available MySQL/MariaDB and MongoDB**, after Postgres leaves beta, each with
  its own ADR. MySQL and MariaDB: a semi-synchronous replica that never falls back to asynchronous
  on its own, the fallback decided through the takeover register as Postgres's is. MongoDB: a replica
  set spread over the nodes, with an arbiter on a witness and majority writes; its own election
  decides, not the register. Redis/Valkey is left out: its replication is asynchronous, it cannot
  promise to keep acknowledged writes, and it mostly holds caches
- ○ **Step 3: replica autoscaling** by CPU and memory, within limits the person sets

**Exit:** killing any node other than the control plane's leaves stateless services answering (with
replicas) or back within minutes (without), and Postgres with a replica fails over without data loss.

## M13: Scale-out drill

- Add a second node (e.g. a Hetzner Server Auction box) to the production installation
- Move services and a volume between nodes, add a database replica, drain a node for maintenance
- Simulate the loss of a node and verify recovery against the documented RPO/RTO

**Exit:** scale-out and failure recovery are proven on real hardware, not only in tests.

## M14: Open-source release 🚧

- ✅ License chosen and applied (Apache-2.0); ✅ DCO sign-off, no CLA ([CONTRIBUTING.md](../CONTRIBUTING.md))
- ✅ Repository public (2026-12-09), history cleaned of private data first
- ✅ Guides for the major languages and frameworks, and the "move from Railway" guide; ○ docs site
- ✅ README for the public: what it is, screenshots, install, upgrade, links
- ✅ Responsible disclosure process ([SECURITY.md](../SECURITY.md)); ○ external security review
- 🚧 Launch: public preview with release candidates; the first final release follows M12
