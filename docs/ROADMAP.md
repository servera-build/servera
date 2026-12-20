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

## Current state (2026-12-18): public preview, v0.1.0-rc.28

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
  ([guide](guides/databases.md), [ADR 0026](adr/0026-database-browser.md)); ✅ PgBouncer connection pooling
  ([ADR 0062](adr/0062-connection-pooling.md));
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
  commit statuses, repository listing ([GitHub guide](guides/github.md)); ✅ check runs and GitHub
  deployments with View deployment, opt-in failed build logs for private repositories
  ([ADR 0064](adr/0064-github-deployments.md))
- ✅ Starting a project from one palette: a GitHub repository (the GitHub App's, or a pasted URL), a
  database, a template, a Docker image, a bucket, an import from Railway or an empty project
  ([guide](guides/new-project.md))
- ✅ Templates: n8n, Uptime Kuma, Umami, Metabase, Gitea, Ghost, WordPress, Directus, Vaultwarden,
  NocoDB and GlitchTip with the databases they need, wired by references
  ([ADR 0030](adr/0030-stacks.md)); ✅ each a Compose file in `templates/`, tested on every change
  ([ADR 0040](adr/0040-templates-as-compose-files.md)); ✅ from the CLI (`servera add -t`) and the
  MCP tools; ✅ a larger catalog (71 apps, AI apps among them: Dify, Langflow, LiteLLM, LocalAI…);
  ○ save a project as a template
- ✅ Pull request previews: an environment per open pull request of the same repository, empty
  databases with new passwords, its own domains, deleted on close; webhook and polling, a limit,
  commit statuses and a pull request comment ([ADR 0041](adr/0041-pull-request-previews.md),
  [guide](guides/previews.md)); ✅ previews for forks after approval ([ADR 0059](adr/0059-approving-pull-requests-from-forks.md)); ✅ previews' apps sleep while unvisited ([ADR 0066](adr/0066-sleeping-previews.md)); ✅ variables kept out of previews (sealed variables, [ADR 0051](adr/0051-sealed-variables.md));
  ✅ seeding a preview from a chosen backup ([ADR 0087](adr/0087-seeding-previews-from-a-chosen-backup.md))
- ✅ Importing a Docker Compose file: ordinary services, managed databases, previewed on a canvas
  ([ADR 0038](adr/0038-docker-compose-import.md), [guide](guides/compose.md))
- ✅ One stable private name and address per service across deploys, restarts and moves, checked
  with long-running clients ([ADR 0028](adr/0028-stable-service-addresses.md))
- ✅ Canvases laid out by how requests flow, with Arrange
- ✅ Multi-node: join command, WireGuard mesh with routed subnets and cross-node isolation, proxies for
  private names across nodes, edge routing to any node, placement, cordon/drain, moving services and
  volumes with checksummed transfer ([multi-node guide](guides/multi-node.md), [ADR 0011](adr/0011-multi-node.md))
- ✅ Servers behind a router (home and office machines with no public address): they dial out, take
  only the work moved to them, do not vote, and reach each other through a public server; the
  Servers page shows a private network that does not connect ([ADR 0085](adr/0085-servers-without-a-public-address.md));
  ○ TCP proxies for their services, published on a public server
- ✅ An installation with no public server, reached through a Cloudflare Tunnel the control plane
  keeps, with a proxied record for every hostname it serves ([ADR 0086](adr/0086-an-installation-with-no-public-server.md));
  ○ more servers in a tunnel installation; ○ moving it to a public address
- ✅ Servera on your own computer: a guide for an Ubuntu VM on a Mac (checked with Lima on Apple
  Silicon), Windows or another Linux ([guide](guides/your-own-computer.md)); ○ checked on Windows
- 🚧 A Mac as a server in one click: Servera for Mac's This Mac → Use This Mac runs a Linux VM with
  a bundled Lima and joins it behind a router, starts it at login and keeps the Mac awake
  ([ADR 0088](adr/0088-a-mac-as-a-server-in-one-click.md)); checked against a development
  installation; ○ in a Mac release; ○ checked against a real installation; ○ Windows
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
- ✅ Cron run history with a Cron run failed alert ([guide](guides/cron-jobs.md), [ADR 0055](adr/0055-cron-runs.md))
- ✅ Change sets: every waiting change reviewed with its values and author, put back one at a time,
  and deployed together with a note kept in Activity, in the order their references need ([guide](guides/changes.md), [ADR 0056](adr/0056-change-sets.md))
- ✅ Environment sync: copy the chosen settings and variables of one environment into another, to
  review and deploy there ([guide](guides/changes.md#sync-from-another-environment), [ADR 0057](adr/0057-environment-sync.md))
- ✅ Domains for the team only: a domain behind Servera's sign-in, open only to people who can see
  its project ([guide](guides/domains.md#only-the-team), [ADR 0058](adr/0058-domains-behind-sign-in.md))
- ✅ Previews for pull requests from forks, each commit approved by a project admin
  ([guide](guides/previews.md#which-pull-requests), [ADR 0059](adr/0059-approving-pull-requests-from-forks.md))
- ✅ Overlap and draining as two settings, as on Railway ([ADR 0060](adr/0060-overlap-and-draining.md))
- ✅ Wildcard domains, each name with its own certificate ([guide](guides/domains.md#wildcards), [ADR 0061](adr/0061-wildcard-domains.md))
- ✅ An audit log for workspace admins, with the installation's own entries for its administrator
  ([workspaces guide](guides/workspaces.md#audit-log), [ADR 0054](adr/0054-audit-log.md))
- ✅ Automatic image updates in a window, once per image ([images guide](guides/images.md#update-automatically),
  [ADR 0053](adr/0053-automatic-image-updates.md))
- ✅ Health checks by path or command, and Keep checking after deploy with restarts by the restart
  policy ([guide](guides/health-checks.md), [ADR 0052](adr/0052-liveness-checks.md))
- ✅ Sealed variables: deployments get them, the API never returns them, copies and previews leave
  them out ([variables guide](guides/variables.md#sealed-variables), [ADR 0051](adr/0051-sealed-variables.md))
- ✅ Private container registries per workspace or namespace, used for every pull and the update check
  ([images guide](guides/images.md#private-registries), [ADR 0050](adr/0050-private-registries.md))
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
- ✅ An S3 server in a Compose file or a template becomes a bucket, with browser uploads (CORS)
  ([ADR 0080](adr/0080-s3-servers-in-compose-files-become-buckets.md))
- ✅ A service's user, working directory and shared memory, carried from Compose files too
  ([ADR 0081](adr/0081-container-user-working-directory-and-shared-memory.md))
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
- ○ Highly available Postgres out of beta (M12.5 step 2): 72 hours under load with a random nemesis
  on real servers (running), then the faults only the simulation has met so far, on those servers:
  a frozen database server, a link cut one way, a lossy and slow link
- ✅ Control-plane Postgres major-version upgrades: moved and checked by `upgrade.sh`, the old major
  kept as the way back ([ADR 0071](adr/0071-control-plane-postgres-major-upgrades.md))
- ✅ An internal security review, and its findings fixed
  ([ADR 0072](adr/0072-internal-security-review.md))
- ○ An external security review, and its findings fixed

**Adoption**
- ✅ One-command install, checked on Hetzner, DigitalOcean and Vultr
- ✅ A documentation site built from `docs/`, searchable: [docs.servera.build](https://docs.servera.build)
- ✅ A short demo of the first deploy, from install to a running app: 38 seconds of a real run on
  a fresh server ([README](../README.md#quick-start))
- ✅ The repository in the `servera-build` organization, with the Go module, the images and the
  release feed renamed before the stability promise; old images kept
  ([ADR 0074](adr/0074-github-organization.md))

**Breadth**
- ✅ GitLab and Gitea/Forgejo as well as GitHub: the repository picker, private builds, deploys on
  push and commit statuses ([guide](guides/git-servers.md), [ADR 0044](adr/0044-gitlab-gitea-forgejo.md))
- ✅ Merge request previews and Wait for CI on GitLab, Gitea and Forgejo
  ([ADR 0045](adr/0045-previews-and-ci-on-every-git-host.md))
- ✅ 25 or more templates: 71 today, 40 of them from contributors, and more open for them
  ([templates/README.md](../templates/README.md))
- ✅ Sign-in through an identity provider (OIDC) and GitHub for teams ([guide](guides/sign-in.md),
  [ADR 0065](adr/0065-sign-in-with-an-identity-provider.md)); ✅ SAML, SCIM, group mapping
  ([ADR 0073](adr/0073-groups-scim-and-saml.md))
- ✅ GitHub organizations: the one-click app can be made for other accounts, an existing one made
  public from Settings → Git, and an account that installs it by itself waits for approval
  ([guide](guides/github.md#set-up-one-click), [ADR 0042](adr/0042-workspaces.md))
- ✅ Functions: code as a service's source, in Bun, Node, Python, Deno, Go and PHP, scaling to zero
  and out with requests ([ADR 0067](adr/0067-functions.md)): ✅ phase 1, functions
  ([guide](guides/functions.md)); ✅ phase 2,
  serverless; ✅ phase 3, more runtimes and functions from a repository; ✅ phase 4, measured
  against its targets: all met, no isolates
- ✅ Contributors' pull requests reviewed and tested end to end ([CONTRIBUTING.md](../CONTRIBUTING.md))
- ✅ Good first issues open for newcomers: twelve templates, and six guides (a Next.js, a Python and
  a Laravel deploy, moving from Heroku, off-site backup destinations, troubleshooting a deploy)
- ✅ GitHub Discussions for questions ([Discussions](https://github.com/servera-build/servera/discussions))
- ✅ A regular release cadence: a release candidate every week until 1.0, then a minor release
  every month ([CONTRIBUTING.md](../CONTRIBUTING.md#releases))

From 1.0 on, the API (`/api/v1`), the CLI's commands and flags, `servera.ts` and the template format
change only in ways that keep working, and anything to remove is deprecated for a release first.

---

## Mobile: the iPhone and Mac apps 🚧

One App Store app for every installation ([ADR 0075](adr/0075-iphone-app-and-push-relay.md)),
in `servera-build/ios`.

- ✅ Pairing by QR code from the dashboard, device tokens listed and revoked with sessions
  ([guide](guides/phones.md))
- ✅ Push relay ([servera-build/push](https://github.com/servera-build/push)): notifications sealed for the phone with HPKE, push grants
  per phone and installation, each phone choosing its events ([ADR 0077](adr/0077-phone-notifications.md));
  running at `relay.servera.build` (v0.1.0-rc.23, TestFlight build 8), a notification checked from an
  installation to a real iPhone through Apple
- 🚧 First version: projects, services, deploys and their logs, metrics, databases, variables and
  settings as the dashboard shows them, with Face ID before destructive actions, on iPhone, iPad and
  iPhone Duo, in beta on TestFlight, with a status widget, a Live Activity for a deploy started on
  the phone, and approving a CLI sign-in
- 🚧 App Store release: a demo inside the app for review (no installation needed), the
  screenshots and header art, and the [privacy policy](https://servera.build/privacy) and
  [support page](https://servera.build/support) (`www/`, served by Servera); version 1.0 was
  submitted for review on 2026-12-17, with a video of pairing, notifications and a Live Activity
- 🚧 The Mac app: the same app's macOS target (macOS 26+), signed with Developer ID and notarized,
  pairing from **Connect an App** by link; the dashboard's screens and visual language on native
  Mac structure (1.1, 2026-12-18), Mac shortcuts, live updates and updates through Sparkle, with
  the gaps left in `servera-build/ios` `docs/mac-parity.md`
- 🚧 Dropping a folder or a zip on the Mac app deploys it: a new project or into one, read and
  planned on the Mac and confirmed before anything is created
  ([ADR 0083](adr/0083-deploy-a-dropped-folder-from-the-mac.md), [guide](guides/drop-a-folder.md))
- 🚧 Every setting in the apps: the dashboard-only settings take a paired app that confirmed the
  password ([ADR 0079](adr/0079-paired-apps-confirm-the-password.md)); the apps' screens for them
  are next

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
- Builders: Railpack (zero-config), Dockerfile, static sites ([ADR 0048](adr/0048-static-builder.md)), prebuilt image (public and private registries, [ADR 0050](adr/0050-private-registries.md))
- Monorepo support: root directory (a push deploys only when it changes it, [ADR 0078](adr/0078-root-directory-watch-scope.md)), watch paths, both with the repository's folders offered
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
- ✅ Abuse protection at the edge: ✅ header and idle timeouts against slow clients
  ([guide](guides/domains.md#limits-at-the-edge)); ✅ per-address request limits per domain, on
  Servera's own edge image ([guide](guides/domains.md#rate-limits), [ADR 0063](adr/0063-rate-limits-and-the-edge-image.md))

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
- ⏳ Webhooks ✅ (see M7), API SDK (its OpenAPI document covers every route but the live streams,
  [ADR 0046](adr/0046-openapi-from-declared-routes.md), and each installation serves it at
  `/api/v1/openapi.json`)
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
- ✅ Control-plane Postgres major-version upgrades (18 → 19), tested on a VM
  ([ADR 0071](adr/0071-control-plane-postgres-major-upgrades.md))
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
  (`scripts/takeover-test.sh`: power cut, server cut off, standby lost, agent restart); ✅ on real servers (`scripts/takeover-real-test.sh`:
  three providers in three countries, power cuts and network cuts, three runs in a row); 🚧 72 hours
  under load, with a random nemesis on those servers (`scripts/takeover-soak-test.sh`, running; it
  stands for the three-node nemesis on the dev stack, on real networks; it found every takeover
  leaving its previous data behind for good, now one copy per server,
  [ADR 0076](adr/0076-previous-data-retention.md), and a control plane that took a database over
  as it came back with its server, now given a lease first, ADR 0033 section 3); ○ on those servers, the
  faults the simulation covers and they have not met: a frozen database server (it must not act as
  the primary when it wakes), a link cut one way, a lossy and slow link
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
- ✅ Guides for the major languages and frameworks, and the "move from Railway" guide; ✅ docs site ([docs.servera.build](https://docs.servera.build))
- ✅ README for the public: what it is, screenshots, install, upgrade, links
- ✅ Responsible disclosure process ([SECURITY.md](../SECURITY.md)); ✅ internal security review
  ([ADR 0072](adr/0072-internal-security-review.md)); ○ external security review
- 🚧 Launch: public preview with release candidates; the first final release follows M12
