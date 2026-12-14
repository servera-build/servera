# Changelog

Every release has a section here; the release workflow publishes it as the release notes, and the
dashboard shows them under Settings → Updates ([ADR 0021](docs/adr/0021-upgrade-compatibility.md)).

How to write an entry:

- Under **Unreleased**, in plain words, from the user's side: what they can do now, what changed,
  what was fixed. No commit hashes or internal names.
- **Upgrade notes** only when someone has to do something or should know something before
  upgrading (a changed default, a manual step, a deprecation). Say "Nothing to do" otherwise.
- At release time, rename **Unreleased** to the version and date: `## v0.2.0 (2027-01-15)`.

## Unreleased

### Added

- **Run the database tests locally** with `scripts/test-db.sh`. Each test applies the migrations
  to a fresh Postgres database, without starting the development stack.
- **Download the API reference** from `/api/v1/openapi.json` on your installation. It matches
  the version you run and covers services, deployments and database operations.
- **HedgeDoc template.** Collaborative Markdown notes edited together in real time, in one step:
  HedgeDoc on Postgres, closed to anonymous notes and sign-ups until you open them.
- **Actual Budget template.** Personal budgeting with envelope budgets, synced across your
  devices, in one step: Actual's sync server with its data on a volume.
- **Stirling-PDF template.** Merge, split, convert, sign and edit PDF files in the browser, in
  one step, with sign-in on and the first admin's password generated.
- **Mealie template.** A recipe manager and meal planner with shopping lists, in one step: Mealie
  on Postgres, with sign-up off and the first admin's password generated.
- **BookStack template.** Documentation organised as shelves, books and pages, in one step:
  BookStack on MariaDB 11.8, with its first admin's password generated.
- **Pocket ID template.** Lightweight, passkey-only OpenID Connect single sign-on, in one step:
  Pocket ID on Postgres with its data and cache on volumes.
- **Wallabag template.** Save web pages to read later without clutter, in one step: Wallabag on
  Postgres with its saved images on a volume, sign-up off, and its published default login
  replaced with a generated password before it first serves.
- **Joplin Server template.** Sync for the Joplin notes apps, with sharing and multiple users, in
  one step: Joplin Server on Postgres, with sign-up off and the first admin's password generated.
- **Audiobookshelf template.** Your audiobooks and podcasts, with apps that keep your listening
  progress in sync, in one step: Audiobookshelf with its libraries on volumes and its root user's
  password generated.
- **Matomo template.** Web analytics that keeps the data on your own server, with goals and
  ecommerce reports, and funnels or heatmaps through plugins, in one step: Matomo on MariaDB 11.8,
  installed with its superuser's password generated, so its setup wizard is never open.
- **Baserow template.** A no-code database and Airtable alternative, in one step: Baserow on
  Postgres and Redis, with its first admin's password generated and sign-up off.
- **Vikunja template.** Tasks and projects as lists, boards, Gantt charts and tables, in one step:
  Vikunja on Postgres, with sign-up off until you open it.

### Changed

- **The dashboard's text sizes and corner radii follow one scale** (#85): nine text sizes and five
  radii instead of 21 and 17, so the same kind of text has the same size everywhere. Most screens
  look the same; secondary text that was 12.5 px is 12 px, and buttons and fields share a 10 px
  corner.

### Fixed

- **A one-shot service that finishes quickly no longer fails its deployment.** A service that
  runs once and exits (a template's admin setup) took the port its image exposes, and when it
  finished within its first five seconds, before it counted as running, the deployment was marked
  failed although the job had succeeded. A clean exit of a service that is not restarted is now a
  finished job unless something waits for its port.
- **Turning automatic takeover off, removing a standby or promoting it is no longer refused with
  "a takeover of this database is under way"** when no takeover runs. Servera reads each
  database's takeover state every two seconds; a change that arrived during that read was refused.
  It now waits for the read, and is refused only while a takeover really runs.
- **A service built from GitHub shows GitHub's mark again** on the projects page, in search and
  in variable references. Since GitLab, Gitea and Forgejo were added, these places knew only that
  the source was a repository, not where it lives, and drew a plain branch.
- **A template's or Compose file's service is reached by its Compose name** (#89), as the
  templates' README says, even when `x-servera` gives it another name. It was reached by the slug
  of that name (`firefly-iii` instead of `firefly`), so another service that called it by its
  Compose name could not find it. Paperless-ngx and Wiki.js are now `paperless` and `wikijs` on
  the private network. Services that already exist keep their names.

## v0.1.0-rc.14 (2026-12-13)

### Added

- **A database service can be deleted without its final backup** when that backup fails (a
  database that crashes on start, for example), as a project already could: the delete stops,
  says why, and offers **Delete Without Backup**. Earlier backups are kept.
- **Shlink template.** A URL shortener with visit stats and a REST API, in one step: Shlink on
  Postgres, managed from its web client with a generated API key.
- **Firefly III template.** A personal finance manager for budgets, bills and recurring
  transactions, in one step: Firefly III on Postgres, with a small cron service for its daily jobs.
- **Static as a builder.** Settings → Build → **Static** serves a folder of HTML, CSS and JS as it
  is, with Caddy and no build step, even in a repository Railpack would build as another language.
  Pick the folder (left empty, `public` if there is one, otherwise the root directory), and turn on
  **Single-page app** to answer unknown paths with `index.html`
  (`builder: "static"`, `staticDir`, `spaFallback` in `servera.ts`)
  ([builds](docs/guides/builds.md#static-sites)).
- **A terminal in the dashboard.** A service's Terminal tab opens a shell in its running container,
  and a database's also opens its client (`psql`, `mysql`, `valkey-cli`, `mongosh`): the same
  sessions as `servera ssh` and `servera connect`, with the same rules. Any member can open a shell
  in an app; a database's shell and client need a project admin, and the tab is not shown to others
  there. Every session is written to the audit log ([CLI guide](docs/guides/cli.md#shells-and-commands)).

### Changed

- **Variables are edited in place.** A reference shows as what it points at (the service's icon
  and the variable), a value is edited on its row, a new variable is added from the row at the
  top, and pasting a `.env` adds every line at once.
- **Confirmation dialogs are plainer.** The question, what happens, then Cancel and the action
  on the right, without the large symbol over the title; a warning sign appears only when
  something went wrong. The action is red only when something is lost for good (a delete,
  turning off point-in-time recovery); a restore, which takes a safety backup first, a password
  reset or a roll back use the primary colour. A database's final backup that fails before a delete is its own step,
  with the error behind "Why it failed".

### Fixed

- **A delete asks for the name again after Cancel.** Cancel kept the name typed into the
  dialog, so the delete opened again was already confirmed. Escape and a click outside cleared
  it already.
- **Images that start s6-overlay from their command now start.** An image whose entrypoint
  script hands over to `/init` (serversideup's PHP images, Firefly III) ran under Docker's init and
  stopped right after starting; it now runs as its own init, as Paperless-ngx's already did.
- **A new service's private name works on every server as soon as the service is created.** On
  an installation with several servers, apps on a server other than the one that runs a new
  database could be told "no such host" for its name (`cache.railway.internal`) for several
  seconds after it was created, and some resolvers keep that answer. The name now resolves on
  every server of the environment before the service's first container starts.
- **Deleting a MySQL or MariaDB database while it is restored to a point in time ends the
  restore at once.** The restore waited 10 minutes for the deleted database to start before it
  gave up.

## v0.1.0-rc.13 (2026-12-12)

### Added

- **Point-in-time recovery is a setting** of a Postgres database (Backups → Point-in-time recovery):
  how far back it reaches (7 days by default, up to 30) and **Turn Off**, which deletes its archive
  and keeps the daily backups. It starts off in preview environments. The card shows how much space
  the archive takes ([backups](docs/guides/backups.md#the-recovery-window-and-turning-it-off)).
- **API errors that scripts tell apart carry a `code`**, which stays the same when the message is
  reworded. The first is `final_backup_failed`: deleting a project or a database stopped because
  a final backup failed, and nothing was deleted ([errors](docs/guides/api-tokens.md#errors)).

### Changed

- **A service's Backups tab leads with restoring to a point in time**: a picker that offers only
  the days and times inside the recovery window, with presets, then the backups that restore in
  place. Base backups are no longer listed; they are the restore points recovery mentions.
- **A service's Overview is facts in rows** instead of a sentence that grew with each one: the
  status with what runs, then its addresses, where it runs and its disk, one row each. Activity is
  four numbers with a small trend; hovering one shows the value and time, with its peak and limit
  marked.
- **Deployments read as a timeline grouped by day**, with the live deployment leading and a
  deployment on its way above it. Only states that need attention get a word; actions appear on
  hover.
- **Dates read day before month, with a 24-hour clock**, as the logs already did: a date's full
  time reads "4 Mar 2026, 17:05:09" instead of "Mar 4, 2026, 5:05:09 PM", and recent times
  "3 min ago" instead of "3 min. ago".

### Fixed

- **Deleting a service that had crashed now stops counting it on its server**, also when its
  whole project is deleted. Its deployment was left crashed, so the server could not be removed
  ("the node still runs services") and the service's image was never cleaned up.
- **A busy Postgres database no longer fills its server's disk with WAL.** A database written to
  every minute, however little, archived a 16 MB file a minute, 24 GB a day, and kept them for 15
  days. The archive is now compressed, which makes those files a few dozen kilobytes, and kept for
  the recovery window. Existing archives are compressed and trimmed by the upgraded agent, without a
  restart.

### Upgrade notes

- With more than one server, run **Upgrade Servers** after upgrading: an agent that compresses the
  WAL archive is needed on every server before point-in-time recovery can read the compressed files.
- Archives older than the recovery window (7 days unless you change it) are deleted within a few
  minutes of the upgrade.

## v0.1.0-rc.12 (2026-12-12)

### Added

- **Ten more templates, 33 in all, every one from a contributor:** Wiki.js, Docmost, Activepieces,
  Ghostfolio, Flowise, Linkwarden, Excalidraw, FreshRSS, Gotify and ntfy. Where the app makes its
  admin on the first visit or sign-up, the guide says to do it right after deploying
  ([signing in](docs/guides/new-project.md#signing-in)).
- **GitLab, Gitea and Forgejo** connect like GitHub (Settings → Git → Add Git Server): with an
  access token, their repositories show in the repository picker, private ones build, every push
  deploys through a webhook Servera adds itself, and each deployment's result shows beside the
  commit. A server on your own network may use plain HTTP. With several workspaces, each uses the
  servers the administrator gives it ([guide](docs/guides/git-servers.md)).
- **Previews and Wait for CI on GitLab, Gitea and Forgejo.** Each open merge request (GitLab) or
  pull request (Gitea, Forgejo) gets a preview environment with a comment linking it, as on
  GitHub, and Wait for CI reads the commit's pipeline jobs and statuses before a push deploys.

### Changed

- **A web app with no public address says so on its overview**, with **Generate Domain** right
  there; before, the button was only in Settings → Networking.
- **Shorter generated domains for one-service projects**: a service named as its project gets
  `<project>.<base domain>` instead of `<project>-<project>.<base domain>`. Existing domains keep
  their names.
- `/projects` opens the projects list instead of "page not found".
- **A failed deployment says why in the app's own words**: the line of its last output that names
  the error (`Error: connect ECONNREFUSED…`, `ModuleNotFoundError…`) is part of the failure, on the
  service's card, its overview and the notifications. A build that cannot be detected, or a
  service out of memory, also offers a button to the setting that fixes it.
- On an older deployment, **Redeploy** and **Roll Back to This** say how they differ: its code with
  today's settings, or its code and settings as they were.
- **Cron jobs from the dashboard**: Add → **A Cron Job** sets up a repository or an image with its
  schedule in one step, and a cron job's overview shows it as **Scheduled**, says when it runs and
  has **Run Now**, which only the CLI had before.
- **Palettes match whole words**: typing "cron" no longer lists Grafana and Directus because their
  letters appear in that order.
- Settings → GitHub is now **Settings → Git**, and "From GitHub" in the new-project and service
  palettes is "Git Repository": a repository's address from any host is accepted there.

### Fixed

- **A push no longer skips Wait for CI** when Wait for CI was switched on moments before: the
  poller deployed it with the settings it had read at the start of its round.
- **Deleting a service, an environment or a project drops its pushes waiting for CI.** Before,
  once CI passed, Servera still tried to deploy the push and marked the commit failed on the Git
  host ("service not found").
- **The search (⌘K) scrolls again** over the projects page: the dialog's scroll lock cancelled the
  list's own wheel and touch scrolling.
- **Import data from URL is offered for MySQL, MariaDB and Redis databases too.** The Backups tab
  showed it for Postgres and MongoDB only, though the import takes all five. On MongoDB it now names
  Railway's `MONGO_PUBLIC_URL` instead of `DATABASE_PUBLIC_URL`.
- **Choosing a workspace's GitHub accounts reads as a choice.** The New Workspace dialog lists the
  accounts as checkboxes with their kind and reach, Settings → Git shows workspaces against
  accounts as a table, and an avatar no longer outgrows its row.
- **Saving service settings keeps Postgres extensions and private hostnames.** After redeploying,
  Postgres still loads its configured extensions and apps can still reach the service by its
  imported Railway name.
- **A token that cannot be created says so once.** Settings → API Tokens showed the error in its
  form and as a notification too, and a project's Tokens showed the notification twice.

### Upgrade notes

- With more than one server, run **Upgrade Servers** after upgrading so every server's agent can
  build a connected GitLab, Gitea or Forgejo server's private repositories.

## v0.1.0-rc.11 (2026-12-11)

### Added

- **Fourteen more templates, 23 in all:** Vaultwarden, NocoDB and Grafana from contributors, and
  Forgejo, Nextcloud, Mattermost, listmonk, Paperless-ngx, Keycloak, Miniflux, Healthchecks,
  Open WebUI with Ollama, Meilisearch and Memos. Each creates its first admin with a generated
  password where the app allows it, so no setup page is left open
  ([signing in](docs/guides/new-project.md#signing-in)).
- **Workspaces.** The workspace's name in the bar is a menu: switch workspaces, make one, rename or
  delete one, give one a logo, and move a project between them from its settings. Someone with one
  workspace sees only its name, as before ([guide](docs/guides/workspaces.md), [ADR 0042](docs/adr/0042-workspaces.md)).
- **Invite people to a workspace.** Owners and admins invite an email address with a role; the
  invitation is a link (emailed too when SMTP is set up) that makes the account or adds the
  workspace to it. Members, roles and pending invitations are in workspace settings, and everyone
  has their own account settings ([guide](docs/guides/workspaces.md#members-and-invitations),
  [ADR 0043](docs/adr/0043-workspace-members-and-invitations.md)).
- **The template palette has categories.** Templates are grouped by category, and a menu beside the
  search shows one.

### Changed

- **Workspaces are kept apart.** Only the administrator creates workspaces; GitHub accounts are given
  to workspaces (Settings → GitHub), so a member of one never reaches another's private
  repositories; a service cannot run another service's build; names under the installation's domain
  are generated; server details and metrics are the administrator's; a database's shell, image and
  start command need an admin; live events and invitations stay within their workspace
  ([ADR 0042](docs/adr/0042-workspaces.md#amendment-isolation-between-workspaces-2026-12-11)).
- **The installation's administrator is a person, not a workspace's owner.** Servers and the
  installation's settings belong to whoever set Servera up (and, on an upgrade, to whoever owns a
  workspace today), so making a workspace never hands them out. Project slugs are now unique across
  the installation, as generated domains are made of them.
- **A server is sent what to run only when it changed.** The control plane used to send every server
  its full desired state every 15 seconds; it now sends it when something differs, and to several
  servers at once, so one slow server no longer holds the others' updates back.

### Fixed

- **Images that bring their own init start.** Images built on s6-overlay (Paperless-ngx, the
  linuxserver.io images) stop at once unless their `/init` is the first process; Servera now leaves
  out Docker's init for an image whose entrypoint is `/init`.
- **An image without a build for the server's processor says so.** Deploying an x86-64-only image on
  an ARM server failed with the registry's platform string; it now names the processor and what to
  do.
- **Settings no longer shifts sideways between panes.** A pane taller than the window (Backups,
  Account) showed a scrollbar the short ones did not, which narrowed the page and moved it a few
  pixels; the scrollbar's space is now kept on every pane.

### Upgrade notes

- **The person who owns your workspace today administers the installation after the upgrade**, as
  before; nothing to do. From now on only the administrator creates workspaces.
- **Every existing workspace keeps using every GitHub account** of the App and
  `SERVERA_GITHUB_TOKEN`. Once you have several workspaces, say which accounts each may use in
  Settings → GitHub → Workspaces.
- Custom hostnames under the installation's own domain can now be chosen by the administrator only;
  domains already set up keep working.
- A database's shell (`servera ssh` into a database), image and start command now need the admin
  role in the workspace; members keep deploying and changing everything else.
- With several servers, run Upgrade Servers: the change that starts s6-overlay images is in the
  agent.

## v0.1.0-rc.10 (2026-12-11)

### Added

- **A preview per pull request.** Project → Settings → Previews gives each open pull request an
  environment of its own: its branch runs with empty databases under new passwords and its own
  domains, pushes to it deploy, its commit statuses link to the preview (and, with the GitHub
  App's Pull requests: write permission, one comment lists every service's link), and it is
  deleted when the pull request closes. Pull requests from forks get none. A limit (5 by default)
  bounds how many run at once.
- **Import a Docker Compose file.** Paste one, upload it, fetch it from a URL or drop it on a
  project's canvas, and each service becomes a Servera service, with its database turned into a
  managed one (backups, point-in-time recovery) carrying the file's credentials. A preview draws
  the services as the canvas will look before anything is created: click a card for what it
  becomes, which variables were changed to keep connections working, and what is not carried over.
  The file's `${VARIABLES}` are asked for, with random secrets on request. Also
  `servera compose import` and the `import-compose` MCP tool.
- **Databases reached from outside are encrypted.** A database's TCP proxy now speaks TLS the way
  each database starts it (Postgres, MySQL, MariaDB, Redis and MongoDB), with a certificate for the
  proxy's host name that clients can verify: Let's Encrypt's, also for a server addressed by its IP.
  The `*_PUBLIC_URL` connection strings ask for TLS (`sslmode=require`, `rediss://`, `tls=true`),
  and node-postgres, which checks the certificate, connects with them as they are. Nothing about the
  database changes and nothing restarts.
- **Require TLS**, per proxy, refuses clients that do not encrypt, with an error that says how to
  connect. New proxies require it; the dashboard, `servera tcp-proxy update` and the
  `update-tcp-proxy` MCP tool turn it on or off.
- **Redis itself**, next to Valkey: the Database palette offers **Redis** (Redis's official image,
  8.2 by default, 8.12 on request) beside **Redis (Valkey)**, which stays the default. Redis 8 has
  time series and vector sets built in, which Valkey does not have; both get the same variables,
  backups, browser, Health view and TLS proxy. Also `servera add -d redis-official`, and
  `redis({ engine: "redis" })` in `servera.ts`.
- **WordPress template.** Websites and blogs with themes and plugins, in one step: WordPress with
  its files on a volume, and MySQL 8.4.
- **GlitchTip template.** Error tracking that works with Sentry's SDKs, with uptime monitoring, in
  one step: GlitchTip with its Postgres (started with the lock pool GlitchTip needs) and Redis.
- **Templates from the CLI and agents.** `servera add -t n8n` creates a template's app with its
  databases (`servera add -t list` lists them), and the MCP template tools find and deploy app
  templates as well as databases.
- **Compose files can name a service's own domain:** `${SERVERA_PUBLIC_DOMAIN}` (and
  `${SERVERA_PRIVATE_DOMAIN}`) becomes the service's own reference instead of a variable to fill
  in, a service's `x-servera: { name: … }` names its card, and a Postgres `command` of
  `-c name=value` options becomes the managed database's start options.

### Changed

- **Templates are Compose files** in `templates/<key>/`, each with its icon: adding one needs no Go,
  and CI runs every template end to end on each change and every night. A template creates what
  importing its file would; the eight templates create the same services as before, their
  databases now named after the app (`n8n` rather than `app`).
- A Railway project's Redis is imported as Redis of the same series (it was Valkey), so data that
  only Redis can read copies across.
- **The control plane does far less work to tell each server what to run.** Every 15 seconds, and
  after every change, it read and decrypted every running deployment's variables once per server;
  it now reads the cluster's state once per round and keeps deployments' variables, which never
  change, decrypted in a bounded cache.

### Fixed

- **Deleting frees the disk.** The data of a deleted volume, and of the volumes of a deleted
  service, environment or project, stayed on its server forever. It is now removed a day after the
  deletion (the day leaves time to copy it out by hand), and so is the copy a moved service leaves
  on its old server.
- **An app no longer fails its first deploy because its database was still starting.** An app
  whose variables reference a database that is being deployed at the same time (a template, a
  Compose import, deploying everything) waits for it to go live, up to ten minutes, before it
  starts and before its pre-deploy command.
- **A deploy by hand shows its commit author's avatar.** Only a push named the author's GitHub
  account; Servera now asks GitHub whose account a commit's address belongs to, and fills in the
  running deployments that lacked it.
- **A lost server's alert closes when it comes back**, also after the control plane restarted while
  it was away, and a later loss of the same server lists its own services instead of the first
  loss's.

### Upgrade notes

- Pull request previews are off until a project turns them on. A GitHub App created before this
  release can read pull requests but not comment on them: grant **Pull requests: Read and write**
  in its settings on GitHub for the comment (the commit statuses carry the links either way).
- **Volumes deleted more than a day ago are removed within an hour of the upgrade**, on every
  server, and their space comes back. If you deleted something you still need, copy it out first
  (Volumes guide → Deleting a volume).
- Database proxies that exist already keep letting plaintext clients in, so nothing that connects
  today stops. Turn on Require TLS for each (service → Settings → Public network, marked with an
  open lock) once its clients connect with TLS; turning it on moves an unedited `*_PUBLIC_URL` to
  the TLS form.
- With several servers, run Upgrade Servers: TLS and removing deleted volumes are in the agent, and a
  server keeps its deleted volumes until its agent is upgraded. Each database proxy restarts once
  when its agent is upgraded, which drops connections open through it.
- A server addressed by its IP gets a six-day Let's Encrypt certificate for that IP, renewed by its
  edge, which needs port 80 or 443 reachable as it does for HTTPS.

## v0.1.0-rc.9 (2026-12-11)

### Added

- **Two-step sign-in.** Settings → Account turns on a code from an authenticator app after the
  password, with ten recovery codes shown once; signing in asks for the code, and six digits sign in
  without a click. The setup checklist and the first steps after installing ask the owner to turn it
  on. API tokens are not asked for a code.
- **Your account:** change the password (other browsers are signed out), see every browser signed in
  as you and sign any of them out.
- **Locked out?** `servera-server account reset-two-step <email>` and `reset-password <email>`, run on
  the control plane's server, open the account again.
- **Point-in-time recovery for MySQL and MariaDB.** A database can be restored to any second since
  its oldest backup into a new database, as Postgres can: the binary log is copied out every minute
  (and off-site when that is set up), each backup records its place in the log, and a restore loads
  the newest backup before the chosen time and replays the log up to it. New MariaDB databases start
  with the binary log on; an older one turns it on from Backups → Point-in-time recovery.
- **Backups of app volumes.** An app's volume (uploads, an n8n or Gitea data directory, a SQLite
  file) is backed up like a database: on a schedule, encrypted off-site when that is set up, kept a
  number of days, and restored from its sheet's new Backups tab (what it holds is backed up first,
  and the app stops and starts again around the restore). New volumes are backed up every day and
  kept 7 days; existing ones stay off until turned on. A backup can copy the files while the app runs
  (and names any that changed during the copy) or pause the app so every file is copied whole.
- **The Database tab for MySQL, MariaDB and MongoDB.** Their data can be browsed and edited like
  Postgres's and Redis's: tables with filters, sorting and staged row changes for MySQL and MariaDB;
  collections of every database for MongoDB, with documents filtered the way the shell does it,
  shown as cards with a tree that opens and closes and colours values by kind, in the shell's
  notation, and inserted, edited or deleted as Extended JSON. Query runs SQL or a mongosh
  expression, read-only unless writes are allowed, and Health lists what needs attention (long
  queries with Cancel Query, connections near the limit, tables without a primary key), the server's
  numbers and the largest tables or collections.

### Fixed

- Built with Go 1.27.5, which fixes six vulnerabilities in Go's HTTP, HTTP/2, JSON and multipart
  code that let a client exhaust a server's CPU or memory, or mix up connections behind an HTTPS
  proxy.
- A terminal opened on a replica that runs on another server reaches it, instead of failing to find
  its container; a replica number that does not exist is refused.
- Excluding a field in log search (`-@route:/health`) no longer hides every line without that field,
  plain-text lines included.
- The Postgres browser runs a statement wrapped in block comments instead of calling it empty, and
  understands Postgres's nested comments.
- Deleting old logs once an hour no longer holds up the logs arriving meanwhile, which could drop
  some of them.
- Apps started from a template show their own mark on the canvas, on project cards and in search,
  instead of Docker's.
- The edge cuts off a client that sends its request headers slowly to hold connections open
  (slowloris): headers must arrive within 15 seconds, and idle connections close after two minutes.
- A dialog's close button no longer sits on a plate, like the service sheet's.
- The installer waits for the server's own package updates to finish instead of failing on their
  lock, which a new server often hits in its first minutes.
- After an agent reconnected, a service's logs could skip up to a second of lines.
- Requests to a service on a wildcard domain (`*.example.com`) now appear in its HTTP logs and
  metrics.
- A server's status is read in parallel, faster with many containers, and the agent no longer keeps
  data about containers and services that are gone.
- In a choice of two options shown as cards, the one not chosen now reads as an option, with a radio
  mark and an edge, in both themes.

### Upgrade notes

- A MySQL or MariaDB database becomes restorable to a point in time from its next backup (the daily
  one, or Back Up Now). An existing MariaDB needs its binary log turned on first (a restart).
- With several servers, run Upgrade Servers (Settings → Updates) after upgrading: volume backups and
  the edge's new timeouts are in the agent, and a server with an older agent says so when a backup
  of a volume on it is asked for.
- Turn on two-step sign-in (Settings → Account): this release adds it, off until each person turns
  it on.


## v0.1.0-rc.8 (2026-12-10)

### Added

- **Wait for CI.** A service that deploys on push can wait for the commit's GitHub checks: Settings →
  Source → Branch → Wait for CI. The deployment shows as Waiting with the check it waits for,
  deploys when every check passes, and is Skipped, with the check that failed, when one fails; the
  running deployment keeps running. Off unless you turn it on.

### Changed

- **A roomier service sheet.** Settings open wider, with a table of contents beside them that follows
  the scroll (a row of chips when the sheet is narrow), larger titles and more space between
  settings.
- **Extensions:** the Database settings list the installed extensions only; **Add Extension** opens a
  dialog with a search (it matches categories too), the categories down the side with how many each
  has, the popular ones first, and stays open while you install several.
- **Image:** a database's image is one card, its name and what it is, with a newer image or build
  shown under it in blue with **Update**, for Servera's PostgreSQL image and for images from a
  registry alike.
- **Source:** the repository is chosen from the ones the GitHub App can read, searched as you type
  (or typed as owner/name for a public one), and the branch from the repository's branches; both
  were typed by hand. The repository reads as a card with Change and Disconnect, and the branch
  shares one with deploying on push, turned on and off there.
- **Escape** closes an open menu or picker before the sheet under it.
- **The service sheet's header** has no Deploy button: pending changes are deployed from the bar
  that lists them, the live deployment is redeployed from Overview, and the newest commit or image is
  deployed from the live deployment's menu (Deploy Latest Commit, Deploy Latest Image). A bucket not
  created yet has its own Create Bucket. Close is a larger cross with no plate.
- **Overview:** the addresses read like Networking's (whether the private name answers yet and the
  short names it also answers to; a TCP proxy as `host:port → :port`), and Recent deploys are the
  same cards as Deployments, with the reason a deployment failed. An idle service's CPU axis no
  longer reads 0% on every line.
- **Deployments:** each deployment in History is a card of its own. A deployment from GitHub shows
  its commit's author, with their avatar and GitHub's mark (from the push, or from a GitHub private
  commit address); one from an image shows the service's logo. Icons no longer sit on a plate, in
  the service sheet's header and everywhere else.
- **A volume's own sheet.** The strip under a service's card opens its volume: its usage over an
  hour, 6 hours, a day or a week, the server's disk it grows into, where it is mounted, which
  server keeps it, and, for an app's volume, Delete. Settings → Storage opens it too.
- **Networking:** a TCP proxy reads `host:port → :5432`, with copy and remove; a database adds one with
  a button instead of a switch. The private name says whether it answers yet and the short names it
  also answers to.

### Fixed

- A database on an older release's build of Servera's PostgreSQL image now shows in the project's
  attention list and on its card, as a newer image from a registry already did; it only showed on the
  database's own settings.
- With a custom (cron) backup schedule, the retention field's "days" slid down beside the cron field.
- With a service open, panning the canvas to look at other services was undone every few seconds:
  the canvas refreshed and centred the open service again. It is centred when opened, and again
  when you click it.

### Upgrade notes

- Upgrade with Settings → Updates → Upgrade, then, with several servers, Upgrade Servers: a server
  whose agent is older builds as before, but its deployments from GitHub show no commit author.
- To use Wait for CI with a GitHub App created before this release, add the **Checks: Read-only**
  permission and the **Check suite** and **Status** events to the app on GitHub, then accept the new
  permission on its installation (docs/guides/github.md). Apps created from now on ask for them.

## v0.1.0-rc.7 (2026-12-10)

### Added

- **High availability for Postgres.** With a second server, a database can have a standby that
  follows it, in sync: every commit waits for it, and stops waiting within about 10 seconds if the
  standby's server goes away. If the database's server is lost, one confirmed click makes the
  standby the database under the same name, address and variables, with no acknowledged commit lost;
  the lost server never starts the old database again, and its data is kept; a base backup is taken
  on the new server at once, so point-in-time recovery works from the takeover on, and, with off-site
  storage, to every time before it too (the standby keeps the WAL the database has not shipped yet).
  The standby follows the database's image, settings and extensions: an update reaches the standby
  first, and a database whose standby cannot run it keeps running as it was. Settings → Database →
  High availability.
- **Automatic takeover (beta).** With three servers or more (a small one that takes no work counts,
  joined with the installer's `--witness` on 1 GB of RAM), a database's standby takes over by itself
  when the database's server is lost: a majority of the servers decides, and no acknowledged write
  is lost. Off until you turn it on: Settings → Database → High availability → Take over
  automatically. Tested on real servers of three providers with power cuts and network cuts.
- **Backup schedules in words.** A database's backups can run every day (default), every 6 hours or
  every hour, or on a cron expression as before; the Backups tab says plainly how much losing the
  server could cost. Frequent backups are thinned after two days to one a day, and Postgres still
  takes its base backup once a day.
- **A notice when databases have no off-site copy.** Projects tells owners, once databases run, that
  their backups live only on this server, with a way to set up off-site storage or to dismiss it for
  good.
- **Old images are cleaned up.** Every 6 hours each server removes the images of old deploys it no
  longer needs, keeping what runs, the last 24 hours and each service's last three live deploys.
  Until now they piled up on the disk.
- A service's Overview and Deployments tab show which server each replica runs on.
- **The dashboard follows changes live.** What an AI agent, the CLI, a teammate or a finishing
  deploy changes appears while the page is open: new projects, services, domains, variables and
  deployments, without reloading.
- **Domains through Cloudflare from AI agents and the CLI.** Adding a custom domain with `servera
  domain` or the MCP tool `generate-domain` creates its DNS records in Cloudflare when the name has
  none yet. A name that already points somewhere is only changed after the person agrees (`servera
  domain dns --replace`, MCP `setup-domain-dns`).
- **Images on two servers.** With more than one server, a service's built image is copied to a
  second server over the encrypted mesh and checked before it is used, so it survives the loss of
  the server that built it.
- **Replicas across servers.** With more than one server, the replicas of a service without a volume
  run on different servers, so one server going down leaves the others answering. The deploy log
  says where each one went.
- **Surviving a lost server.** A server that stops answering stops receiving traffic after 15
  seconds where other replicas can take it. After 3 minutes (`SERVERA_NODE_LOST_AFTER`), its
  services without a volume run again on the other servers with the same image and settings, nothing
  rebuilt; services with a volume are named in a notification, with how to bring them back. When the
  server returns, it removes its old copies and nothing moves back.

### Changed

- Moving a service without a volume, or draining a server, runs the live deployment again on the
  other server with the same image and settings, copied over instead of rebuilt: it is faster, and
  the code that runs does not change. Settings you had not deployed stay pending.

### Fixed

- **Security:** a server missing one of Servera's own images (an app's build, or on an installation
  built from source the stack and Postgres images, all named `servera/…`) asked Docker Hub for it,
  where whoever holds the `servera` account could have published an image of that name, which the
  server would then have run. No server pulls those images any more: they are built here or copied
  from another server over the mesh, or the deployment says they are missing.
- The installer's `--ref` takes a full commit hash as well as a branch or tag, so the servers of an
  installation built from source can all be built from one commit; a branch that moved while they
  built left them on different versions, and a new database could not be placed on a server lacking
  the control plane's PostgreSQL image. That error now says what to do.
- The control plane could freeze for good when an agent connected while it computed a node's desired
  state: it held the hub's lock while asking the hub again whether a node takes traffic, and the
  agent waiting for the lock in between blocked both. Apps kept running; deploys, routes and the
  dashboard's node list stopped.
- The high-availability setting showed the last answer of the takeover register as current, so a
  control plane cut off from the voters showed *Ready* while the database committed without its
  standby. It now says *Unknown right now* with the time of the last answer.
- A connection open through a service's private address to a target that went away (a database
  taken over, a replica gone) was meant to be forgotten by the address, so its next packet reached
  the new target and was reset; it was looked up by the wrong address and never was. A client kept
  talking to the lost server until its own timeout. The high-availability guide now also says which
  timeouts to set in an application.
- When an agent reconnected, the end of its replaced connection marked the server offline although
  it was connected through the new one.
- A request the control plane cancelled (a register question asked of several agents and answered by
  a majority) closed that agent's whole connection if it was still waiting to be written; every agent
  dropped and reconnected at once. Cancelling a message now only keeps it from being sent.
- On servers set up by the installer, the agent's own traffic to the other servers over the mesh
  left with its container's address, which is the same on every server and which no other server
  can answer: automatic takeover's voters could not reach each other, and a database stopped itself
  for want of a majority. Only a server's environments keep their address across the mesh now; the
  rest leaves as the server's mesh address. A server is never given mesh index 72 either, whose
  environments' range is the address pool the installer gives Docker.
- On an installation built from source with more than one server, a standby, a takeover or a move of
  a Postgres database failed: the database was pinned to the digest of the image its server had
  built, which no other server has. Servera's own Postgres images on such an installation are now
  run by their version tag on every server.
- Moving a service with a volume, or copying an image, between two servers set up by the installer
  could be turned away by the installer's firewall, which denies incoming connections and had no
  rule for the mesh. Servers now let each other in on the mesh (only servers: not the containers
  running on them).
- A server could run out of networks: every environment ever deployed on it kept one of its 256
  subnets, even after being deleted, so after enough preview environments new deployments failed.
  Servers now remove the networks of deleted environments, and their subnets are used again.
- A server that lost power looked online for up to about 15 minutes (until its connection timed
  out), so the "node offline" alert came late. The control plane now drops an agent silent for 45
  seconds.
- When a new deployment went live, an older deployment that had crashed stayed in its server's
  desired state.
- Moving a service that was never deployed and has no source failed; the service now starts on that
  server when it is first deployed.


### Upgrade notes

- From v0.1.0-rc.6, upgrade with Settings → Updates → Upgrade, then, with several servers, upgrade
  every server's agent (Settings → Updates → Upgrade Servers): the security fix is in the agent, and
  replicas spread, images are copied and takeovers are voted only between servers whose agents can
  do it.
- An installation built from source: run the installer again on every server, the control plane's
  first, with `--build` and the same `--ref`, a full commit hash.
- Point your domains' DNS at more than one server, or at a load balancer, if they must stay up when
  a server is lost.

## v0.1.0-rc.6 (2026-12-09)

### Fixed

- An AI agent that deployed a directory and asked to wait for the result (`deploy-directory` with
  `wait`) waited forever, even after the deployment was live, and the agent's next steps (such as
  generating a domain) never ran. It now returns as soon as the deployment ends, and after 20
  minutes at most.

### Upgrade notes

- From v0.1.0-rc.5, upgrade with Settings → Updates → Upgrade. Then update the CLI with the
  install command on your installation's Agents page so AI agents get the fix.

## v0.1.0-rc.5 (2026-12-09)

### Added

- **A new way to start a project.** New opens one palette over the Servera mark: a GitHub repository
  (your repositories, or a pasted URL), a database, a template, a Docker image (with examples), a
  bucket, an import from Railway, or an empty project. Paste a repository or an image and it is
  offered right away; describe what you want and the palette copies a prompt for your AI agent.
  Every choice creates the project, deploys it and opens it.
- **Templates**: n8n, Uptime Kuma, Umami, Metabase, Gitea, Ghost and Directus, each with the
  database it needs, wired by references, with new secrets and a domain, in the new-project palette
  and a project's Add palette.
- **References as you type.** Typing `$` in a variable's value lists every variable it can reference
  (the service's own, shared ones, other services' and the ones Servera provides), matched as you
  type (`pgs` finds Postgres), picked with the arrow keys and Enter. References are highlighted in
  values, in amber when they point at nothing.
- **Upgrade from the dashboard.** Settings → Updates → Upgrade, confirmed with your password,
  upgrades Servera the way `upgrade.sh` does: backup first, and back to the previous version on its
  own if the new one does not start. The page follows each step, reconnects after Servera restarts
  and says how it ended, with the log. Then **Upgrade Servers** upgrades the other servers' agents
  one at a time. It works for releases that publish their images by digest, from the next release
  on.

### Changed

- Project canvases are laid out more clearly: services that reference each other no longer push
  cards far down, wide levels wrap, and apps connected to nothing stand beside the graph.
  **Arrange** in the canvas controls lays an existing project out this way, with Undo.
- The Agents page is calmer: the agents' own marks, one prompt to copy, the steps for the agent you
  pick with highlighted commands, and the details in tooltips. The AI colour is now a light in the
  background and a line on the prompt's edge, not a fill.
- Releases publish `images.txt`: their server and agent images by digest.
- `SERVERA_RELEASES_URL` in `/opt/servera/.env` points the update check at another release feed
  (a mirror's).

### Fixed

- An upgrade that failed half way through switching (for example a step that failed in the
  upgrader's own tools) stopped without going back; any failure once the switch has begun now
  restores the previous stack, images and database.

### Upgrade notes

- Upgrade to this release with the command once; from it on, the dashboard's button can upgrade.

## v0.1.0-rc.4 (2026-12-09)

### Added

- **Image updates.** Servera checks every six hours whether the tag a service runs (`mysql:9.7`,
  `ghcr.io/acme/api:latest`) points to a newer image, and Settings → Image offers it with
  **Update**. For databases it also shows as a "needs attention" item, since it usually carries
  security fixes. Nothing is updated by itself.
- Each database's Settings → Version shows **how long its release is supported**, and lists it
  as needing attention six months before support ends and after.
- Copying **MySQL and MariaDB data** from Railway (Copy the database data too) or from any
  connection URL: every database with its routines, triggers and events, over TLS, verified row by
  row. The target is changed only once the source's whole dump has arrived. Accounts other than
  `root` are listed in the log, not copied.
- An **Agents** page: a prompt to paste into Claude Code, Cursor, Codex or any agent that has it
  install the CLI, ask you to approve its sign-in and deploy your project; the same steps by hand
  for each agent; tokens for agents without a browser; what to put in a repository
  (`servera.ts`, `AGENTS.md`); and who is signed in.
- `curl -fsSL https://<your-servera>/cli/install.sh | sh` installs the CLI that matches your
  installation, checked against the release's SHA-256 checksums.
- `servera mcp install --agent codex|gemini|windsurf`, besides Claude Code, Cursor and VS Code.

- MySQL and MariaDB with their LTS releases: MySQL 9.7 (default) and 8.4, and MariaDB 12.3
  (default), 11.8, 11.4 and 10.11 as a database of its own. Settings → Database → Version offers
  the next LTS release as an in-place upgrade, with a backup first. A deploy refuses an image that
  cannot open the data (the other family, an older release, MySQL more than one LTS ahead) and the
  database keeps running.
- New Redis databases run Valkey's bundle: JSON documents, search and Bloom filters, with Valkey 9
  by default and 8 on request (`redis({ version: "8" })`). Settings → Database → Version shows the
  version and modules, and offers existing databases the bundle. Before another image replaces a
  Redis database, Servera checks it can load the data (its version and the modules in use), and
  the database keeps running if not.
- PostgreSQL databases can run custom images built on the official one (Citus, ParadeDB, PGroonga,
  your own). Before a deployment stops the database, Servera checks the image can open its data:
  the same major, an existing data directory, a compatible libc for the database's sorting, and
  every extension in use. If not, the database keeps running and the deployment says why. Rebuild
  can also move a database onto a custom image, and the image's own start libraries are kept.
- A new mark: a circle split by an S-shaped road. It opens on the sign-in page and once in the
  dashboard's bar, and is the loader while a page loads. New favicon and home screen icons.
- Welcome steps after creating the owner: backups and the recovery key, notifications, Cloudflare,
  GitHub and a first project, each optional; what is left stays on Projects as a checklist.
- Settings → Updates: the installed version, the newest release with its notes, and the command
  that installs it. The Settings tab shows a dot when a newer release exists. Turn the check off
  with `SERVERA_UPDATE_CHECK=off`.
- `upgrade.sh` without `--version` upgrades to the newest release; `--check` only reports.
- Set Up with Cloudflare: with a Cloudflare API token (Settings → Cloudflare), Servera creates a
  custom domain's DNS record after showing the change, keeps the old record for Move Back, and turns
  the Cloudflare proxy on once the certificate is in place.
- Custom domains show whether they really work (DNS and certificate checks), with the record to
  create and Check Again. `servera domain status` includes the server's verdict.
- Observability dashboards, a Logs explorer and a central store for runtime logs.
- Import every Railway environment in one run, deploy right away, and copy Postgres and MongoDB
  data during the import.
- S3-compatible buckets.
- A redesigned dashboard: projects home with favorites, service inspector, Overview, Servers and
  Settings.
- Needs Attention: what works but needs you (a custom domain that does not point here yet, a
  variable that does not resolve or still names a Railway address, an app with no source) shows as
  an amber triangle on the service card, in the service Overview and in the top bar. Each item says
  what to do and opens the place where it is done.
- Moving from Railway: an imported project shows the move as a panel on its canvas, step by step,
  until you finish it. Every data copy is verified (rows, documents or keys counted on Railway and
  here). **Switch…** does the cutover in one confirmed step: pause the Railway apps (or keep them
  running), copy the data a last time, point the domains here through Cloudflare, wait for the
  certificates and turn the proxy back on, putting everything back if a step fails; **Move Back**
  reverses it. The import's review lists every custom domain with where it points now.
- Database tab for Postgres and Redis: browse tables or keys (SCAN, never KEYS), filter and sort,
  open a row or key in full (JSON indented, images shown, binary described), edit with staged
  changes applied in one transaction; Query, read-only unless writes are allowed; Health with
  findings in words and their fixes (vacuum, query statistics, cancel a long query), slowest queries,
  table sizes and unused indexes. Settings → Database shows the credentials and manages Postgres
  extensions.
- Servera's PostgreSQL image for 16, 17 and 18: the official image with pgvector, PostGIS,
  pgRouting, H3, TimescaleDB (Apache edition), Apache AGE, pg_cron, pg_partman, pg_repack, pgaudit
  and some 90 more extensions. New databases can choose their major, and sort text with a collation
  no OS update can change. Extensions are declared with the service (also in `servera.ts`):
  Servera loads those that need it at start and creates the missing ones after each deploy.
- Rebuild a Postgres database onto Servera's image, a newer major (16 to 18) or another sorting:
  writes pause, every database is copied into a new directory and every table counted on both
  sides, then the database restarts on it. Roll Back is a restart onto the previous data until you
  finish. A newer build of the same major is offered as an update.
- The Query tab runs `CREATE DATABASE`, `VACUUM` and `CREATE INDEX CONCURRENTLY` on their own.

### Changed

- **A deployment runs one exact image.** Servera records the image's digest when a deployment
  starts, and every replica, restart and move to another server runs that same image. Before, a
  node pulled a tag only once, so databases never got patch releases, and two servers could run
  different releases of one tag. A database keeps its release until you update it; an app takes the
  newest image of its tag whenever it is deployed, and a redeploy repeats the image it ran.
- Importing from Railway keeps a MySQL or MariaDB database on the series it ran (`mysql:8`
  becomes MySQL 8.4, not 9.7, which removed `MD5()` and `SHA1()`).
- MySQL and MariaDB backups hold every database of the server, not only `MYSQL_DATABASE`.
- The database browser's read-only mode also refuses transaction control, `SET`, `COPY`, psql's
  backslash commands and Redis scripts (`EVAL`, `FCALL`); turn on Allow Writes to run them.
- A project with a failed service says "1 failed" (it said "1 needs attention"), and the Projects
  filter is "N failing"; "attention" now means only the amber items above.
- Amber is a deeper, more yellow tone on the light appearance, so it no longer looks like red.
- The Railway import keeps the token, sealed, until the move is finished (it was not stored), for the
  cutover's last copy and pause; finishing the move or "forget the token" drops it.
- Copying a database from a URL answers with what it verified (counts on both sides).
- New Postgres databases load `pg_stat_statements` at start, so Health can show the slowest queries.
- New PostgreSQL databases run Servera's image (existing ones keep theirs); databases imported from
  Railway keep Railway's `en_US.UTF-8` collation. Restore drills and point-in-time restores use the
  database's own image and data directory.
- Two deployments of one service no longer overlap: a newer one cancels an older one still
  starting, and an older one that finishes late never replaces a newer one (with a volume, two
  database processes could otherwise start on the same data).
- The database password reset moved from Settings → Backups to Settings → Database.
- When no Cloudflare token is set and a domain's DNS is on Cloudflare, the domain says so and
  offers to connect Cloudflare.

- Upgrades apply the new version's stack definition and run the new version's upgrade script;
  a failed upgrade also restores the previous stack files.
- The installer pins the exact version it installed, even when asked for `latest`.
- The dashboard's session cookie is `__Host-servera_session` over HTTPS, so apps on subdomains next
  to the dashboard cannot set or overwrite it.
- The installer turns SSH password login off when a key is installed (`--keep-ssh-passwords` to
  keep it), and adds an hourly SMART check; RAID and disk problems raise alerts
  (`node.raid_degraded`, `node.disk_failing`) and show on Servers.

### Fixed

- Settings → Updates said "the release feed answered 404" while only release candidates were
  published: an installation on a final release is now offered final releases, one on a release
  candidate the next candidate too, and no release yet is not an error. A build from source whose
  commit is all digits was taken for a release.
- A deployment superseded while its image was being pulled showed as failed instead of cancelled.
- Restoring a MySQL 9.7 backup failed with "GTID_PURGED cannot be changed"; existing backups
  restore too.
- A service could be given the storage gateway's host name (`s3.<base domain>`) as a custom domain
  and receive the buckets' traffic; Servera's own host names are now refused.
- Project-limited tokens could list Railway projects and build import plans; they are refused,
  as the import itself was.
- `/cli/install.sh` refuses a Host header that is not a host name, as it is written into the
  script.
- A database deployment superseded while its image was being checked showed as failed instead of
  cancelled.
- A MariaDB database (its image has no `mysql*` tools since 11) could not be backed up, drilled,
  restored, given a new password or opened in the terminal. All of them find MariaDB's client now.
- A service's private name could stop resolving for a moment when it was redeployed, restarted,
  rebuilt or moved, and a client that cached that failure (Bun, Envoy, systemd-resolved, nginx's
  `resolver`; on real servers for up to an hour) kept failing after the service was back. Every
  service now has one stable private address per node: its names never stop resolving and never
  change address ([ADR 0028](docs/adr/0028-stable-service-addresses.md)). Nodes whose agent is not
  upgraded yet keep working as before.
- The Variables tab did not recognise `${{NAME}}` references to the service's own variables (as
  Railway's imports use, `${{RAILWAY_PRIVATE_DOMAIN}}`) and so never showed their values. It now
  shows what every reference resolves to, and lists the variables Servera provides.
- A database (any service with a volume) whose new deployment did not start stayed down: its
  previous deployment had been stopped first, so two processes never share its data. The previous
  deployment is now restored automatically, unchanged, and a `deployment.restored` webhook is sent.
- Valkey ran as root: Servera's command started the server directly, skipping the image's
  entrypoint. It now starts through the entrypoint, which runs it as the `valkey` user; existing
  databases move on their next deploy.
- A database keeps its private address when it is redeployed, restarted or rebuilt. Apps that
  cache a name's address (Bun, Java, nginx) used to keep connecting to the old container and fail
  until they were restarted.
- Redeploying a service with a volume could start the new container a moment before the old one
  stopped, so two database processes could briefly open the same data directory. The new container
  now starts only after the old one is gone.
- Every redeploy of a service whose image declares a `VOLUME` (PostgreSQL 17 and older, many
  others) left an unnamed Docker volume behind, slowly filling the disk. They are now removed with
  their container; the service's own volumes are never touched. Old ones can be removed with
  `docker volume prune`: without `-a` it removes only unnamed volumes no container uses.
- A database rebuild started in the first minute after Servera started was stopped as if it had
  been interrupted by the restart.
- Copying a MongoDB database (from Railway or a URL) failed at once: the copy ran under a shell
  without `pipefail`. Note that a MongoDB copy brings the source's users too, so the copy answers to
  the source's credentials (the same ones after a Railway import).
- Importing from Railway, every project of a real account was moved and checked end to end, and
  these now come over faithfully:
  - Redis data (copied by replication, every key type with its expiry), next to Postgres and MongoDB;
  - Postgres roles, owners and grants, so apps that connect as their own role keep their access; a
    copy also works when the app's migrations already created the schema (partitioned tables included);
  - variables that name a service's `*.up.railway.app` address now point at its Servera address;
  - references to services with dots or spaces in their names (`${{"api.example.com".URL}}`);
  - a Dockerfile chosen with the `RAILWAY_DOCKERFILE_PATH` variable;
  - Railway private names that differ from the service name (`precious-elegance.railway.internal`);
  - names with accented letters get readable addresses (`kultur`, not `k-lt-r`).
- Cron services: a run no longer kills the previous one that is still running (it is skipped, as on
  Railway); a service without a start command runs its image's command; runs get the service's
  volumes; schedules are in UTC; a run may take up to 24 hours.
- A custom domain such as `api.example.com` reaches its own service when another service has
  `*.example.com`.
- Restarting or upgrading Servera no longer interrupts connections between services on different
  servers for a moment.
- A server's connection to Servera dropping for a moment no longer fails what was running there: a
  build, backup or one-off command finishes and reports when the server is back (within two
  minutes), and deployments wait up to five minutes for an offline server instead of failing.
- Settings that come from a repository's `railway.json` no longer show as unsaved changes.

- A point-in-time restore could miss a WAL segment the archive was moving at that moment, and the
  restored database then failed to start, again on every restart. Restores now check that the WAL is
  unbroken, fetch a missing segment again, and if one is gone for good, restore to the last
  transaction before it and say so. Copying data into a container now fails when its source fails
  half-way, instead of passing on a short copy.
- A project whose database fails to start can be deleted: the dialog explains why the final backup
  failed and offers Delete Without Backup (recorded in the audit log).
- Imported custom domains no longer show as working before their DNS points at Servera.

### Upgrade notes

- Everyone signs in once more after upgrading: the session cookie has a new name over HTTPS.
- From the 0.1.0 release candidates, run the installer again instead of `upgrade.sh`: their upgrade
  script cannot take over the new stack definition.
- Running services keep the image they run; their next deployment records its digest (a
  database's, the image it already runs). The first check, a few minutes after the upgrade, asks
  each server which image its services run and shows which are behind their tag; take those
  updates when it suits you.
