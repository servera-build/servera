# Security model

What Servera protects, from whom, and how. Each control links to the decision or guide behind it.
Run the test scripts named here against a dev stack to check a control still holds.

## Trust boundaries

| Actor | Trusted with | Must not reach |
|---|---|---|
| Owner and members (dashboard, CLI, API tokens) | the projects their role and token scope allow | other workspaces, installation settings unless admin |
| Application code (running containers) | its own environment's network and volumes | other environments, the control plane's internals, the node |
| Build code (Dockerfile, Railpack steps, repository content) | its own source and its service's build cache | node files, other services' caches, the database, the agent, Git credentials for other hosts |
| Worker nodes (agent with a node token) | the workloads placed on them | other nodes' secrets, the control plane database |
| Build servers ([ADR 0120](../adr/0120-build-servers.md)) | the source, the variables and the Git token of what they build, while they build it; the image it becomes | uploads and variables of anything else, images of other services |
| The internet | the public edge (dashboards, apps, TCP proxies) | everything else |

## Builds

See [ADR 0016](../adr/0016-build-isolation.md); checked by `scripts/security-test.sh`.

- Symlinks that resolve outside the source are removed before the agent reads it; the root directory
  and Dockerfile must resolve inside it.
- Git credentials are sent only to `https://<host>/<owner>/` of the repository; submodules may only use
  HTTPS; repository URLs with credentials are rejected; GitHub tokens are never sent to other hosts. With
  the GitHub App a server fetches code with a token that can only read code; `SERVERA_GITHUB_TOKEN` and an
  access token of another Git server can do what they were made for.
- Build caches (Railpack and Dockerfile cache mounts) and the layers of build commands are per service.
- Only BuildKit's built-in Dockerfile frontend runs (`# syntax=` is ignored).
- BuildKit is reachable only through a unix socket shared with the agent and runs on its own network,
  so build steps cannot reach the database, the agent or BuildKit's API.

## Control plane

- A fresh installation accepts the owner account only with the setup token the installer generates
  (`SERVERA_SETUP_TOKEN`), compared in constant time; without it the first visitor of a new server
  could claim it ([installation](../guides/installation.md)).
- The dashboard is served with a strict Content-Security-Policy (scripts only from its own files,
  no framing) and, over HTTPS, HSTS.
- Passwords: argon2id. Sessions and API tokens: random 256-bit, stored as SHA-256 hashes; tokens can
  be scoped to projects and a role ([API tokens](../guides/api-tokens.md)).
- Cookie sessions are `HttpOnly`, `SameSite=Lax`; state-changing requests also require a same-origin
  `Origin` header, the public ones too (signing in and out, setup, accepting an invitation), so
  another site cannot sign a visitor in to its own account. Over HTTPS the cookie is `__Host-servera_session` (Secure, host-only, `Path=/`),
  so apps on sibling subdomains of the dashboard (`*.example.com` next to `app.example.com`) cannot
  set or overwrite it; `SameSite` alone does not separate them, as they count as the same site. Sessions expire after 30 idle days and at the latest 90 days after sign-in;
  expired ones are deleted daily.
- Sign-in is rate-limited per client address (taken from `X-Forwarded-For` only when the request
  comes from the edge proxy) and failed attempts per account, so guessing from many addresses is
  slowed too.
- A passkey ([ADR 0111](../adr/0111-passkeys.md)) is bound to the dashboard's configured name, not to a
  request header (under `localhost` the request says the port, which the installation cannot know). The
  user's verification is required, a challenge works once, for five minutes and in the browser that asked
  for it, and removing a passkey ends the sessions it began.
- CLI logins (device flow) require typing the code shown in the terminal; the approval page shows
  the requesting client, address and time. A code can be approved once.
- The backup recovery key, the backup destination, upgrades and the sign-in providers can only be
  read or changed from a dashboard session (an API token cannot add a provider that vouches for any
  address); an account with two-step sign-in, an administrator's, or one whose address nobody proved is
  joined to a provider only by its owner, signed in ([sign-in](../guides/sign-in.md#who-gets-in)). Resetting a password or two-step
  sign-in on the server revokes the account's API tokens too; restricted tokens cannot see nodes or GitHub. See [API tokens](../guides/api-tokens.md).
- Rotating a node's token or removing the node disconnects its agent immediately. Uploaded source
  is served only to the node building it: while a build server builds it to that one, not to the one its
  service runs on ([ADR 0120](../adr/0120-build-servers.md)).
- A node takes an image from another one only under the name it was asked to fetch, so a build server that
  was taken over cannot replace another service's image ([ADR 0120](../adr/0120-build-servers.md)).
- Variables and frozen deployment environments are encrypted with AES-256-GCM, bound to their row id.
- The installation's own secrets, the key of that encryption among them, can be replaced with one
  command on the server ([guide](../guides/disaster-recovery.md#replacing-the-secrets-of-the-installation),
  [ADR 0116](../adr/0116-replacing-the-installations-secrets.md)).
- The audit log records who changed what, never secret values.
- Outbound requests to user-chosen URLs (webhooks, notification channels, Git polling) refuse
  loopback, private, link-local and CGNAT addresses at connection time, ignore proxy variables and
  report errors without the URL's path ([alerts](../guides/alerts.md#private-and-local-receivers)).
  Allowing private destinations opens them to those requests only: a compose file's URL and
  registries are always refused a private address, and no redirect goes from `https` to `http`.
  Webhooks follow no redirects.
- A Compose file a member imports is text: no path in it is opened on the control plane, its variables
  come only from the person's values, and what it may grow to is limited
  ([ADR 0038](../adr/0038-docker-compose-import.md)). Uploaded source has to be a gzip archive.
- The Railway importer keeps the user's Railway token sealed (AES-256-GCM) with the migration, for
  the import and, when data copying is chosen, until the copy ends. The temporary TCP proxy it adds to a Railway
  database is removed whether the copy succeeds or not; the database URL is never stored or logged.
- Redirects after signing in, to the dashboard or to a protected domain, are paths of the same host:
  anything a browser could read as another host (`//`, `/\`, a control character it drops) goes to
  the start page instead. A protected domain's sign-in link names a hostname, checked as one before
  any lookup ([ADR 0072](../adr/0072-internal-security-review.md)).
- A database's commands (start, health check, pre-deploy, cron) and image are an admin's.
- A read-only query in the data browser, a member's, runs as `servera_reader`, a login Servera makes in
  the database that has the right to read data and statistics and no other: no files, no server
  settings, no functions that act. The transaction is read-only too, only statements that read are
  sent, and the database takes them one at a time. MongoDB's shell gets a query and no other JavaScript,
  as mongosh could run programs. Valkey runs only commands it marks as reading, and a few that only tell
  something. The login's password is derived from the installation's secret key, another one for every
  database, and stored nowhere ([ADR 0119](../adr/0119-a-login-that-can-only-read.md),
  [ADR 0072](../adr/0072-internal-security-review.md)).
- What goes by an account's address (other open invitations, a provider's sign-in and its groups) is only
  for an address that is proven: by the link in an invitation's email, a code mailed to it, or a provider.
  The link an inviter gets is another one and proves nothing.
- GitHub webhooks are accepted only with a configured secret and a valid signature, and only for a
  full commit id.

## Object storage

See [ADR 0017](../adr/0017-object-storage.md); checked by `scripts/storage-test.sh`.

- Each bucket and environment has its own access key, limited to that bucket; there are no public
  buckets. Garage's admin API is reachable on the system network only.
- Deleting a bucket, its environment or project revokes the keys at once; data goes 48 hours later.
- Off-site copies of bucket contents are encrypted with the installation's recovery key.

## Runtime

- Health checks do not follow redirects (a redirect counts as healthy), so an app cannot point the
  agent at another address.
- Containers run with `no-new-privileges`, without the `NET_RAW` capability (no packet spoofing or
  sniffing on the environment network), with an init process and a limit of 4096 processes; Servera
  only touches Docker objects labelled `dev.servera.managed=true`.
- Traffic from containers to link-local addresses (cloud metadata services such as
  `169.254.169.254`) is dropped by the node firewall.
- The agent joins every environment network (for health checks); its only listener, the edge's
  on-demand TLS check and wake-ups, answers the edge alone, whose addresses it asks of Docker.
- The names of Servera's own containers, and those it gives the containers of services, cannot be a
  service's name or alias. The agent and the edge do not rely on that: they find Servera's containers
  through Docker and on Servera's own network, never by a name a service could answer to
  ([ADR 0117](../adr/0117-the-agent-knows-its-control-plane.md)).
- Each environment has its own network; across nodes, the WireGuard mesh and per-environment firewall
  rules keep environments apart ([ADR 0009](../adr/0009-networking.md), [ADR 0011](../adr/0011-multi-node.md)).
- The agent is the only component with the Docker socket, so it obeys only its own control plane: the
  control plane proves that it knows the node before the agent says anything, every message between
  them is sealed (X25519, AES-256-GCM), and the node's token is sent inside that
  ([ADR 0117](../adr/0117-the-agent-knows-its-control-plane.md)). Agents up to v0.1.0-rc.45 send the
  token with their request instead, and prove only themselves.
- An upgrade asked for by the control plane runs only Servera's own images, by digest, from Servera's
  registry or one this server already uses ([upgrading](../guides/upgrading.md#private-images)). Its other
  requests can name only the containers, volumes and networks of services, never Servera's own or the
  host's. It still runs any container as a service: whoever controls the control plane has every service
  and all their data.
- Agents authenticate with per-node tokens.
  What a node reports (workload states and addresses, logs) is kept only for the deployments placed
  on it, so a stolen node token reaches no other server's work; its mesh key must be a WireGuard
  key no other node has ([ADR 0072](../adr/0072-internal-security-review.md)).
- Pre-deploy commands and cron runs get the same limits as long-running containers.

## Known limits

- An agent that has not yet seen its control plane prove itself (a server just joined, or just upgraded
  from v0.1.0-rc.45) still connects to one that says it cannot. Over `wss://` and on the control plane's
  own server that takes nothing away. A server joined over plain `ws://` relies on the network between
  until its first connection: whoever answers there in the control plane's place gets its token and
  control of what it runs, so count such a server as taken over. Join servers over HTTPS.
- The control plane's API port is published on `127.0.0.1` for health checks; Docker routes to
  published ports from any container. It is the same authenticated API the edge serves publicly.
- BuildKit runs privileged (rootful). Rootless BuildKit or per-build sandboxes are planned for
  installations shared by mutually untrusting teams.
- Installation administration (nodes, backups, GitHub, sign-in, upgrades) belongs to the
  installation's administrators (`users.admin`, [ADR 0042](../adr/0042-workspaces.md)),
  not to workspace owners.
- Servera is designed for one organization per installation. Workspaces separate projects and roles,
  not hostile tenants on shared nodes.

## Reporting a vulnerability

Privately, through GitHub's security advisories, as [SECURITY.md](../../SECURITY.md) says; never in
a public issue. To review Servera's security from outside the project, start with the
[review brief](security-review.md).
