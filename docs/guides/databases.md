# Databases

**+ → Database** makes a PostgreSQL, MySQL, MariaDB, Redis or MongoDB with its volume, a password and a
[backup every day](backups.md). An app beside it reaches it with a
[variable](variables.md#references) such as `${{Postgres.DATABASE_URL}}`. What is in it is under **Data**
([below](#browse-query-and-check)).

## How long a version is supported

Settings → **Version** shows the release a database runs and, when you point at it, the date its security
fixes end, from the [version catalog](../adr/0029-pinned-images-and-version-catalog.md). Six months before
that date, and after it, the row says so in amber and the database is in the
[list of what needs you](needs.md), with the way to upgrade. Patch releases of the one it runs are offered
as an update ([images](images.md)).

## Licenses

| Database | License |
| --- | --- |
| PostgreSQL | PostgreSQL License |
| Redis (Valkey) | BSD-3-Clause |
| Redis | AGPL-3.0 |
| MySQL, MariaDB | GPL-2.0 |
| MongoDB | SSPL-1.0 |

The SSPL asks something of whoever offers MongoDB itself to others as a service, not of an app that uses
it. What the AGPL asks is told under [Redis](#redis-valkey-or-redis-itself).

## PostgreSQL versions and image

A new PostgreSQL database runs Servera's PostgreSQL image ([ADR 0027](../adr/0027-database-images.md)):
the official Debian-based image, unchanged, with the extensions people need from PostgreSQL's own
package repository. **+ → Database → PostgreSQL** creates 18; type "postgres 17" or "postgres 16" to
choose an earlier major (config as code: `postgres({ version: "17" })`).

A new database sorts text with PostgreSQL's builtin `C.UTF-8` collation (17 and 18; glibc's `C.UTF-8`
on 16): code-point order, which no operating system or image update can change, so text indexes
never need rebuilding after an update. To sort by a language, use an ICU collation where it matters:
`ORDER BY name COLLATE "tr-x-icu"`, or a column created with one. A database imported from Railway
keeps Railway's collation (`en_US.UTF-8`), so the imported app sorts as before.

A database keeps the image it was deployed with. When a newer Servera ships a newer build of the
same major, Settings shows it as **Newer image**, with **Update**: a change to deploy, with
the same data. Databases created before Servera shipped its own image keep running `postgres:18-alpine` until
they are rebuilt.

### Custom images

A database can run any image built on the official PostgreSQL image, keeping its entrypoint,
variables and data directory: Citus, ParadeDB, PGroonga, `timescale/timescaledb-ha`, or a team's
own build. Set it in Settings → Advanced, with **Use Another Image…** in the menu of its Image, and
deploy (project admins).

Before a deployment stops the database for a new image, Servera runs the image once, without a
network and with the volume read-only, and refuses it when it cannot open the data. The database
keeps running as it was, and the deployment's detail says why:

| Refused when | Why |
| --- | --- |
| The image's major differs from the data directory's | PostgreSQL cannot open another major's files. Rebuild instead, which copies the data. An older major is refused outright. |
| The image would start in an empty directory while the volume holds a cluster elsewhere | Its `PGDATA` differs from the database's: the app would see an empty database. |
| The image is built on another libc (Alpine's musl or glibc) and the database sorts by a libc locale such as `en_US.utf8` | The two sort text differently, so text indexes would no longer match their data. A code-point collation (`C`, `C.UTF-8`, builtin) is safe on both. |
| A database uses an extension the image does not ship | Queries using it would fail after the switch. |
| The image does not set `PGDATA` | It does not keep the official image's contract. |

The start command is fitted to the image too. The libraries the image loads itself (from its
`postgresql.conf.sample` or its command, such as Citus's `citus`) stay first in
`shared_preload_libraries`. A declared extension's library is loaded when the image ships the
extension. A server running an older agent skips the check and says so in the build log.

## Rebuilds: another image, major or sorting

Settings → **Version** has **Upgrade…** while there is a newer major, and **Rebuild…** when
there is none. Both move the database with the same mechanism: to a newer major (16 to 18, for
example), to Servera's image, to an image of your own, or to another sorting. The dialog then ticks
off its steps; closed, the row goes on saying which one it is at.

1. **Writes pause.** New transactions are read-only; sessions in the middle of a write are ended (their
   transaction rolls back), so nothing commits after the copy starts. Reads keep working.
2. **Every database is copied** into a new cluster, initialized by the new image in a directory of its
   own on the same volume (`/var/lib/postgresql/<major>/rebuild-…`): roles with their passwords, every
   database with its owner, settings, grants, extensions and data.
3. **Every table is counted on both sides.** If a count differs, or anything fails, the new directory
   is removed and the database is writable again, as it was. When its server cannot be reached just
   then, that happens as soon as it can, and Version says so until it has.
4. **The database restarts on the new data** (a few seconds), and a base backup of the new cluster is
   taken right away, so point-in-time recovery covers it from the start.
5. **The old data stays** until you **Finish…**: **Put Back…** restarts the database on it, as it was
   at the switch (what was written since is lost). Finish removes it and frees the space, and is
   refused once going back has begun; a rebuild left unfinished for a week is listed as needing attention.

The volume needs about the size of the data free. A database with a standby is rebuilt without it:
remove the standby first and add it again after. When one of the two is in the way, the dialog says only
that, with the way there. A major can only go up: a dump loads into the same or a newer PostgreSQL.

**Onto a custom image.** Choose **Another image** and give its reference (API: `{"image":
"citusdata/citus:14.2.0-pg17"}`). Servera pulls it and reads its major, which decides the version,
and refuses it before anything is copied when it is not a PostgreSQL image keeping the official
contract, is an older major or an older release of the same major (a dump can carry what only the
newer release knows, such as 17.12's column options), or lacks an extension a database uses.

**Sorting.** A rebuild sorts by code point (builtin `C.UTF-8`) unless the database sorts by a
language's rules (a glibc locale such as `en_US.UTF-8`, as Railway imports do), in which case you
choose to keep it. Databases on the Alpine image already sort by code point, whatever their locale
says (musl has no language rules), so the order is unchanged.

Each cluster has its own WAL: the previous cluster's archive and its copy elsewhere stay under their
own prefix, and point-in-time recovery picks the base backup of the cluster that ran at the time you
ask for. For a very large database (hundreds of GB) the copy takes a while, during which writes wait;
plan it for a quiet hour.

## Extensions

Settings → **Extensions** opens a list: what is installed, then every extension the image
ships, by category (AI & search, Geography, Time series & analytics, Graph, Jobs & partitions,
Monitoring & tuning, Security, Foreign data, Languages & development, Data types), searchable.
Among them: pgvector, PostGIS (raster, topology, SFCGAL), pgRouting, H3, TimescaleDB (the Apache
edition), Apache AGE, pg_cron, pg_partman, pg_repack, pgaudit, hypopg, pg_hint_plan, pg_qualstats,
pg_stat_kcache, pg_wait_sampling, plpgsql_check, http, pg_ivm, RUM, orafce, ip4r, pgTAP, pg_uuidv7,
the MySQL, SQL Server and OGR foreign data wrappers, PL/Python and PL/Perl, and all of contrib.

Installed extensions are **declared** with the service (`database.extensions` in its settings,
`extensions` in `servera.ts`): after every deploy Servera creates the ones that are missing, so a
restored or recreated database gets them back.

- Most are created at once when you install them.
- Those marked **Loads at start** (pg_cron, TimescaleDB, pgaudit, pg_stat_statements, pg_qualstats,
  pg_stat_kcache, pg_wait_sampling, set_user) need PostgreSQL to load their library when it starts.
  Installing one is a change to deploy ("Extensions loaded at start" in
  [Review](changes.md#review)); deploy it, and Servera adds the library to the start command and
  creates the extension once the deployment is live. pg_cron runs its jobs in the service's database;
  TimescaleDB's telemetry is off.
- **Remove** drops the extension and takes it off the list; a library loaded at start leaves with
  the next deploy. PostgreSQL refuses to drop one a table still uses.

Extensions the image does not ship (Citus, PGroonga, pg_net, pgmq) need a custom image that has
them: see [Custom images](#custom-images) above.

## Connection pooling

PostgreSQL allows 100 connections by default, each a process of its own. Apps that open many (a pool
per replica, serverless functions, many workers) run out long before the database is busy.
Settings → **Connection pooling** is a switch that puts PgBouncer in front of the database:

- It applies at once, with no deploy, and the database keeps running. Turning it off removes
  PgBouncer the same way.
- Apps opt in by using `DATABASE_POOL_URL` (`${{Postgres.DATABASE_POOL_URL}}`, to copy under the
  switch): the same user, password and database as `DATABASE_URL`, on port 6432 of the database's
  private name. Every role of the database can sign in through it with its own password.
- **Pool size** is how many PostgreSQL connections each user and database pair may use (20 by
  default); thousands of clients share them.
- PgBouncer runs in transaction mode: a connection is the client's only for a transaction. Prepared
  statements work. `LISTEN`/`NOTIFY`, session advisory locks and `SET` (other than `SET LOCAL`) do
  not: keep `DATABASE_URL` for them, and for migrations.

See [ADR 0062](../adr/0062-connection-pooling.md).

## Redis: Valkey or Redis itself

Two Redis databases are offered ([ADR 0027](../adr/0027-database-images.md)):

| | **Redis (Valkey)**, the default | **Redis** |
| --- | --- | --- |
| Image | Valkey's bundle, `valkey/valkey-bundle:9-alpine` (8 on request) | Redis's official image, `redis:8.2-alpine` (8.12 on request) |
| Modules | JSON, Search (with vectors), Bloom filters, LDAP | JSON, Search (with vectors), Bloom filters, **time series**, **vector sets**: built into Redis 8 |
| License | BSD-3-Clause | AGPLv3, or RSALv2 or SSPLv1 if you prefer either |
| Choose it when | almost always: every Redis client works with it | an app uses `TS.*` time series, vector sets, or another feature only Redis has |

Both speak the same protocol, get the same variables (`REDIS_URL`, `REDIS_PASSWORD`…), backups,
browser, Health view and TCP proxy with TLS, and run as their image's own user. AGPLv3 asks for
the source of changes made to Redis itself when it is offered over a network; Servera runs Redis
unchanged. 8.2 is Redis's long-term series (supported until 2030) and the default; 8.12 is the
newest.

- Dashboard: **+ → Database**, then **Redis (Valkey)** or **Redis** (type a version: `redis 8.12`).
- CLI: `servera add -d redis` adds Valkey, `servera add -d redis-official` adds Redis.
- Config as code: `redis()` is Valkey; `redis({ engine: "redis", version: "8.2" })` is Redis.
- A Compose file's `redis` or `redis/redis-stack` image becomes Redis, and a `valkey` image
  Valkey ([Compose import](compose.md)). A Railway project's Redis is imported as Redis of the same
  series, so its data copies across.

Settings shows the server's **Version** and the **Modules** it loads. **Update…** moves a
database to the newest image of its own family: an older Valkey to Valkey's bundle, a
Redis older than 8.2 to Redis 8.2. It is a change to deploy, with the same data. A database does not
move between families on its own: Redis cannot read the data Valkey 8 and later write.

Before a deployment stops the database for another image, the database compacts its data into one
snapshot (an AOF rewrite, as Valkey does on its own from time to time), and Servera checks the image
can load it, refusing it otherwise (the database keeps running, the deployment says why):

| Refused when | Why |
| --- | --- |
| The image's own `check-rdb` cannot read the snapshot on the volume | A server loads data written by the same or an older version of its own family: Valkey 8 cannot read Valkey 9's, and Redis cannot read Valkey's. |
| The database holds keys of a module (JSON documents, Bloom filters, search indexes) the image does not load | The server would not start on data of a type it does not know. Delete that data first, or keep an image with the module. |

A database started the way Servera used to start Valkey (the server itself, as root) moves to the
image's entrypoint on its next deploy, without a change to its settings.

## MySQL and MariaDB versions

**+ → Database → MySQL** creates MySQL 9.7 LTS and **MariaDB** MariaDB 12.3 LTS; type "mysql 8.4",
"mariadb 11.8", "mariadb 11.4" or "mariadb 10.11" for an earlier LTS release (config as code:
`mysql({ version: "8.4" })`, `mariadb({ version: "11.8" })`). Only LTS releases are offered: MySQL's
innovation releases cannot go back to an LTS. Both use the same variables (`MYSQL_ROOT_PASSWORD`,
`MYSQL_URL`, `MYSQLHOST`…), as Railway's template does; MariaDB's image accepts them.

Settings → **Version** shows the release and offers the next LTS release as an
**Upgrade…**: a change to deploy that upgrades in place. The deploy backs the database up first
(trigger `pre-upgrade`) and does not upgrade if that backup fails; the server converts the data
when it first opens it (MariaDB's system tables through `MARIADB_AUTO_UPGRADE`). There is no way
back from an upgrade: to undo one, restore the backup into a new database.

Check an upgrade's release notes for what it removes before you take it: MySQL 9.7 has no `MD5()` or
`SHA1()` functions any more, for example, so an app that calls them in SQL fails on it. This is why an
import from Railway keeps the series it ran (Railway's `mysql:8` becomes MySQL 8.4).

Before a deployment stops the database for another image, Servera reads which server last opened
the data (MySQL's `mysql_upgrade_history`, MariaDB's `mariadb_upgrade_info`) and refuses, with the
database left running:

| Refused when | Why |
| --- | --- |
| The image is MySQL and the data MariaDB's, or the reverse | Neither opens the other's files. Create a database of the other kind and copy the data. |
| The image is an older release than the data's (beyond a patch release) | MySQL does not start on it; MariaDB starts but does not support it. |
| A MySQL image more than one LTS release ahead (8.0 data on 9.7) | MySQL upgrades one LTS at a time: 8.0 to 8.4, then 9.7. |

## MongoDB versions

**+ → Database → MongoDB** creates MongoDB 9.0; type "mongodb 8.3", "mongodb 8.0" or "mongodb 7.0" for an
earlier release (config as code: `mongo({ version: "8.0" })`). A database that exists keeps the release it
runs.

Settings → **Version** shows the release, how long it is supported, and the newer ones it can move to as
an **Upgrade…**. MongoDB upgrades in two steps:

1. **Upgrade…** is a change to deploy. The deploy backs the database up first (trigger `pre-upgrade`) and
   does not upgrade if that backup fails. The newer release then runs on the data as it is, in the older
   release's format, so you can still go back: set the image in Settings to the one before and deploy.
2. **Finish…** appears under the version after that. It moves the data to the new release's format
   (MongoDB's `featureCompatibilityVersion`) without a restart. Do it once your apps work: the older
   release cannot open the data from then on. Servera never does it on its own, and the next upgrade is
   offered only after it.

From 7.0 the next step is 8.0; from 8.0 it is 9.0, directly or by way of 8.3. Check the release notes for
what an upgrade removes before you take it.

Before a deployment stops the database for another image, also when a tag such as `mongo:8` moved to a
newer series, Servera reads the image's version (`mongod --version`) and the format of the data. Any
change of release series is backed up first, and these are refused, with the database left running:

| Refused when | Why |
| --- | --- |
| The image is older than the data's format | An older release cannot open it. Before **Finish…** it still can. |
| The image is more than one step ahead (7.0 data on 9.0) | MongoDB does not start on it. |
| The upgrade before is not finished | The data is still in the older format, which the image after next cannot open. |

A backup restores into the database it was made of, whichever release that runs by then. To go back after
**Finish…**, create a database of the older release, download the backup from before the upgrade, and load
it without the accounts it holds, which would replace the new database's own:

```sh
mongorestore --uri "<the new database's connection string>" --archive=backup.archive.gz --gzip --drop --nsExclude 'admin.*'
```

## Browse, query and check

Every database (Postgres, MySQL, MariaDB, MongoDB, Redis and Valkey) has a **Data** tab next to
Overview, over the whole window: **Browse**, **Query** and **Health**. It works inside the database's
own container ([ADR 0026](../adr/0026-database-browser.md)): no port is opened and nothing is
installed on your computer. What is open is in the page's address, so it can be linked to.

### Browse

**Postgres, MySQL and MariaDB.** The tables and views are on the left, by schema when there are
several, with a field to find one when there are many. The rows of the open one are on the right and
are read as you scroll: each column's type beside its name, NULL told apart from an empty text,
numbers at the end of their column. The table you had open last opens again. How many rows there are is counted when that takes under three
seconds, and otherwise estimated ("about").

- **A column's name** opens its menu: its whole type, **Sort Ascending** or **Descending**, and a
  filter (contains, is, is not, more or less than, is NULL). The filters stand above the rows, each to
  change or to remove. Drag the end of a name to set the column's width; press it twice to fit it.
- **The right mouse button** on a value copies it, filters by it, sets it to NULL, or opens the row of
  another table it refers to; on selected rows (Shift) it copies or deletes them. Copied rows paste
  into a sheet.
- **A row** opens whole from the button at its start, or with Space: every value in full, JSON as a
  tree, a picture as one, other bytes in words, with the rows before and after a press away.
- **To change a value**, press it twice, or Enter on it, or type over it; an enum offers its values.
  **Add Row** begins a new one, and a row's menu duplicates or deletes it. In the open row values are
  changed where they stand.
- **Pasting from a sheet** fills the cells from the chosen one on. Rows that come with the names of
  their columns in the first line, as the grid copies them, are added as new ones.

Changes wait in the browser, in blue, over as many tables as you like, until **Apply** (⌘S) saves
them, each table's in one transaction. ⌘Z takes back the last one, **Discard** all of them. Every
change must still find its row by primary key, or nothing of that table is saved and it says which
change no longer matches. Nor is anything saved over what somebody else wrote since you read it: both
values are shown, and **Use Mine** or **Keep Theirs** decides. To a table without a primary key rows can only be added.

In MySQL and MariaDB the tables of every database are there but the server's own (`mysql`, `sys`, the
schemas), the app's database first. Binary values (`BLOB`, `VARBINARY`) read as hex (`0x00FF`), `BIT`
as a number and spatial values as text; these, and generated columns, are not edited here. An
`auto_increment` key can be left empty in a new row.

**MongoDB.** The collections of every database but `admin`, `config` and `local`, by database. The
documents of the open one read as trees or, with the button beside **Add Document**, as a table with
a column for every field they have. Values are in the shell's notation (`ObjectId("…")`,
`ISODate("…")`, `NumberDecimal("…")`). The filter takes what the shell takes
(`{ status: "paid", total: { $gt: 10 } }`), and so does the sort (`{ _id: -1 }` for the newest first);
in the table a column's name writes both for you.

A document's menu opens, edits, copies, duplicates and deletes it. It is edited in the same notation;
Extended JSON (`{"$oid": "…"}`) is read too, and a document keeps its `_id`. One larger than 256 KB
shows its `_id` and opens in full on request. Views are read-only.

**Redis.** Type a part of a key's name, or a pattern (`user:*`, `?` one character, `[^a]` any but
`a`). Keys are found with `SCAN`, never with `KEYS`, which would block a busy server, and more of them
are read as you scroll. Each shows its type and how long it has left. A key opens by its type: JSON as
a tree, a hash or a sorted set as a table, a list with its indexes, a stream's latest entries, a
picture as one. Binary values say what they are ("PNG image · 14 KB") instead of showing bytes.

A text is changed with **Edit**. What a hash, list, set or sorted set holds is changed like a table's
rows: press a value twice, or **Add Field**, **Add Item** or **Add Member**; the changes wait in blue,
and **Apply** writes each key's at once or not at all. A list that somebody else changed meanwhile is
left as it is. **Set Expiry…** and **Delete…** are in the key's menu, and **Add Key**
creates a key of any of these types with its first part.

### Query

SQL for Postgres, MySQL and MariaDB (several statements run in one transaction; the last one's result
is shown, or how many rows it changed), one mongosh expression for MongoDB, run on the database
chosen beside it (`db.orders.find({ status: "paid" }).sort({ at: -1 })`, an `aggregate`, a
`countDocuments`; a cursor is read up to 200 documents), and a command for Redis
(`HGETALL session:9`, `SCAN 0 MATCH user:* COUNT 100`). ⌘↵ runs it, or only the part you selected. The
editor offers the names of tables, columns, collections and commands, and what the database refuses
is said at its place in the text. A statement PostgreSQL runs only outside a transaction (`CREATE
DATABASE`, `VACUUM`, `CREATE INDEX CONCURRENTLY`) runs on its own when it is the only one. MySQL's
`DELIMITER` is the client's command and does not run here.

Queries are **read-only** unless **Allow writes** is on: they read the database's data, its catalogue
and its statistics, and nothing else. PostgreSQL, MySQL, MariaDB and MongoDB run them as
`servera_reader`, a login that can only read. Servera makes it with the first query, and again whenever
it is missing, so you will see it among the database's users; an app cannot use it. Redis runs only
commands that the server marks as reading, and a few that only tell something, such as `INFO`. What does
more says that it needs Allow writes. That includes a few things that look like reading:

- **PostgreSQL:** large objects, the settings only a superuser sees, lists of the server's files, and
  `EXPLAIN` of a statement that writes (for its plan, explain a `SELECT` with the same `WHERE`). The
  views of `information_schema` list constraints, triggers, grants and the text of views and functions
  only for their owner: ask `pg_constraint`, `pg_trigger`, `pg_get_viewdef()` and `pg_get_functiondef()`.
  Tables, columns, keys (`key_column_usage`) and sequences are there. A foreign table needs a user
  mapping for `servera_reader` or for `PUBLIC`.
- **MySQL and MariaDB:** your own functions, triggers and events (`SHOW TRIGGERS`, `SHOW EVENTS`, and the
  same in `information_schema`), `EXPLAIN` of a statement that writes, the list of replicas, and in
  MySQL `SHOW BINLOG EVENTS`.
- **Redis:** `CONFIG GET`.

A PostgreSQL query runs with the settings you gave the database's user with `ALTER ROLE … SET`, such as
its time zone. To remove the login from PostgreSQL, run `DROP OWNED BY servera_reader` first, then `DROP
ROLE servera_reader`.

With writes on, the editor is outlined in blue and **Back Up First** takes a backup in one click.
Writing needs a project admin and is in the Activity Log (without the query). A query stops after 30
seconds; a result larger than the browser takes is shortened and says so. Rows can be downloaded as CSV.
The last 50 queries are kept in this browser under **History**.

### Health

A database that is well says **Healthy**. Otherwise what needs attention comes first, in words, each
with the button that mends it or the place to do so:

- Postgres: transaction ID age, queries running for more than 30 seconds (**Cancel Query**),
  connections idle in a transaction, connections near the limit, tables that need a vacuum
  (**Vacuum**), few reads from memory, deadlocks, indexes that are never used (each with **Drop…**, and
  its statement to copy), and whether query statistics are on (**Turn On**).
- MySQL and MariaDB: queries running for more than 30 seconds (**Cancel Query**), connections near
  the limit, many reads missing the buffer pool, and tables without a primary key.
- MongoDB: operations running for more than 30 seconds (**Cancel Query**), connections near the
  limit, and a full WiredTiger cache.
- Redis: a failed snapshot or append-only write, memory near its limit and what happens there,
  refused connections, evicted keys, the share of key reads that find the key, fragmentation, and
  slow log entries.

Then the numbers. Some open: for Postgres the slowest queries (from `pg_stat_statements`) and every
table with its rows, data and index size, dead rows and last vacuum, which its menu can start; for
MySQL, MariaDB and MongoDB the largest tables or collections; for Redis the most called commands. What
a finding speaks of once it matters (connections, reads from disk, the hit rate) has no number of its
own. A number's name says what it means when you point at it.

`pg_stat_statements` is loaded at start in Postgres databases created from now on. For an older one,
**Turn On** stages the change to its start command (blue, like any change); deploy it, then **Turn
On** again creates the extension.

### Connect

The database's **Overview** has its connection string to copy, the public one once the database is
[public](tcp-proxy.md). **Connect** beside its state has everything a client asks for, each to copy: the
URL and the reference another service uses, the host, port, user, password (shown on request) and
database, for the private network, for the pool when it is on, and for the internet.

### Settings

One page: its name, its [public access](tcp-proxy.md), its password ([reset](database-passwords.md) in
the database and every service that uses it) and pooling; its version, extensions and updates; its
[standby](high-availability.md); its server, limits and volume; and its alerts. **Advanced** at the end
holds the private address, the image, the restart policy and the start command.

### API

All under `/api/v1/services/{id}/database/…?environment={env}`:

| Request | What |
|---|---|
| `GET tables` | tables and views (Postgres, MySQL, MariaDB), collections (MongoDB, `schema` is the database) |
| `GET rows?table=schema.name&offset&limit&sort&desc&filters&full&count` | a page of rows, `filters` a JSON list of `{c, op, v}`; `count=false` leaves the total out |
| `POST rows {table, changes}` | apply staged changes (`update`/`delete` by `key`, `insert`) |
| `POST query {query, write, database?}` | SQL (Postgres, MySQL, MariaDB), a mongosh expression on `database` (MongoDB), a command (Redis) |
| `GET health` | findings and statistics |
| `POST actions {action, table?}` | `vacuum`, `enable-statements`, `reset-statements` (Postgres); `cancel:<id>` (Postgres, MySQL, MariaDB, MongoDB); `finish-upgrade` ([MongoDB](#mongodb-versions)) |
| `GET extensions`, `POST extensions {name, install}` | Postgres extensions |
| `GET databases` | MongoDB: the databases a query can run on |
| `GET documents?table=database.collection&filter&sort&skip&limit` | MongoDB: a page of documents, as relaxed Extended JSON |
| `GET document?table&id=<_id as Extended JSON>` | MongoDB: one document in full |
| `POST documents {table, op, id?, document?}` | MongoDB: `insert`, `replace` (by `id`), `delete` (by `id`) |
| `GET keys?pattern&cursor&limit`, `GET key?key=<hex>`, `POST key {op, key, value?, ttl?, type?, changes?}` | Redis keys; `op: edit` applies `changes` (`set`, `add`, `remove`) to a hash, list, set or sorted set |
| `GET version` | what a database runs and how long that is supported; for a Postgres also its rebuild targets and the latest rebuild |
| `POST rebuild {version, collation}` | start a rebuild (`collation`: `codepoint` or `keep`) |
| `POST rebuild/rollback`, `POST rebuild/finish` | put the old data back, or finish a switched rebuild |
| `POST update-image` | stage the newer Servera image of the same major (applied by a deploy) |

