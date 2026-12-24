# 0027. Servera's database images, declared extensions, stable collation and rebuilds

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

A database is only as useful as what its image ships. Postgres ran `postgres:18-alpine`: PostgreSQL
and its own contrib modules, nothing else. pgvector, PostGIS, pg_cron and TimescaleDB, which many
projects need, could not be installed. Alpine also hides a trap: musl has no locale support, so text
sorts by byte order whatever the database's collation says; moving such a database to a glibc image
would silently change the order its text indexes were built in and corrupt them. Every project's
needs are different; the platform cannot be the reason one is not met.

## Decision

1. **Servera's PostgreSQL images.** `servera-postgres:<major>` for 16, 17 and 18: the official
   Debian image, unchanged (same entrypoint, variables and data layout), with the extensions people
   reach for from PostgreSQL's own apt repository: pgvector, PostGIS (raster, topology, SFCGAL),
   pgRouting, H3, pg_cron, pg_partman, TimescaleDB (the Apache-licensed edition that the repository
   ships), Apache AGE, pg_repack, pgaudit, hypopg, pg_hint_plan, pg_qualstats, pg_stat_kcache,
   pg_wait_sampling, plpgsql_check, pldebugger, wal2json, pg_failover_slots, http, pg_ivm, RUM,
   orafce, ip4r, prefix, unit, semver, periods, tdigest, hll, set_user, pgTAP, pg_uuidv7, the MySQL,
   SQL Server and OGR foreign data wrappers, PL/Python and PL/Perl, plus everything in contrib. A
   test creates every one of them in each major. The image is about 1.3 GB (the official one 0.7 GB;
   PostGIS and GDAL are most of the difference), pulled once per server.
2. **Built, signed and pinned like Servera itself.** The release workflow builds them for amd64 and
   arm64 with SBOM and provenance, signs them, and tags `<major>-<servera version>`; installs built
   from source build them locally. A database keeps the image it was deployed with: a new Servera
   version makes its image an *available update*, applied as a change like any other, never a
   surprise restart.
3. **Version choice and a collation that never moves.** A new Postgres can be 16, 17 or 18 (18 by
   default). It is initialised with PostgreSQL's builtin `C.UTF-8` collation (17 and 18; 16 uses
   glibc's `C.UTF-8`): code-point order, independent of the operating system, so no image or OS
   update can ever invalidate a text index. Sorting by a human language stays available per column or
   query with ICU collations. A database imported from Railway keeps the source's collation
   (`en_US.UTF-8`), so the imported app sorts exactly as before.
4. **Extensions are declared.** A Postgres service lists the extensions it must have
   (`database.extensions` in its configuration). Installing one adds it there and creates it; one
   that must be loaded when PostgreSQL starts (pg_cron, TimescaleDB, pgaudit, pg_stat_statements,
   pg_qualstats, pg_stat_kcache, pg_wait_sampling, set_user, pg_failover_slots) is a change to deploy:
   Servera adds its library to the start command and, once the deployment runs, creates the
   extension itself. Removing one drops it and takes it off the list.
5. **Rebuilds move a database safely.** Moving to another image family (Alpine to Servera's image),
   another major (16 to 18) or another collation goes through one mechanism: the database is made
   read-only, a new data directory is initialised next to the current one on the same volume with
   the new image, the data is copied into it (roles, owners and grants included) and verified by
   counting the rows of every table on both sides, and the service is switched to it. The previous
   directory and image stay until the person finishes the rebuild, so **Roll Back** is a restart.
   Writes are refused only while the copy runs; reads keep working. The setting that refuses them
   outlasts restarts, so a rebuild that broke off is undone until the database has answered, also
   after a restart of Servera, and until then it says that the database takes no writes.
   In practice: the new cluster always gets a directory of its own
   (`/var/lib/postgresql/<major>/rebuild-<id>`), because the official 18+ entrypoint refuses to
   initialise its default directory while another cluster's data is on the volume. Each cluster has
   its own WAL: the local archive of the previous one moves aside at the switch (the old container
   stops before the new one starts, so neither ever archives into the other's directory), its last
   segments are shipped under its own off-site prefix, and the new cluster ships under a new prefix.
   Base backups record their cluster (image, data directory, WAL prefix), and point-in-time recovery
   uses the cluster that ran at the target time, so a Roll Back never mixes two histories.
6. **Any image that keeps the official contract.** A Postgres service can run a custom image (Citus,
   ParadeDB, PGroonga, a team's own build) as long as it uses the official entrypoint, variables and
   layout. Servera reads the image's major version before deploying it and refuses one that does not
   match the data directory, offering a rebuild instead.
   In practice: the image runs once without a network, with the volume read-only, before the
   database stops. That run reports the image's major (`postgres --version`, `PG_MAJOR` as a fallback),
   its libc, the extensions it ships, the libraries it preloads, and the clusters on the volume
   (directories with both `PG_VERSION` and `global/pg_control`). A deployment is refused for:
   another major; a `PGDATA` beside the volume's cluster; a libc change under a libc-locale
   collation; an extension in use the image lacks. The start command keeps the image's own preloads
   first (Citus requires it). A rebuild can target a custom image the same way.
7. **The other engines.** Redis uses Valkey's bundle image (JSON, Bloom, Search, LDAP modules); MySQL
   offers 8.4 LTS and MariaDB; MongoDB offers its supported majors.
   In practice for Redis: `valkey/valkey-bundle:<major>-alpine`, 9 by default and 8 on request,
   started through `bundle-docker-entrypoint.sh`, which loads the modules and drops to the `valkey`
   user (Servera's earlier command ran `valkey-server` directly, as root; a deploy moves it to the
   image's entrypoint). Before another image replaces a database, the running server compacts its
   data into one snapshot (`BGREWRITEAOF`, or `BGSAVE` without AOF): an AOF's increments are
   commands the next server replays, a module's among them even for keys since deleted. Then the
   image runs once against the volume, read-only, and its own `check-rdb` reads that snapshot (the
   AOF's base, else `dump.rdb`): an RDB from a newer server or another family is refused there. `check-rdb`
   reads module data without the module, so the running server is asked instead which loaded
   modules hold keys (`SCAN TYPE`, `FT._LIST`), and an image without one of them is refused.
   In practice for MySQL and MariaDB: their LTS releases only (MySQL 9.7 and 8.4; MariaDB 12.3, 11.8,
   11.4 and 10.11), with MySQL's variable names for both. Measured before deciding: MySQL refuses to
   start on data of a newer release ("Downgrade is only permitted between patch releases"), MariaDB
   starts on it without supporting it, neither opens the other's data, and both upgrade in place.
   So a deploy reads the server that last opened the data (`mysql_upgrade_history`,
   `mariadb_upgrade_info`) and refuses another family, an older release, or a MySQL more than one
   LTS ahead; an upgrade takes a backup first. MariaDB's images ship no `mysql*` tools since 11, so
   backups, drills, restores, password changes and the terminal find either client.
   In practice for MongoDB: 9.0 by default, 8.3, 8.0 and 7.0: the releases MongoDB still supports.
   Measured before deciding, with every pair of 7.0, 8.0, 8.2, 8.3 and 9.0: a server starts on data
   in the format (`featureCompatibilityVersion`) of its own series, of the one before it or of the
   last major release before it, and otherwise exits and leaves the data as it was. A newer server
   keeps the format until it is told to raise it, and until then the older one opens the data again.
   So a deploy compares the image (`mongod --version`, run without a network) with the format the
   running server reports, refuses what cannot open it, and takes a backup before any change of
   series. Raising the format cannot be undone, so it is a person's step of its own (**Finish…**),
   not a part of the deploy: an upgrade that breaks an app is taken back by deploying the image
   before.

## Alternatives considered

- **Variants per need (a geo image, a time-series image):** the first project that needs vectors
  *and* geography falls between them, and every variant is another image to build and patch.
- **Keep Alpine and compile extensions from source:** possible, but every extension becomes ours to
  build for every major, and the collation problem remains.
- **The full TimescaleDB build (Timescale License):** its compression and continuous aggregates are
  under a license that restricts offering the database as a service. The Apache edition is the
  default; the full one runs as a custom image (`timescale/timescaledb-ha`), the person's choice.
- **Physical upgrades (`pg_upgrade`) for majors:** faster for very large databases, but needs both
  majors' binaries in one image and cannot change collation or image family; the logical rebuild
  covers all three and verifies the result. `pg_upgrade` can come later for large databases.

## Amendment: Redis itself (2026-12-11)

Redis 8 added AGPLv3, an open-source licence, beside RSALv2 and SSPLv1, and builds in what Valkey
lacks (time series, vector sets). Servera now offers Redis's official image as a second template,
**Redis** (`redis:8.2-alpine`, 8.12 on request), beside **Redis (Valkey)**, which stays the
default: BSD-licensed, and what Linux distributions and clouds moved to. The two share their port,
data directory, variables, backups and checks. Servera's start command follows the image it runs
(`valkey-server` through the bundle's entrypoint, `redis-server` through Redis's), its tools use
the image's own CLI, Redis 8's built-in modules count as loaded, and Redis's `ReJSON` is the same
module as Valkey's `json` for the data checks. Updates stay within a family. A Compose file's or a
Railway project's Redis becomes Redis of the same or the nearest newer series: Railway replicates its
data into the copy, and a server loads only data written by the same or an older version of its
own family.

## Consequences

- Images are three more artefacts per release, about 3 × 450 MB compressed in the registry.
- Existing databases stay on their image until rebuilt; the dashboard offers the rebuild.
- Backups, restore drills and point-in-time recovery run against the new image in their tests.
