# Roadmap

Servera is a production product, not a prototype. Every milestone ships something that is
tested, secure by default, observable, documented and upgradeable. Milestones are ordered so
that each one builds on finished work; nothing is "fixed later".

Development is **local-first**: everything up to M11 is built and tested on a developer
machine (Docker + an Ubuntu VM that mirrors production). The production server is bought
only when we are ready to migrate real projects (M12).

**Now: public preview.** What each release brought is in the [changelog](../CHANGELOG.md).

Status: ✅ done · 🚧 in progress · ○ planned. A line without a mark is part of a milestone's first plan and is
built, except in M12 and M13, which are still to do. A milestone with something open in it is in progress.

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

## Road to 1.0

Servera is an open-source alternative to Railway for anyone who runs their own servers. 1.0 is
the release people can bet a business on: what it does, it does reliably, and upgrading never
loses data. The release candidates move toward it on three tracks; 1.0 ships when every ○ below is ✅.

**Reliability**
- ✅ Upgrades from the previous release tested on every release (`scripts/upgrade-path-test.sh`);
  ○ from every earlier 1.x once 1.0 is out
- ✅ Highly available Postgres out of beta (M12.5 step 2): 72 hours under load with a random nemesis
  on real servers (✅ 2026-12-21); the faults only the simulation had met, on those servers: a frozen
  database server, a link cut one way, a lossy and slow link (✅ 2026-12-24); the protocol's
  model checked deeper, to its end (✅ 2026-12-24, in CI since); 12 hours under load again, on
  v0.1.0-rc.52 (✅ 2026-12-25: 131 rounds, 28 takeovers, 446,926 commits checked, none lost)
- ✅ Control-plane Postgres major-version upgrades: moved and checked by `upgrade.sh`, the old major
  kept as the way back ([ADR 0071](adr/0071-control-plane-postgres-major-upgrades.md))
- ✅ An internal security review, and its findings fixed
  ([ADR 0072](adr/0072-internal-security-review.md))

**Adoption**
- ✅ One-command install, checked on Hetzner, DigitalOcean and Vultr
- ✅ A documentation site built from `docs/`, searchable: [docs.servera.build](https://docs.servera.build)
- ✅ The repository in the `servera-build` organization, with the Go module, the images and the
  release feed renamed before the stability promise; old images kept
  ([ADR 0074](adr/0074-github-organization.md))

**Breadth**
- ✅ GitLab and Gitea/Forgejo as well as GitHub: the repository picker, private builds, deploys on
  push and commit statuses ([guide](guides/git-servers.md), [ADR 0044](adr/0044-gitlab-gitea-forgejo.md))
- ✅ Merge request previews and Wait for CI on GitLab, Gitea and Forgejo
  ([ADR 0045](adr/0045-previews-and-ci-on-every-git-host.md))
- ✅ 25 or more templates: 79 today, 40 of them from contributors, and more open for them
  ([templates/README.md](../templates/README.md))
- ✅ Sign-in through an identity provider (OIDC) and GitHub for teams ([guide](guides/sign-in.md),
  [ADR 0065](adr/0065-sign-in-with-an-identity-provider.md)); ✅ SAML, SCIM, group mapping
  ([ADR 0073](adr/0073-groups-scim-and-saml.md))
- ✅ GitHub organizations: the one-click app can be made for other accounts, an existing one made
  public from Settings → Sources, and an account that installs it by itself waits for approval
  ([guide](guides/github.md#set-up-one-click), [ADR 0042](adr/0042-workspaces.md))
- ✅ Functions: code as a service's source, in Bun, Node, Python, Deno, Go and PHP, scaling to zero
  and out with requests ([ADR 0067](adr/0067-functions.md)): ✅ phase 1, functions
  ([guide](guides/functions.md)); ✅ phase 2,
  serverless; ✅ phase 3, more runtimes and functions from a repository; ✅ phase 4, measured
  against its targets: all met, no isolates
- ✅ Contributors' pull requests reviewed and tested end to end ([CONTRIBUTING.md](../CONTRIBUTING.md))
- ✅ Good first issues open for newcomers: twelve templates, and six guides (a Next.js, a Python and
  a Laravel deploy, moving from Heroku, off-site backup destinations, troubleshooting a deploy)
- ✅ Extensions, as a beta ([guide](guides/extensions.md), [ADR 0129](adr/0129-extensions.md)): apps that add to Servera through the API with only the permissions a person agreed
  to ([#253](https://github.com/servera-build/servera/issues/253)); their API (`/api/ext/v1`) stays outside the promise below
  until more than one extension has used it
- ✅ GitHub Discussions for questions ([Discussions](https://github.com/servera-build/servera/discussions))
- ✅ A regular release cadence: a release candidate every week until 1.0, then a minor release
  every month ([CONTRIBUTING.md](../CONTRIBUTING.md#releases))

An external security review was on this list until 2026-12-25. People from outside have read the code and
reported what they found, and those findings are fixed; a paid review stays welcome, and 1.0 does not wait for one.
What it waits for instead: a week on one release candidate, with fixes only and no serious finding.

From 1.0 on, the API (`/api/v1`), the CLI's commands and flags, `servera.json` and `servera.ts`, and `x-servera`
in Compose files change only in ways that keep working, and anything to remove is deprecated for a release
first. [What stays the same](guides/what-stays-the-same.md) says it in full
([ADR 0131](adr/0131-what-stays-the-same.md)).

## Also open

Wanted, not held to 1.0, and in none of the milestones below:

- ✅ From your own computer to a server ([ADR 0098](adr/0098-from-your-computer-to-a-server.md),
  [guide](guides/your-own-computer.md#from-your-computer-to-a-server)):
  ✅ **Publish** at its free `servera.run` name, without a domain, or at a domain of your own at
  Cloudflare ([ADR 0113](adr/0113-publishing-a-private-installation.md)); ✅ connect a real server and
  make it the home ([ADR 0115](adr/0115-moving-the-home.md)); ✅ move everything there and switch the
  computer off
- ✅ Servera itself moves between servers, and a server is emptied as a whole
  ([guide](guides/servers.md#moving-servera-to-another-server), [ADR
  0115](adr/0115-moving-the-home.md))
- ✅ Build servers: built on one server, run on another ([guide](guides/builds.md#on-a-build-server), [ADR
  0120](adr/0120-build-servers.md)); ✅ added by an extension only while something builds ([ADR
  0133](adr/0133-extensions-add-build-servers.md)); ✅ the extension that does it, at Hetzner and Amazon Lightsail
- ○ Servers behind a router: TCP proxies for their services, published on a public server; ✅ servers
  with a public address in a tunnel installation; ○ a tunnel installation at its own domain moved
  off the tunnel
- ○ Your own computer as a server on Windows, in one click; ✅ by hand, with WSL2
  ([guide](guides/your-own-computer.md#a-windows-pc-with-wsl2))
- ○ The first visitor's two buttons (Deploy Anyway, It's Meant to Be Public) in the iPhone and Mac apps
  ([ADR 0105](adr/0105-the-first-visitor.md))
- ✅ A project saved as a template ([ADR 0124](adr/0124-a-project-saved-as-a-template.md),
  [guide](guides/project-templates.md)), also in the iPhone and Mac apps
- ✅ A choice of MongoDB versions, with upgrades in place that are checked and backed up first
  ([guide](guides/databases.md#mongodb-versions))
- ✅ `servera logs -i`, a full-screen log viewer ([guide](guides/cli.md#full-screen))
- ○ After 1.0: a temporary link to show an app to somebody at once, without an account or a domain, through
  Cloudflare's quick tunnels. It ends by itself and never takes the place of **Publish**: the address changes
  each time, 200 requests at once, no server-sent events
- ○ After 1.0: limits for a workspace's CPU, memory and disk, set by an administrator ([ADR
  0134](adr/0134-limits-per-workspace.md))
- ○ Certificates shared between servers; network and DNS logs

---

## Mobile: the iPhone and Mac apps 🚧

One App Store app for every installation ([ADR 0075](adr/0075-iphone-app-and-push-relay.md)),
in `servera-build/ios`.

- 🚧 Android phones and tablets, in [servera-build/android](https://github.com/servera-build/android)
- ○ Windows, in [servera-build/windows](https://github.com/servera-build/windows): the guide for porting the Mac
  app is there, the app is not begun
- ✅ Pairing by QR code from the dashboard, device tokens listed and revoked with sessions
  ([guide](guides/phones.md))
- ✅ Push relay ([servera-build/push](https://github.com/servera-build/push)): notifications sealed for the phone with HPKE, push grants
  per phone and installation, each phone choosing its events ([ADR 0077](adr/0077-phone-notifications.md));
  running at `relay.servera.build` (v0.1.0-rc.23, TestFlight build 8), a notification checked from an
  installation to a real iPhone through Apple
- ✅ First version: projects, services, deploys and their logs, metrics, databases, variables and
  settings as the dashboard shows them, with Face ID before destructive actions, on iPhone, iPad and
  iPhone Duo, with a status widget, a Live Activity for a deploy started on
  the phone, and approving a CLI sign-in
- ✅ App Store release: a demo inside the app for review (no installation needed), the
  screenshots and header art, and the [privacy policy](https://servera.build/privacy) and
  [support page](https://servera.build/support) (`www/`, served by Servera); version 1.0 is
  [on the App Store](https://apps.apple.com/app/id6848118140) since 2026-12-24
- 🚧 The Mac app: the same app's macOS target (macOS 26+), signed with Developer ID and notarized,
  pairing from **Connect an App** by link; the dashboard's screens and visual language on native
  Mac structure (1.1, 2026-12-18), Mac shortcuts, live updates and updates through Sparkle, with
  the gaps left in `servera-build/ios` `docs/mac-parity.md`
- ✅ A folder dropped on the dashboard goes online: planned on the server, asked only for what nobody
  else knows, and made whole or not at all; `servera up` and `deploy-directory` use the same planner
  ([ADR 0106](adr/0106-one-planner-for-every-folder.md), [guide](guides/drop-a-folder.md)). Next: the
  Mac app asks the server too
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
- ✅ The name and its domain, servera.build

**Exit:** all core ADRs accepted; architecture overview reviewed.

## M1: Engineering foundation ✅

- Monorepo layout, Go workspace, web app workspace, shared API schema
- CI: lint, unit and integration tests, build, container images, SBOM, dependency scanning
- Local dev environment: one command brings up the control plane, an agent, the edge proxy,
  object storage and a builder on Docker; an Ubuntu 26.04 VM acts as a "remote node"
- Release process: semantic versioning, signed artifacts, changelog
- Contributor docs: `CONTRIBUTING.md`, code style, commit conventions, `SECURITY.md`

**Exit:** a fresh clone runs the full stack locally with one command, CI enforces quality gates.

## M2: Node agent and container runtime ✅

- Agent enrollment with one-time join token → mTLS identity; agent dials out to the control plane
- Container lifecycle: create, start, stop, replace (zero-downtime), restart policies, resource limits
- Volumes: create, attach, usage reporting
- Health checks, crash detection, OOM detection, event stream to the control plane
- Log shipping and metrics collection per container
- Reconciliation: the agent converges to the desired state it receives, survives restarts and network loss

**Exit:** the control plane can run, update and roll back a container on a remote node without downtime.

## M3: Control plane 🚧

- Data model: workspace → project → environment → service → deployment; volumes; variables
- Users, teams, roles (owner/admin/member/viewer), API tokens, sessions; ✅ two-step sign-in with
  recovery codes, password and email changes, session list and recovery on the server
  ([guide](guides/account-security.md), [ADR 0034](adr/0034-account-security.md)); ✅ passkeys,
  which also confirm risky steps ([ADR 0111](adr/0111-passkeys.md),
  [ADR 0130](adr/0130-a-passkey-confirms-risky-steps.md))
- ✅ Workspaces: switch, create, rename, delete, move projects between them, and an installation
  administrator apart from workspace owners ([guide](guides/workspaces.md),
  [ADR 0042](adr/0042-workspaces.md)); ✅ members and invitations by link or email
  ([ADR 0043](adr/0043-workspace-members-and-invitations.md)); ✅ more than one installation administrator
  ([ADR 0128](adr/0128-administrators-of-the-installation.md))
- Desired-state store and scheduler (which node runs what): node capacity, placement rules,
  draining a node, moving services and volumes between nodes; ✅ moving the control plane itself
  ([ADR 0115](adr/0115-moving-the-home.md))
- ✅ Control-plane state backed up every day, here and elsewhere, with a tested way back
  ([guide](guides/disaster-recovery.md)); ○ replicated, so that the loss of its own server stops nothing
- Durable job queue for builds, deploys, backups
- Variables: service, shared, references (`${{Postgres.DATABASE_URL}}`), encrypted at rest
- Environments: create, clone, delete; staged changes and "deploy" commit model
- Audit log for every mutating action
- Public API (versioned) that the dashboard, CLI and MCP server all use

**Exit:** every operation available through the API, authorized, audited and covered by tests.

## M4: Build pipeline ✅

- GitHub App: install, repo access, push and PR webhooks, commit statuses
- Builders: Railpack (zero-config), Dockerfile, static sites ([ADR 0048](adr/0048-static-builder.md)), prebuilt image (public and private registries, [ADR 0050](adr/0050-private-registries.md))
- Monorepo support: root directory (a push deploys only when it changes it, [ADR 0078](adr/0078-root-directory-watch-scope.md)), watch paths, both with the repository's folders offered
- Build cache, build logs streamed live, build timeouts and resource limits
- Built images copied between servers and cleaned up ([ADR 0031](adr/0031-surviving-a-node-loss.md)); no registry to run
- Deploy on push, wait-for-CI, manual deploys, rollbacks, pre-deploy commands

**Exit:** pushing to GitHub builds and deploys any of our 12 current projects locally.

## M5: Networking and edge 🚧

- Edge proxy with automatic TLS; generated domains (`<service>.<base-domain>`)
- ✅ Custom domains with on-demand certificates; ✅ wildcards ([ADR 0061](adr/0061-wildcard-domains.md)); ✅ DNS and certificate checks with the record to create ([guide](guides/domains.md)); ✅ set up through Cloudflare's API with Move Back ([ADR 0023](adr/0023-cloudflare-dns.md)); ○ bring your own Domain Connect template (no stored DNS credential, approval on the provider's screen; after M12); ○ other DNS providers' APIs
- Private networking between a project's services with internal DNS names
- Cross-node encrypted mesh
- ✅ TCP proxies for databases and non-HTTP services ([guide](guides/tcp-proxy.md))
- ✅ HTTP access logs and request metrics ([guide](guides/http-logs.md))
- ✅ Abuse protection at the edge: ✅ header and idle timeouts against slow clients
  ([guide](guides/domains.md#limits-at-the-edge)); ✅ per-address request limits per domain, on
  Servera's own edge image ([guide](guides/domains.md#rate-limits), [ADR 0063](adr/0063-rate-limits-and-the-edge-image.md))

**Exit:** a service is reachable on a custom domain with valid TLS and talks privately to its database on another node.

## M6: Data services and backups 🚧

- One-click Postgres, MySQL, Redis, MongoDB with sensible defaults and volumes
- ✅ Continuous WAL archiving and point-in-time recovery for Postgres; ✅ binlog-based for MySQL and
  MariaDB ([ADR 0036](adr/0036-mysql-point-in-time-recovery.md))
- ✅ A standby on another node with automatic takeover, for Postgres (M12.5)
- Scheduled backups to S3-compatible storage / SFTP (Hetzner Storage Box), 3-2-1 policy, retention, encryption
- ✅ One-click restore into the same or a new service; ✅ restore drills run automatically and alert on failure
- ✅ Backups of app volumes, scheduled, off-site and restorable ([ADR 0035](adr/0035-volume-backups.md));
  ○ snapshots where the disk supports them; ○ incremental backups for large volumes
- ✅ A volume that several services share ([ADR 0138](adr/0138-shared-volumes.md),
  `scripts/shared-volume-test.sh`); ○ moving one to another server; ○ in project templates and `servera.ts`
- ✅ Guard rails: what is deleted is kept for a week and can be put back, with its data
  ([ADR 0100](adr/0100-deleted-things-can-be-put-back.md), `scripts/put-back-test.sh`); automatic
  final backup before a database is deleted; only an admin can weaken a service's backups
- ✅ Tables that SQL dropped or emptied are noticed, open again in a copy from right before, and go back
  into the live database, for Postgres ([ADR 0107](adr/0107-undo-for-dropped-tables.md),
  `scripts/undo-tables-test.sh`) and MySQL and MariaDB
  ([ADR 0126](adr/0126-undo-for-lost-tables-on-mysql.md), `scripts/undo-tables-mysql-test.sh`), [guide](guides/lost-tables.md);
  in the iPhone and Mac apps too
- ✅ Ask first: what would lose data or open it to strangers waits for a person's yes when an agent or a
  script asks for it ([ADR 0108](adr/0108-ask-first.md), [guide](guides/ask-first.md),
  `scripts/ask-first-test.sh`), answered in the dashboard; ○ answered in the apps

**Exit:** a node is destroyed in a drill; its databases fail over or are restored to the last
second (RPO ≈ 0 with replicas, minutes without) from off-site storage.

## M7: Observability and alerting ✅

- ✅ Logs: deploy, build and what apps print, kept centrally with search and filters
  ([ADR 0020](adr/0020-central-log-store.md)); requests, the newest in memory
- ✅ Metrics: CPU and memory per service, CPU/memory/disk/load per node, stored per minute for 7 days
  (HTTP metrics 24 h), and what a service sends and receives
- ✅ Monitors and alerts through project webhooks and installation-wide channels: Slack, Discord, Telegram,
  email, signed webhooks ([alerts](guides/alerts.md))
- ✅ Platform alerts: node offline, disk low, memory pressure, failed control-plane backup
- ✅ One state for a service and one list of what needs a person, for the dashboard, the apps, the CLI
  and agents ([ADR 0101](adr/0101-one-state-one-list.md), [guide](guides/needs.md)), at the end of the
  bar on every page
- Platform self-monitoring: control plane, agents, edge, disks, RAID, backups

**Exit:** a crashing service, a full disk or a failed backup raises an alert within a minute.

## M8: Dashboard ✅

- ✅ [The experience design](design/experience.md), one for the dashboard and the apps
- The map of a project, and a page each for services, deployments, logs, Health and settings
- Real-time updates, keyboard navigation, accessibility (WCAG 2.2 AA)
- Onboarding: first project from a GitHub repo in under two minutes (✅ a new installation begins
  with the field that deploys a repository, an image or a template in one step)
- ✅ Brand mark, favicon and app icons, with the opening animation and loader ([ADR 0024](adr/0024-brand-mark.md))
- ✅ **Connect GitHub** creates this installation's private GitHub App and goes straight on to installing it
  ([guide](guides/github.md#set-up-one-click))

**Exit:** every M2-M7 capability is usable from the dashboard; usability-tested with real projects.

## M9: CLI, config as code and agent tooling 🚧

- ✅ CLI: login, link, up, deploy, logs, variables, run commands with project env, shell into service,
  database shells, backups, PITR; command names and flags follow the Railway CLI
- ✅ MCP server for AI agents, backed by the public API (local stdio, Railway tool names)
- ✅ Scoped API tokens (projects, role ceiling, expiry), listing and revocation ([guide](guides/api-tokens.md))
- ✅ Config as code: `servera config pull/plan/apply` with `servera.json`, and `railway.json`/`railway.toml`
  honoured at build time ([guide](guides/config-as-code.md), [ADR 0013](adr/0013-config-as-code.md))
- ✅ Cron jobs that only send a request to a URL ([guide](guides/cron-jobs.md#requests), [ADR 0118](adr/0118-cron-jobs-that-send-a-request.md))
- ✅ `service files` / `volume files` browse and download
- ✅ An OpenAPI document of every route but the live streams, served by each installation at
  `/api/v1/openapi.json` ([ADR 0046](adr/0046-openapi-from-declared-routes.md)); ○ an SDK
- Remaining Railway CLI/MCP gaps are tracked in the [parity matrix](research/railway-cli-mcp-parity.md)

**Exit:** an AI agent can create, deploy and debug a project end to end with the MCP server.

## M10: Railway importer 🚧

- Read a Railway project through Railway's public API: services, sources, build/deploy settings,
  variables and references, domains, volumes, cron, health checks, replicas
- Recreate it in Servera with a dry-run diff before applying
- Data migration: Postgres, MySQL, MariaDB, Redis and MongoDB; ○ continuous replication until the
  switch, for large databases; ○ the files of apps' volumes
- Guided DNS cutover and rollback plan
- Projects from Dokploy ([ADR 0121](adr/0121-moving-from-dokploy.md)): ✅ services, variables and domains; ✅ the data of databases and volumes ([ADR 0123](adr/0123-copying-data-from-dokploy.md)); ✅ the switch ([ADR 0125](adr/0125-switching-from-dokploy.md))

**Exit:** a full Railway project with a database is imported, verified and cut over with minimal downtime.

## M11: Installer and operations 🚧

- ✅ One-line installer for Ubuntu 24.04/26.04 LTS (single node), join command for extra nodes;
  ✅ offline installs and internal TLS; ✅ tested on a fresh Ubuntu 26.04 VM (`scripts/vm-install-test.sh`)
- ✅ Host bootstrap and hardening: SSH keys only, firewall, unattended upgrades, Docker, RAID and SMART
  alerts ([Disks](guides/disks.md)); ✅ Hetzner production guide ([guide](guides/hetzner.md))
- ✅ Servera self-upgrade with rollback; ✅ control-plane backup and disaster-recovery runbook
- ✅ The installation's own secrets can be replaced with one command
  ([guide](guides/disaster-recovery.md#replacing-the-secrets-of-the-installation),
  [ADR 0116](adr/0116-replacing-the-installations-secrets.md)); ○ from Servera for Mac too
- ✅ Upgrade compatibility ([ADR 0021](adr/0021-upgrade-compatibility.md)): expand/contract migrations
  checked in CI, upgrades apply the new stack definition, latest version by default, update notice in
  the dashboard, upgrade test from every earlier release with an app probed throughout, CHANGELOG with
  upgrade notes
- ○ Upgrades without restarting the edge (Caddy) when its definition changes
- ✅ Control-plane Postgres major-version upgrades (18 → 19), tested on a VM
  ([ADR 0071](adr/0071-control-plane-postgres-major-upgrades.md))
- ✅ One-click upgrades from the dashboard ([ADR 0022](adr/0022-one-click-upgrades.md)): upgrader
  container started by the agent, progress that survives the restart, owner password and the
  release's own images by digest, the other servers upgraded one at a time
- ✅ Servera updates itself, when asked to: within the series it runs, in a window, and never past a
  release that asks for a person ([guide](guides/upgrading.md#let-servera-update-itself),
  [ADR 0104](adr/0104-servera-updates-itself-in-a-window.md))
- Operator documentation

**Exit:** a clean Ubuntu VM goes from zero to a working Servera in one command; upgrade and DR drills pass.

## M12: Production rollout (our own projects) 🚧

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
  (`scripts/standby-follow-test.sh`); ✅ automatic takeover with three or more nodes, or two and a
  witness ([ADR 0033](adr/0033-automatic-takeover.md)): ✅ the protocol and its register checked
  with TLA+ (`scripts/tla-check.sh`, in CI); ✅ the register, the guard and the command gate in Go,
  in a deterministic fault simulation (`internal/takeover`, in CI); ✅ the agents' voters on the
  mesh, the guard on real Postgres, the control plane's takeover and the dashboard switch
  (`scripts/takeover-test.sh`: power cut, server cut off, standby lost, agent restart); ✅ on real servers (`scripts/takeover-real-test.sh`:
  three providers in three countries, power cuts and network cuts, three runs in a row); ✅ 72 hours
  under load, with a random nemesis on those servers (`scripts/takeover-soak-test.sh`, passed
  2026-12-21: 782 rounds, 189 takeovers in 37 s median and 43 s at most, 2.7 million acknowledged
  commits checked and none lost; it
  stands for the three-node nemesis on the dev stack, on real networks; it found every takeover
  leaving its previous data behind for good, now one copy per server,
  [ADR 0076](adr/0076-previous-data-retention.md), and a control plane that took a database over
  as it came back with its server, now given a lease first, ADR 0033 section 3); ✅ on those servers, the
  faults only the simulation had met (`scripts/takeover-faults-test.sh`, passed 2026-12-24, three times
  in a row): a frozen database server (it does not act as the primary when it wakes), a link cut one
  way, a lossy and slow link; it found the register unusable from about 400 ms for a round trip and
  commits held by a standby that crawls, both fixed; ✅ the deeper model check; ✅ 12 hours under load on
  the code with all the fixes (2026-12-25), and out of beta
- ○ **Step 2b: highly available MySQL/MariaDB and MongoDB**, now that Postgres has left beta, each with
  its own ADR. MySQL and MariaDB: a semi-synchronous replica that never falls back to asynchronous
  on its own, the fallback decided through the takeover register as Postgres's is. MongoDB: a replica
  set spread over the nodes, with an arbiter on a witness and majority writes; its own election
  decides, not the register. Redis/Valkey is left out: its replication is asynchronous, it cannot
  promise to keep acknowledged writes, and it mostly holds caches
- ○ **Step 3: replica autoscaling** by CPU, within limits the person sets, after 1.0 ([ADR
  0135](adr/0135-replica-autoscaling.md))

**Exit:** killing any node other than the control plane's leaves stateless services answering (with
replicas) or back within minutes (without), and Postgres with a replica fails over without data loss.

## M13: Scale-out drill ○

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
  ([ADR 0072](adr/0072-internal-security-review.md)); an external review is welcome at any time and not held to 1.0
- 🚧 Launch: public preview with release candidates; the first final release follows M12
