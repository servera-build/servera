# Import a project from Railway

Servera can recreate a Railway project from Railway's public API: services, their source and
settings, variables (with `${{…}}` references intact), shared variables, domains, volumes and
databases, and optionally their data. It **only reads** from Railway, with one opt-in exception:
copying database data adds a temporary TCP proxy to the Railway database and removes it again
(see below).

## What you need

- A Railway account token: <https://railway.com/account/tokens>. Servera keeps it, sealed, with the
  move (for the last copy and pausing the Railway apps during the cutover) and drops it when you
  finish the move ([ADR 0025](../adr/0025-moving-from-railway.md)).
- If your repositories are private: the [GitHub App](github.md) installed on their owner (or
  `SERVERA_GITHUB_TOKEN`).

## Steps

In the dashboard: **Projects → Import from Railway**, paste the token, pick the project (all of its
environments are selected; untick any you do not want), review, then **Import and deploy**. Under the
hood:

1. **Preview.** `POST /api/v1/import/railway/projects {token}` lists your Railway projects and
   environments. `POST /api/v1/import/railway/plan {token, projectId, environmentIds?}` shows exactly what
   will be created, per environment, with variable *names* only, warnings, and a checklist.
2. **Import and deploy.** `POST /api/v1/import/railway {token, projectId, environmentIds?, deploy?, copyData?}`
   creates a new Servera project with the chosen Railway environments (default: all of them; the older
   `environmentId` picks one) and deploys every service in every environment, databases first
   (`"deploy": false` to only create them). With `"copyData": true` (the
   "Copy the database data too" option), the databases' data comes along too (below).
3. **Copy volume files** of apps by hand (see "What is not imported"); databases are copied by step 2 when you choose it.
4. **Check** each service on its generated `*.<your base domain>` address.
5. **Switch** from the project's **Moving from Railway** panel (below): the last copy and the DNS
   change in one confirmed step, with Move Back.
6. Keep the Railway project until you have verified everything, then remove it on Railway and
   **Finish** the move.

The review step lists every custom domain with where its DNS points now and how it will be switched:
through Cloudflare when the connected token can edit its zone, otherwise by you. The import itself
never changes DNS: Railway keeps serving the domains until the cutover.

## Moving from Railway: the panel

An imported project shows **Moving from Railway** on its canvas (top left; it folds into a pill), for
the environment in view, until the move is finished. Each step is read from the real state:

1. **Services and settings**: done by the import.
2. **Copy the data**: each database with its last copy and what it verified: the rows of every table
   (documents of every collection, keys of a Redis database) counted on Railway and here,
   "12 tables, 3,401 rows, the same as on Railway", or which differ. **Copy Again** replaces the data
   here (a backup is taken first). It is refused once traffic has moved here, since it would
   overwrite what was written on Servera since.
3. **Check the services**: how many run, and the ones that do not.
4. **Switch traffic**: the domains with their state, and **Switch…** (owners).
5. **Remove the project on Railway**: a link to its settings on Railway, and **Finish**, which drops
   the Railway token and the panel. Servera never deletes anything on Railway.

### The cutover

**Switch…** shows what will happen before anything does:

- **Railway's apps during the switch**: *Pause them* (recommended) stops the environment's app
  deployments on Railway while the data is copied, so nothing written there is lost; the site is
  unavailable for a minute or two. *Keep them running* has no downtime, but anything written on
  Railway after the last copy starts is not brought over. When some domains must be changed by hand,
  pausing is not preselected: the site would stay down until you change them.
- **The steps, in order**: pause the apps, copy every database once more, point the domains here
  in Cloudflare, wait for the certificates, turn Cloudflare's proxy back on where it was.
- **Every domain**: the exact Cloudflare change (record by record), or the record you create
  yourself, or "Already points here".

The cutover runs on the server (closing the browser does not stop it) and the panel follows it step
by step. If anything fails before the domains are live (a copy, a DNS change, a certificate that does
not come within 10 minutes), Servera puts everything back: the replaced records, the Railway apps
running. Each step is in the audit log.

**Move Back** after a cutover restores the records Servera replaced and starts the Railway apps again.
What was written on Servera since stays here; it is not copied back to Railway.

Over the API: `GET /api/v1/projects/{id}/migration`, `GET|POST …/migration/cutover?environment=`
(`{pause, hashes, token?}`), `POST …/migration/move-back?environment=`, `POST
…/migration/copy?environment=` (`{serviceId?, token?}`), `POST …/migration/finish`, `DELETE
…/migration/token`.

### Before the DNS switch: what talks to what

Imported variables keep their values, so an app configured with its public addresses
(`PUBLIC_API_URL=https://api.example.com`) still calls the **Railway** copy of that service until DNS
moves. That is what makes the switch seamless, but while testing it means a front end on Servera can
read from and write to the production back end on Railway. Point such variables at the Servera
services' generated domains (or their private `*.servera.internal` names) while you test, if that
matters.

## Copying database data

### During the import (recommended)

With **Copy the database data too**, for each Postgres, MySQL, MariaDB, MongoDB and Redis database
Servera:

1. waits until its own copy of the database runs;
2. adds a TCP proxy to the Railway database through Railway's API (an environment patch committed
   without redeploying anything), unless one exists already;
3. copies the database into Servera after a safety backup of the target, with the user, password and
   database name the import carried over: Postgres, MySQL, MariaDB and MongoDB stream a dump over TLS
   (`sslmode=require` for Postgres; MySQL and MariaDB see [below](#mysql-and-mariadb)); Redis is copied by **replication**: the Servera Valkey becomes a
   replica of the Railway Redis, takes a full copy (every key type, with its expiry) and is detached
   again. Railway's Redis 8 writes a newer snapshot format than Valkey reads by default, so the copy
   relaxes Valkey's `rdb-version-check` for its duration only. Railway's Redis proxy is plain TCP, as
   its own `REDIS_PUBLIC_URL` is;
4. removes the TCP proxy it added, whether the copy worked or not (if that fails, the log says where to
   remove it by hand);
5. restarts the Servera services that reference the database, so they see the data.

Progress is written to the database service's deployment log. The connection URL exists only in
memory during the copy; it is never stored or logged. While the proxy exists (usually under a minute),
the Railway database is reachable from the internet with its password.

Every copy ends with a verification: the rows of each table (Postgres, partitions counted once; MySQL
and MariaDB), the
documents of each collection (MongoDB) or the keys (Redis), counted on Railway and here. The counts are
in the database's deployment log and on the Moving from Railway panel. A source that is still being
written to can differ by the writes made during the copy; the cutover's pause avoids that.

### By hand, from a connection URL

For Postgres, MySQL, MariaDB, MongoDB and Redis services, Servera can pull the whole database from a
connection URL (`redis://default:…@host:port` for Redis, `mysql://root:…@host:port` for MySQL and
MariaDB), from the service's Backups tab (**Import data from URL**) or through the API:

```
POST /api/v1/services/{id}/import-data?environment={env}
{"sourceUrl": "postgresql://postgres:…@…proxy.rlwy.net:12345/railway"}
```

On Railway, the URL is the database's public URL variable, which needs the TCP proxy enabled:
`DATABASE_PUBLIC_URL` for Postgres, `MYSQL_PUBLIC_URL` for MySQL, `MONGO_PUBLIC_URL` for MongoDB and
`REDIS_PUBLIC_URL` for Redis.
Servera first takes a **safety backup** of the target database, then replaces it with the source in
**one transaction**: the source's roles are created (with their password hashes, so apps that connect
as their own role keep working; roles that exist are left alone), the target's own schemas are
dropped, and the source is loaded with its owners and grants. The transaction is committed only once
the whole dump has arrived, so a failure anywhere leaves the target exactly as it was. A target that
already has the schema (an app's migrations ran first) is fine. The source URL is passed as an environment variable of the
command, never logged or stored. Stop writes on the source (or accept that later writes are not copied)
and repeat the import right before switching DNS.

### MySQL and MariaDB

A MySQL or MariaDB copy takes **every database** of the source (the system schemas aside: `mysql`,
`sys`, `information_schema`, `performance_schema`) with its routines, triggers and events, signing in
as `root` with the password the import carried over:

1. The connection must be encrypted. MySQL always offers TLS; MariaDB does from 11.4. A source that
   does not is refused before anything is copied.
2. The whole dump (`mysqldump --single-transaction`, a consistent snapshot of InnoDB tables) is written
   to a file in the target container first. MySQL cannot drop and create databases inside a
   transaction, so this is what keeps a source that fails half-way from touching the target.
3. Only then are the target's own databases dropped and the dump loaded (without writing the target's
   binary log).
4. Accounts other than `root` are **not** copied, as their password formats differ between releases
   and between MySQL and MariaDB: the log lists them, so you can create them again. An app that signs
   in as `root` (Railway's `MYSQL_URL`) needs nothing.

The copy goes MySQL to MySQL and MariaDB to MariaDB, as the import maps them; a newer release on the
Servera side (Railway's `mysql:8` to MySQL 9.7) is fine, as the copy is logical.

Volume files of non-database services still have to be copied by hand (for example
`railway ssh` + `tar`), an automated volume copy is planned.

## Environments

Every Railway environment becomes a Servera environment of the same name; `production` (else the first)
is the project's main one. As on Railway, each environment keeps its own:

- **services**: a service that exists only in `development` on Railway exists only there in Servera too
  (it is not shown, and cannot be deployed, in `production`);
- **settings**, including the **branch**: an app on `main` in production and on `development` in
  development keeps both, and a push to each branch deploys only its environment;
- **variables, shared variables, domains and TCP proxies**, with references pointing at that
  environment's services (`${{Postgres-dev.DATABASE_URL}}`);
- **data**: each database is copied from its own Railway environment when you choose to copy data.

The canvas is laid out from the connections: a service sits below the services that use it, so the
apps people reach come first, the services they call below them, and the databases at the bottom.
Two services that reference each other do not push the picture down; a level wider than six cards
wraps, and apps connected to nothing stand in a column beside it. Railway's API does not expose its
own card positions, but its connection lines come from the same variable references. Drag the cards
wherever you like afterwards; **Arrange** (the canvas's controls, bottom left) lays any project out
this way again, with Undo.

A generated domain outside the main environment gets the environment's name:
`<service>-<project>-<environment>.<base domain>`.

## How settings are mapped

| Railway | Servera |
|---|---|
| GitHub source (repo, branch, root directory, watch paths) | repository source, auto-deploy on |
| Docker image | image source |
| Postgres / Redis / MySQL / MariaDB / Mongo template images | Servera database templates (Servera's PostgreSQL 18, Valkey 9 with its modules, MongoDB 8; MySQL and MariaDB keep their series: `mysql:8` becomes MySQL 8.4, `mysql:9` MySQL 9.7, `mariadb:11` MariaDB 11.8) with the **same user names, passwords and database names**, so connection strings stay valid. A MariaDB stays MariaDB: MySQL cannot open its data. Data is copied for all of them ([MySQL and MariaDB](#mysql-and-mariadb): accounts other than root are listed, not copied) |
| Builder `RAILPACK` / `DOCKERFILE` (+ path) / `NIXPACKS` | Railpack / Dockerfile / Railpack (with a warning) |
| `RAILWAY_DOCKERFILE_PATH` variable | Dockerfile build with that path (Railway uses it whatever the builder setting says) |
| Build, start and pre-deploy commands | same (multiple pre-deploy commands are joined with `&&`) |
| Health check path and timeout, restart policy and retries, replicas, cron, draining seconds | same |
| Variables and shared variables | same, references kept: `${{Postgres.DATABASE_URL}}`, `${{shared.X}}`, `${{VAR}}` |
| `RAILWAY_PRIVATE_DOMAIN`, `RAILWAY_PUBLIC_DOMAIN`, IDs and names | provided by Servera under the same names (plus `SERVERA_*`) |
| `<service>.railway.internal` private hostnames | resolve on Servera's private network; a Railway private name that differs from the service name (`precious-elegance`, `acmeapi`) is kept as an alias (`networking.aliases`) |
| Custom domains (+ target port) | custom domains |
| `*.up.railway.app` domains | a generated `<service>-<project>.<base domain>` domain |
| Volume mount paths | volumes |

## What is not imported (the plan tells you)

- **Code deployed with `railway up`**: a service that Railway built from a local directory, not from
  a repository or an image, has no source Railway's API can give out (see below).
- **Volume files of apps** (not databases): Railway's API cannot read them. Copy them with
  `railway ssh` (it needs an SSH key registered on the Railway account) and `tar`, before switching.
- **Sealed variables**: Railway never reveals them; set them again in Servera.
- **Railway-only addresses**: TCP proxy host/ports (proxies are recreated with new ports, see [TCP proxies](tcp-proxy.md)), static egress IPs.
  Variables that name a `*.up.railway.app` domain of a service in the same environment
  (`VITE_API_URL`, a CORS list) are rewritten to that service's Servera domain; the plan's warnings
  list them. Those addresses stop working when the Railway project goes away, and until then they would
  send the copy's traffic to Railway.
- **Not yet supported settings**: app sleeping, multi-region placement, CDN/edge rules.
  Each one appears as a warning on the service it affects.
- PR environments are skipped (they come and go with pull requests).
- **Canvas groups** (Railway's named groups of cards): not kept; the canvas is laid out from the
  connections instead.
- **Railway database extras**: image auto-updates (`source.autoUpdates`), the high-availability
  conversion offer, volume size and usage alerts. Servera's database templates pin their images and
  take a daily backup of every database (14 days), which covers Railway's daily and weekly volume
  backup schedules.

### Services deployed with `railway up`

The plan warns "no source (CLI uploads cannot be imported); connect a repository or image" for such a
service. Everything else about it comes over: its variables, domains, health check, build settings
(Dockerfile path, Railpack) and its databases with their data. On the canvas its card reads **No
source yet**; it is not deployed, and the Moving from Railway panel waits for it before the switch.

Give it its code in one of three ways, then check it on its generated address as usual:

- **From the directory you deployed on Railway**, the way `railway up` did:

  ```bash
  servera link     # pick the project, environment and service
  servera up
  ```

- **With your AI agent**: ask it to deploy the directory to the service; it uses the MCP tool
  `deploy-directory` ([AI agents](agents.md)).
- **From a repository**: push the code to GitHub and choose the repository under the service's
  **Settings → Source**. Servera then deploys every push to its branch, which Railway did not do for
  this service.

To avoid the step, connect the service to a repository on Railway before importing; the import then
takes the repository and its branch like any other service.

## Note on Railway config files

Railway stops reading `railway.json` / `railway.toml` on 2027-01-01. Values from those files override the
dashboard at deploy time on Railway but are not part of the API data. Servera reads the same files at
build time with the same precedence ([config as code](config-as-code.md)), so an imported service keeps
behaving as it did; the build log lists any keys Servera ignores.
