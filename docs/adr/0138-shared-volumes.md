# 0138. A volume that several services share

- **Status:** Proposed
- **Date:** 2026-12-27
- **Related:** [0035 Backups of app volumes](0035-volume-backups.md), [0038 Compose import](0038-docker-compose-import.md),
  [0017 Object storage](0017-object-storage.md), [0100 Put back](0100-deleted-things-can-be-put-back.md)

## Context

A volume belongs to one service. Many apps are two: one takes uploads, a worker beside it reads them, from one folder. In a
Compose file that is one named volume under two services. Servera gave the second service an empty volume of its own, and the
app came up with a worker that finds no files. A bucket solves it for apps that can use S3. Many cannot, or not without
changing their code.

The agent never minded. It mounts by the volume's name, and a backup or a restore already pauses or stops every container
that runs on the volume. The rule "one service" is the control plane's.

## Decision

1. **A volume keeps one owner.** `volumes.service_id` stays what it is. `volume_mounts` holds the services that use the volume
   beside it, each with a path of its own.
2. **What happens to the volume is decided at its owner:** backups, their schedule and retention, restoring, deleting. There
   is one list of backups and one schedule for one folder.
3. **Only apps share.** Never a database: two of them on one data directory destroy it. Neither buckets, functions,
   extensions nor cron jobs. A cron job's container is not paused for a backup and not stopped for a restore, so it could
   write into a half restored folder.
4. **A shared volume is mounted by the next deployment,** like any other change, and only on the server that holds it.
   All services of a volume run there. The first deployment claims the server for all of a service's volumes at once, so two
   services that start together do not end up on two servers with a folder each.
5. **Nobody loses the folder under a running service.** A volume cannot be deleted while others use it, and neither can its
   owner. Taking it away from one of the others deletes nothing.
6. **It does not move yet.** Moving a service stops it, copies its volume and starts it on the other server. With two services
   both have to stop first and both have to follow, also when the move fails halfway and goes back. Until that is built and
   tested, Servera refuses to move a service with a shared volume and says how to do it by hand.
7. **A Compose file's shared volume becomes one,** where the services may share it. Otherwise the note stays.

## Alternatives considered

- **Buckets only.** They work across servers and replicas and stay the better choice for a new app; the guides say so. They
  do not help an app that only knows a folder.
- **Several services per volume without an owner.** Backups, schedules, retention and undo would each need an answer to
  "whose?". The owner is that answer, and nothing changes for a volume that is not shared.
- **Handing the volume to another service when its owner is deleted.** Kinder at first sight, but the backups, which belong
  to the owner, would have to move too, and putting the owner back would have to undo it. Refusing is one sentence.
- **Mounting over the network** (NFS), so that services on different servers share one: slower, with locking that many apps
  do not expect, and one more thing that can fail for every one of them.

## Consequences

- A service that uses a shared volume runs one replica and stops for a moment at each deployment, as with a volume of its own.
- Two programs now write in one folder. Servera cannot tell whether they are made for it. A SQLite file shared by two
  services is safe only because both are on one server; the guide warns about it.
- An older Servera does not know the table. After going back to it, the services beside the owner start without the folder.
- Project templates and `servera.ts` do not describe sharing yet, and say so.
