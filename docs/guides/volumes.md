# Volumes

A volume is storage that survives deploys and restarts: a database's data, or what an app writes to
a directory such as `/data`. A database gets one when it is created; an app gets one from Settings →
Scale → **Volume**, with the path to mount it at.

An app added from an image that declares where it keeps its data (`VOLUME /app/data` in its Dockerfile)
gets the volume by itself: with its next deployment, when it runs one replica and never had a volume.
The deployment's log says so. Delete the volume if the app needs none; it is not made again. An image that
declares several folders brings one for each, and [each is backed up](#backups).

## The volume's page

The strip under a service's card on the map, and the row in its Settings → Scale, open the volume's
page:

- **Usage**: how much it holds, and how that grew over the last hour, 6 hours, day or week. Below, the
  disk it stands on: this volume, everything else on it, and what is free.
- **Backups** (an app's volume): when it was backed up last, its backups, **Restore…**, and how it is
  backed up (below). A database's volume is backed up as the database, in the database's own Backups.
- **Settings** (an app's volume): where it is mounted and in which service, the
  server that keeps it with **Move…** to another one, and **Delete Volume…**. A database moves with its
  volume, from its own Settings.

## Backups

An app's volume (uploads, an n8n or Gitea data directory, a SQLite file) is backed up as a compressed
copy of its files ([ADR 0035](../adr/0035-volume-backups.md)), stored like a database's backups: on
the server that keeps the volume, checked with a SHA-256, and, with a storage set up under Settings →
Backups, encrypted and [copied elsewhere](backups.md#copies-elsewhere).

- **On by default for new volumes**: every day, kept 7 days. A volume that is not backed up says so and
  offers **Back Up Every Day**.
- **Back up** (every day, every 6 hours, every hour, a cron expression of your own, never) and **Keep
  for** (3 to 90 days) apply at once, no deploy needed. More than one a day are thinned after two days
  to one a day.
- **Back Up Now**, behind ⋯, takes one at any time, scheduled or not.
- **While copying**:
  - *api keeps running*, by the service's name (default): no interruption. A file written during the
    copy may be copied half-written; the backup then names the files that changed ("1 file changed while copied:
    app.db").
  - *Pause api*: its containers are frozen while the files are copied, so every file is as it was
    at one moment. Requests wait meanwhile. Choose it for SQLite and other single-file databases.
- **Restore…** replaces the volume's contents with a backup. What the volume holds now is backed up
  first (*Before a restore*), the app stops while the files are put back and starts again after, on
  the same deployment. Owners, modes and times are kept, also the volume's own folder's; the archive's checksum is verified first,
  from the server's copy or the one elsewhere. The backup is unpacked beside the files, which stay
  until all of it is there: a restore that is cut off changes nothing. The disk needs room for both
  meanwhile, and a restore that would not fit is refused before the app stops.
- **Download** and **Delete…**, behind ⋯ on a backup, give its `.tar.gz` and remove it.

**An app with several volumes** has each backed up and restored on its own, on one schedule. **Back Up
Now** takes the volume it is pressed on.

Each backup is a full copy: a volume of 20 GB kept 7 days takes about 7 times its compressed size on
the server, and as much elsewhere. Volume backups need an agent of the same release: a server with an
older one says so (Settings → Updates).

## Sharing a volume

Two services can use one volume, such as a `web` that takes uploads and a `worker` that reads them
([ADR 0138](../adr/0138-shared-volumes.md)). In the second service: Settings → Scale → **Volume**, choose
the volume of the first one and the path to mount it at. The paths may differ. It is there from the next
deployment on.

- **The volume stays the first service's.** Its backups, **Restore…** and **Delete Volume…** are there, and
  a restore stops every service that uses it meanwhile. With *Pause*, a backup pauses them all.
- **Apps share, databases do not.** Neither do buckets, functions and cron jobs.
- **All of them run on the server that holds the volume,** one replica each.
- **Taking it away** from a service that only uses it deletes nothing: stop the service, wait until it has
  stopped, and **Remove** it in its Settings. As long as another service uses the volume, neither the volume
  nor the service it belongs to can be deleted.
- **It cannot move to another server yet.** Remove it from the other services, move the one it belongs to, and
  add it to them again.

Both write in the same folder at the same time, so the apps have to be made for that. Uploads are fine. A SQLite
file works, as both are on one server; other single-file databases may not.

A new app is better off with a [bucket](buckets.md): it is reached from every server and by any number of replicas.

A Compose file whose services share a named volume brings it along ([Compose files](compose.md)).

## Size

A volume has no size of its own to set: it is a directory on its server's disk and grows into that
disk's free space. Servera warns when a server's disk runs low (`node.disk_low`, see
[alerts](alerts.md#notification-channels-and-platform-alerts)), whatever fills it. To give a volume
more room, free space on that server or move the service to a server with more (below).

## Servers

A volume stays on the server it was created on. With more than one server, moving its service
(Settings → Scale → Server) copies the volume to the new server over the encrypted mesh, checked
before the service starts there ([Several servers](servers.md)). A service with more than one volume, or
with a [shared one](#sharing-a-volume), stays where it is. Before the first deploy there is nothing to copy, and the server is only chosen.

## Permission denied after a move

An app that does not run as root makes files in its volume only while the volume's own folder is its user's.
Up to rc.53 a move to another server, and a backup restored into a volume that nothing had used yet, left
that folder to root: the app still changed its files, but could make no new one (`Permission denied`,
`EACCES`). Moves, backups and restores keep the folder's owner since. A volume that was moved before, and a
backup made before, do not get it by themselves, and neither a restart nor a deploy changes it. On the server that
has the service now, with the container's name from `docker ps` and the path the volume is mounted at:

```sh
docker exec -u 0 CONTAINER chown "$(docker exec CONTAINER id -u)" /data
```

It works while the app runs, and once is enough. An image without a shell or `chown` takes it from another, with the
number of its user (`USER` in its Dockerfile):

```sh
docker run --rm --volumes-from CONTAINER alpine chown 1000 /data
```

## Deleting a volume

An app's volume can be deleted from its Settings once the app is stopped, and the next deploy starts
without it. One that no deploy has mounted yet can go at any time. A database needs its volume; it
goes when the database is deleted, and the database's backups stay where they are. Deleting a
service, an environment or a project deletes its volumes. A volume that another service
[uses too](#sharing-a-volume) is not deleted, and neither is the service it belongs to: remove it from the
other one first.

A deleted volume keeps its data for a week and [can be put back](deleted.md). After that the data is
removed and the space comes back.

What Servera makes and throws away itself (a preview's volumes, the copy a move leaves on the old
server) is kept for a day, `SERVERA_VOLUME_GC_GRACE` on the control plane
([ADR 0039](../adr/0039-removing-deleted-volumes.md)). The collection runs every hour; **Free Up
Space** in a server's menu runs it now, together with the one of
[old images](servers.md#disk-old-images) (`POST /api/v1/system/volume-gc` on every server;
installation owner).
A volume a container still uses is never removed.
