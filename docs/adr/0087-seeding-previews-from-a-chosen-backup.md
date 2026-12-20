# 0087. Starting previews' databases from a chosen backup

- **Status:** Accepted
- **Date:** 2026-12-20

## Context

A pull request preview's databases start empty, with new passwords ([ADR 0041](0041-pull-request-previews.md)):
no production data reaches code that has not been reviewed. That is the right default, but an
empty database says little about many changes: a report, a search, a slow query or a data
migration shows its effect only on realistic data, and seed scripts rarely come close to it.
Restoring by hand into each preview is late, since the app has already run its migrations on the
empty database by then.

ADR 0041 left room for this, "as an explicit opt-in per project, with a seed backup the owner
chooses". This records how ([issue #171](https://github.com/servera-build/servera/issues/171)).

## Decision

1. **Per database, off by default.** The project's preview settings take, for each database of
   the base environment, one backup to start previews from (`seeds`). A database without one
   starts empty, as before. Only project admins change the settings. Databases whose backups
   Servera cannot restore yet (Redis and Valkey) are not offered.
2. **A backup the admin picks.** It must be a successful logical backup of that database in the
   base environment; changing the base environment means choosing the seeds again. While it is
   chosen, the pruner keeps it. The settings show its date, and a backup that no longer exists is
   shown as such (previews then start that database empty). A backup of an anonymized environment
   is the expected use, and the guide says so.
3. **Only when a preview is created.** Its databases and buckets deploy first, with their new
   passwords. A seeded database is placed on the server that holds its backup's file, when that
   server is online and takes work, the way a volume keeps its service on one server. Each seed is
   restored into its database through the existing restore (the local file, else the verified
   off-site copy), with a time limit: ten minutes for the database to run,
   an hour for the restore. Then the apps are queued, **whether the seeds succeeded or not**: a
   failed or slow seed never leaves a preview without its apps. New pushes do not seed again.
4. **Off the request.** Creating the preview only records the work; a runner does it, so the
   pull request's preview appears at once. The state is kept in `preview_seeds`, and the previews'
   reconciler picks up every minute a run no runner is working on (after a restart of Servera, or
   a database error that stopped one): a restore cut short is reported failed (the database may
   hold part of the backup), the others still run, and the apps are queued once.
5. **Forks never.** A preview of a pull request from a fork ([ADR 0059](0059-approving-pull-requests-from-forks.md))
   starts empty, approved or not: its code is the least reviewed.
6. **On record.** Choosing, changing or removing a seed is in the audit log (`previews.seed`), as
   is each seed's result in a preview (`preview.seed`). The preview list and the pull request's
   comment say which databases started from a backup, of which environment and when it was
   taken, and why one started empty.
7. **Not yet:** volumes and buckets. Volume backups could follow the same shape.

## Alternatives considered

- **One switch for the whole project:** simpler, but a project often wants its Postgres seeded and
  its Redis or queue empty, and one switch would push people to seed what they did not mean to.
- **The latest backup instead of a chosen one:** always fresh, but the data reaching unreviewed
  code would change without anyone choosing it, and a scheduled backup would be the production
  data itself. A chosen backup is a decision someone made and can see.
- **A dependency mechanism between services** (apps wait for their databases): Servera has none,
  and previews need only this one order; it stays in the preview's creation.
- **Seeding again on every push:** it would throw away what the preview's own migrations and
  testers wrote. Deleting the preview and letting it be made again starts it over.

## Consequences

- A project that turns this on sends the chosen data to every same-repository pull request's
  code, including the variables it reads. The settings and the guide say so; the audit log shows
  who chose what.
- Seeded databases gather on the servers that hold their backups, usually the base environment's,
  rather than on the least loaded one.
- When the backup's server is offline or takes no new services ([ADR 0085](0085-servers-without-a-public-address.md)),
  the database starts elsewhere and the restore needs the off-site copy; without one, that seed
  fails and the pull request's comment says why, in words.
- A large backup delays the preview's apps by as long as its restore takes, up to the hour.
