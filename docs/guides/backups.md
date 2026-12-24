# Backups

Every database Servera makes is backed up every day, and Postgres and MySQL can go back to any second.
Two things are left to you: a storage elsewhere, so that losing the server does not lose the backups
with it, and the recovery kit that opens them.

| | What it gives you |
|---|---|
| A backup every day | one to go back to per day, kept 14 days |
| Point-in-time recovery | any second since a moment, not only the last backup ([Postgres](#point-in-time-recovery-postgres), [MySQL and MariaDB](#point-in-time-recovery-mysql-and-mariadb)) |
| [Copies elsewhere](#copies-elsewhere) | the backups survive the loss of the whole server; buckets are copied every hour too ([buckets](buckets.md#backup-and-restore)) |
| A [test restore](#test-restores) every week | proof that the newest backup can be brought back, from its copy elsewhere |
| [An eye on the tables](lost-tables.md), every minute | when tables disappear from a Postgres database, Servera says so and opens them again |
| A backup before every risk | before a restore, an import, an upgrade and a move, and before a database is deleted |

## The Backups page

A database's **Backups** says first what matters: from when its data can be brought back.

- *Can go back to any second since 12 December, 14:03*, with point-in-time recovery; otherwise when the newest good
  backup was made. Under it: when the last test restore passed. It never says more than was measured:
  a database that is stopped, or whose schedule fell behind, is not shown in green.
- What is wrong stands there instead, in red, with its reason, what still holds and the button that
  mends it.

**Restore…** is the one button. Where any second can be chosen, it asks for a moment: type the time, or
choose it in the list of what happened around the database (deployments of the apps that use it,
backups, earlier restores and imports). It opens just before the last deployment, or, from the ⋯ of a
backup, at that backup. Then it asks where to:

- **Into a new database** beside this one, which is not changed. Its name begins with the moment
  (*11:56 postgres*). See
  [the apps that use it](#the-apps-that-use-a-restored-database).
- **Over** this one, after backing up what it holds now. Only from a backup, not to a moment between
  two.

Without point-in-time recovery it asks which backup, and puts that one back in place.

The backups follow, newest first. Behind ⋯ on a row: **Restore…**, **Download** (the file of the
engine's own tool, from the server or decrypted from its copy elsewhere; the time in its name is UTC) and
**Delete…** (here and elsewhere). All three need a project admin, and a backup is not deleted with an
API token: that is done in the dashboard or an app.

Then how it is backed up, a line each, saved as you change it: **Back up**, **Keep for**,
**Point-in-time recovery**, **Test a restore**, and **Copies elsewhere**, which leads to the
installation's settings. Behind ⋯ beside **Restore…**: **Back Up Now**, **Test Restores…** and
**Import Data…**, which copies a database that runs elsewhere into this one
([by hand, from a connection URL](import-from-railway.md#by-hand-from-a-connection-url)).

An app's volume has the same page ([volumes](volumes.md#backups)).

## What is backed up

| Engine | Backup | Restore |
|---|---|---|
| Postgres | logical dump (`pg_dump -Fc`) **and** a physical base backup (`pg_basebackup`), plus WAL every minute | logical: in place. Point in time: into a new database |
| MySQL, MariaDB | dump (gzip), plus the binary log every minute | in place. Point in time: into a new database |
| MongoDB | `mongodump --archive --gzip` | in place |
| Redis (Valkey) | RDB snapshot | by hand, from the downloaded file |

Every backup has a SHA-256 checksum. A restore does not use a file whose checksum does not match: it takes
the copy elsewhere, and fails when there is none or that one is damaged too. A download of a damaged file
fails instead of ending with a wrong one.

No restore and no test restore fills the server's disk: one that does not fit is refused before anything is
changed, and one that turns out larger is stopped in time. Postgres is then as it was. MySQL, MariaDB and
MongoDB hold a part of the backup, and what they held before is in the backup made just before.

A MongoDB's backup holds its accounts too. A restore brings them back with the passwords they had, all but
the database's own (`MONGO_INITDB_ROOT_USERNAME`), whose password stays the one in its variables. An
account made since the backup stays.

Only one restore or import runs at a time per database. It goes on when you leave the page, and the page
says how it ends. A new database whose data could not be brought is removed again. A backup that a restart
of Servera cuts off is listed as failed, and is made again with the schedule or with **Back Up Now**.

## How often

Backups → **Back up**: every day (the default, at 03:17 UTC; the page shows it in your time), every 6
hours, every hour, a custom cron expression in UTC, or never. More often means less to lose when
something goes wrong. **Keep for** sets how long: 3 to 90 days.

Only a project admin can change a schedule that is on, keep fewer days, or turn point-in-time
recovery or the restore tests off. A member, or an agent with a member's token, can only add to what
is kept.

- **Postgres** takes a logical dump on every scheduled run, and a base backup (the starting point of
  point-in-time recovery) once a day whatever the schedule: point-in-time recovery covers the time
  in between, so an hourly base backup would copy the whole cluster for nothing.
- **Thinning:** with more than one backup a day, all of the last 48 hours are kept, then the newest
  of each day (UTC) until the retention ends. Backups you made yourself and those made before a risk
  are never thinned.

## Copies elsewhere

Settings → Backups (for administrators of the installation) answers four questions, a row each, with
what is wrong first:

| Row | It says |
|---|---|
| **Copies elsewhere** | where they go and when the newest one arrived, or why they do not |
| **Recovery kit** | when it was saved |
| **Databases, volumes and buckets** | how many of what holds data is backed up. It opens the list: what each has and what is missing, and every row leads to its own backups |
| **Servera's own backup** | when projects, settings and variables were backed up last. Every day; the newest 14 good ones are kept. It opens the list and **Back Up Now**, which goes on when you close the page |

**Set Up…** on Copies elsewhere asks for the storage first, then only what it needs:

- **Hetzner Storage Box** (SFTP on port 23; the user is filled in from the box's host name) or
  **Another SFTP Server**. Servera reads the server's host key and shows its fingerprint: compare it
  with the one your provider shows. From then on Servera connects only to that server (the same as
  `ssh`'s first connection), and asks again if it ever shows another key.
- **Backblaze B2**, **Cloudflare R2**, **Amazon S3** and **Wasabi**: the region (or R2's account ID)
  makes the endpoint. **Another S3 Storage** (MinIO, Hetzner Object Storage, Scaleway…) takes the
  endpoint itself; path-style addresses are under **Advanced**. An endpoint that starts with `http://`
  turns on **Plain HTTP** there, for a storage on your own network that has no certificate.

Servera then writes, reads back and deletes a test file. A storage that fails is not saved, and the
dialog says why in words. Open the row later to **Test** it again, to change it or to remove it.

Backups of the last 14 days are copied right away, with the logs that point-in-time recovery needs and
Servera's own newest backup, and everything new as it comes. What fails is tried again every minute, and
is shown in red here and on the database until it has arrived.

**Changing the storage**: the same goes to the new one. What is at the old one stays there, but Servera no
longer counts on it; set the old one up again and its copies are found again. A backup deleted meanwhile,
by you or by **Keep for**, leaves its copy at the old one; it is deleted there once that storage is set up
again.

Everything is **encrypted on the server with [age](https://age-encryption.org) before it leaves**.
The storage only sees ciphertext.

Until there is a storage, [the list of what waits for you](needs.md) says that your backups are only on
your server, and every database's Backups says the same.

### The recovery kit

The key that opens the copies is made by Servera and stored encrypted with `SERVERA_SECRET_KEY`.
Settings → Backups → Recovery kit → **Save…** → **Download** gives one text file with the recovery key,
where `SERVERA_SECRET_KEY` is, where the copies are, and a link to the steps. Keep it somewhere that
does not depend on the server (a password manager), then press **I've Saved It**; the row then says when
(revealing the key, and saying it is saved, are written to the Activity Log). With the key you can open any
copy with the standard `age` tool, even without Servera:

```bash
age -d -i recovery-key.txt -o app.dump 20261207T130842Z-….dump.age
pg_restore -d "$DATABASE_URL" --clean --if-exists app.dump
```

## Point-in-time recovery (Postgres)

Postgres services created by Servera archive their write-ahead log (WAL) continuously: every
completed segment, and at least one per minute. The agent compresses the archive (a segment closed
early by the minute's timeout is mostly empty, and shrinks to a few dozen kilobytes) and, with a
storage elsewhere, copies new segments there every minute. Losing the whole server then loses about
the last minute of writes. Zero loss needs a synchronous standby on a second server
([high availability](high-availability.md)).

The archive is also checked for gaps every minute. When a part of it is missing, here and elsewhere, the
Backups page gives the first moment that can be reached after the gap and says why, and a new base
backup is made if there is none after it yet.

### The recovery window, and turning it off

Point-in-time recovery reaches back **7 days** by default. Backups → **Point-in-time recovery** sets it
to 1, 3, 7, 14 or 30 days; the archive keeps the WAL from the newest base backup taken before the
window began, so every time inside it can be recovered, and the rest is deleted within a few
minutes of a change, here and elsewhere alike.

**Off** stops archiving: the database restarts with its next deploy, its archive is deleted here and
elsewhere (the question before it says how big it is), and only the backups remain. Base backups, which
serve only point-in-time recovery, stop too. Choosing a number of days turns it on again with the next
deploy, and the first base backup is made a minute later. It is on by default, and off by default in
[preview environments](previews.md), whose databases are thrown away with their pull request
([ADR 0047](../adr/0047-wal-archive-size-and-pitr-setting.md)). In a config file it is
`backup.pitr` and `backup.pitrDays`.

### Restoring

When tables disappeared, Servera knows the time by itself: [when tables disappear](lost-tables.md).
Otherwise:

Backups → **Restore…**, choose the moment, **Restore**. Servera:

1. creates a new Postgres service beside the original, named after the moment, with the same
   credentials;
2. extracts the newest base backup taken before that time (from the server, or from its copy elsewhere
   when the server's is gone) and verifies its checksum;
3. copies the WAL from that backup on out of the running database's archive, compressed as it is, and
   reads each file to see that it is whole. Only what is missing or damaged there is fetched from
   elsewhere, so a storage that does not answer stops no restore that can do without it;
4. starts Postgres, which replays the WAL up to the chosen time and then becomes a normal, writable
   database. Nobody can connect before that. Afterwards the copied WAL is deleted.

Replay cannot pass a part of the WAL that is missing in both places. The new database then ends at the
last transaction before the gap, the Backups page says so with its time, and a new base backup is made
at once, from which any second can be reached again.

If the source database is running, Servera first commits a marker transaction and closes the current WAL
segment, so even a time a few seconds ago is reachable. If the chosen time is later than the newest
archived transaction (for example when restoring from the copies after losing the server), the
restore replays all archived WAL and you get the latest state that was saved.

The original database is never modified.

It says *Not available* for a Postgres service that was created before WAL archiving existed, or that
has a start command of its own which does not archive. Create a new Postgres service and import the
data into it (Backups → ⋯ → **Import Data…**) to have it.

## Point-in-time recovery (MySQL and MariaDB)

MySQL and MariaDB databases can be restored to any second since their oldest backup taken with the
binary log on ([ADR 0036](../adr/0036-mysql-point-in-time-recovery.md)):

- **The binary log** records every change. MySQL writes it by default. New MariaDB databases start
  with it on; an older MariaDB has **Turn On** at Backups → Point-in-time recovery, which stages the
  start command (`--log-bin=binlog --server-id=1 --binlog-format=ROW`), applied by the next deploy.
- **Every minute** the log is rotated when it grew, and each closed file is copied to the server's
  backup directory with its checksum and the time of its first and last change, and, encrypted,
  elsewhere when that is set up. Losing the server then loses about the last minute of writes.
- **Each backup records its place in the log** (`--source-data=2` on MySQL, `--master-data=2` on
  MariaDB). The window starts at the oldest such backup, so it reaches as far as backups are kept: a
  database backed up before the log was on can go back to any second from its next backup on
  (**Back Up Now** makes one at once). When a file of the log is missing, it starts at the first backup
  after it.
- **An import starts it anew.** The log does not hold what **Import Data…** brings in, so a new backup
  is made right after it, and any second from then on can be reached. What was there before is in the
  backup made before the import.

Backups → **Restore…**, choose the moment, **Restore**. Servera copies the newest writes out of the
running database first, then:

1. creates a new database beside the original, on the same server, with the same image, settings
   and credentials, and waits until it accepts connections;
2. loads the newest backup taken before that time (verified by its checksum, from the server or its
   copy elsewhere);
3. replays the log from the backup's place up to the start of the first transaction committed after
   the chosen second, found from the log itself, so the new database holds exactly what was committed
   by then. MariaDB replays with `mariadb-binlog`; MySQL, whose image has no `mysqlbinlog`, applies the
   files with its own replication applier, which is reset afterwards.

The original database keeps running and is never changed. A time before the oldest backup, or past
the copied log when the original is not running, is refused with the window that is available.

## The apps that use a restored database

The apps go on using the original. Look at the restored data first: copy the rows you need back, or have
the apps use the new database. Its Overview says who uses the original ("api and worker use postgres"),
with **Use This One**. That changes their variables, and the shared ones, wherever they name the original
(`${{postgres.DATABASE_URL}}`, `postgres.servera.internal`), sealed ones too. As any change of a variable
it waits: each app uses the new database from its next deployment, which the row then says and starts with
**Deploy**, and until then its change can be discarded; a shared variable is changed back by hand. While
the data is still being restored the Overview says that instead, and nothing can be pointed at it. A
restore that a restart of Servera cuts off deletes the database it had begun. The original stays until you delete it. Over the
API it is `POST /services/{serviceID}/use-instead`.

## Test restores

A backup nobody has restored is a hope. Every 7 days (Backups → **Test a restore**: 1, 7 or 30 days, or
never; `backup.drillIntervalDays` in a config file, `-1` for never) Servera takes the newest good
backup and:

1. fetches it, from its **copy elsewhere** when there is one (the way a real disaster takes), otherwise
   from the server's disk, and verifies its SHA-256;
2. starts a throwaway container of the database's own image, with no network and its own volume;
3. restores the backup into it with the same tools as a real restore;
4. reads and counts what came back (tables or collections, and rows or documents; for Redis the RDB file is checked
   with `valkey-check-rdb` and its keys counted);
5. removes the container and its volume.

The databases themselves are never touched. The Backups page says when the last one passed; **Test
Restores…** behind ⋯ lists what each found and runs one now, as do `servera backup drill` and
`servera backup drills`, and the MCP tools `run-restore-drill` and `list-restore-drills`. One that fails
leads the page in red and is sent to the project's webhooks as `backup.drill_failed`
([alerts](alerts.md)). One that was broken off, because a server went away or Servera restarted, tested
nothing: it is not listed, and a scheduled one is tried again within the hour.

A test needs disk space for one restored copy while it runs, and fails when there is too little. It is
limited to 2 GB of memory, and two run at a time per installation. Base backups (for point-in-time
recovery) are tried by `scripts/durability-test.sh`, not by these tests.

## How long they are kept

Scheduled backups older than **Keep for** (default 14 days) are deleted here and elsewhere. Backups you
made yourself, and those made before a restore, an import, an upgrade, a move or a deletion, are kept
until you delete them. One that [previews start from](previews.md#starting-databases-from-a-backup) is
kept while it is chosen. Archived WAL is kept for the
[recovery window](#the-recovery-window-and-turning-it-off), whatever **Keep for** says. After a
[rebuild](databases.md#rebuilds-another-image-major-or-sorting), the old cluster's WAL elsewhere goes
once no time in the window was spent on it.

## Tests

`scripts/durability-test.sh` proves the whole chain against the local stack: storage elsewhere, base
backup, WAL shipping, point-in-time restore, restore from elsewhere after deleting the local files, a
test restore from the copy, a full disaster recovery from the copies only, and that WAL outside the
recovery window, or of a database whose point-in-time recovery is off, is deleted elsewhere too.
