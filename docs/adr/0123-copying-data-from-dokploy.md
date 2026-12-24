# 0123. Copying the data from Dokploy: one command that sends it here

- **Status:** Accepted
- **Date:** 2026-12-24

## Context

A move from Dokploy brings the services, and their databases and volumes start empty
([ADR 0121](0121-moving-from-dokploy.md)). Railway's databases are read from here, through a proxy that
Railway opens for the copy ([ADR 0025](0025-moving-from-railway.md)). Dokploy's API opens a port only
by redeploying the database with that port on every interface of its server, and it gives out no files at all.

## Decision

1. **A person runs one command on Dokploy's server.** The move's panel makes it. It fetches a script from
   Servera and runs it as root, which reads each database and each volume of the environment and sends it
   here over HTTPS. No port is opened, and nothing there is stopped, paused or changed.
2. **What a token can do.** The command's fetches the script, within the hour and until something has
   arrived, so a missing `sudo` or a mistyped password does not use it up. The script holds a token for each
   database and each volume, which takes in that one, once, for a day; those of a script fetched before stop
   working. None of them reads anything. They are kept as hashes, in memory: a restart of Servera
   ends a copy and removes what had arrived, and the person makes a new command. A newer command ends the one
   before and what it is still sending, but not data that is being put in place: that has to end first. A move
   is not finished while something comes in, and takes nothing in afterwards. The command leads to the
   installation's own address, not to the one the dashboard was opened at.
3. **Dumps are made in the database's own container**, with the credentials of its environment and its own
   version's tools: all of a PostgreSQL database with its roles, all databases of MySQL and MariaDB, all of
   MongoDB, an RDB file of Redis. A volume is a tar of the folder that the app has at that path.
4. **In pieces of 48 MB**, one after the other. Cloudflare lets 100 MB through, and a piece that broke off
   is sent again, eight times in all over two minutes. A piece is taken only as the next one, and what
   arrived is used only once the script has said how many there are: half a dump is never loaded. A script
   that is stopped says so; from one that is gone without a word, Servera waits an hour for more.
5. **The control plane keeps it on disk until it is loaded**, and refuses more below 2 GB free. The agent of
   the server it goes to downloads it with the node's token, for as long as it is told to load it, and
   checks its SHA-256. It downloads nothing that its disk has no room for.
6. **It replaces what is here**, after the same safety backup as a copy from Railway. A volume that has been
   on a server is backed up too, whether its app runs or not, and without that backup it stays as it is.
   PostgreSQL is loaded in one transaction. Redis has no way to load a file while it runs, so a second
   server in its container reads the file and the database copies from that. A volume goes through a
   volume's restore: unpacked beside what is there, and exchanged when it is whole.
7. **Both sides are counted**, and the panel tells of a difference. Accounts come along with
   their passwords and rights, but the service's own keeps the password it has here. MySQL's and MariaDB's are
   loaded after the data, each on its own, so that one this version does not know costs neither the data
   nor the others: it is named. MongoDB's come as in a copy from Railway; an image before 5.0 has no
   `mongosh` to take them over with, so there they are named too.
8. **Databases that were only made are started** for it. Apps are not: their volumes are filled on the
   server they will run on, so an app finds its files the first time it starts.

## Alternatives considered

- **Opening the databases to the internet**, as for Railway: a redeploy of each production database there, a
  password on an open port, and still no volumes.
- **SSH from here to Dokploy's server:** a root key of another server in Servera, for one copy.
- **Dokploy's backups to an S3 bucket:** needs a bucket, a schedule and its credentials, and restores
  differ by engine.
- **`split --filter` for the pieces:** the one of Ubuntu 26.04 starts the next piece before the last has
  been sent.
- **Streaming into the database without a file here:** no way to send a piece again, and a connection that
  breaks leaves half a database.

## Consequences

- The control plane's server needs room for the largest databases and volumes, compressed. The server they go
  to needs that too, next to the backup and the data itself: an installation on one server holds the compressed
  file twice for a while.
- The copy is of a moment. What is written on Dokploy afterwards stays there, so the last copy is made with the
  apps stopped.
- An app that writes while its volume is read may leave a file half written; the copy says how many
  files changed. A database that lives in an app's volume is copied well only while it is stopped.
- An app on another server of a Dokploy cluster is not found: the command says so.
- `internal/server/movedata_docker_test.go` runs the real command against each engine where
  `SERVERA_TEST_MOVE_DOCKER` names an agent image.
