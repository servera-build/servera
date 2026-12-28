# Several servers

Start with one server; add more whenever you need capacity or want to separate workloads. Design
details: [ADR 0011](../adr/0011-multi-node.md).

## Adding a server

1. Prepare a fresh Ubuntu 24.04/26.04 server. It needs:
   - UDP **51820** reachable from your other Servera servers (the encrypted mesh),
   - TCP 80/443 if you want it to serve traffic directly, or [Servera to move
     there](#moving-servera-to-another-server).
2. **Servers → Add Server** (with one server: in its menu, or the **+** of the bar), choose **Server**
   and press **Add**. Copy the command: it is shown only once.
3. Run it on the new server:
   ```bash
   curl -fsSL https://servera.example.com/install.sh -o install.sh && \
     sudo bash install.sh --join https://servera.example.com --node-token srvnode_...
   ```
4. Within a minute the dialog says that it has joined. All servers connect to each other over
   WireGuard automatically.

If you reinstall the server, or did not keep its command, use **New Join Command…** in its menu and
run that one.

An installation without an address of its own, on your computer or behind a Cloudflare Tunnel, asks
for the new server's public address and connects to it from inside ([From your computer to a
server](your-own-computer.md#from-your-computer-to-a-server)).

## A machine behind a router

A computer at home or in an office (a mini PC, a Raspberry Pi, a box with a GPU or a large disk, an
Ubuntu VM on a Mac) can join too, with nothing opened on its router. Design:
[ADR 0085](../adr/0085-servers-without-a-public-address.md).

1. **Servers → Add Server**, choose **Computer** and press **Add**. The command ends with
   `--no-public-address`.
2. Run it on the machine (Ubuntu 24.04/26.04, amd64 or arm64). It only needs to reach the internet:
   it connects out to your public servers, and they answer over the same connection.
3. Move services to it from their **Settings → Scale → Server**. Domains keep pointing at your
   public servers, whose edges forward the traffic over the encrypted network.

What is different about it:

- **It runs only what you move to it.** New services, replicas, standbys and the services of a lost
  server never land there on their own.
- **Nothing moves off it.** While it is off, its services are down and a notification says so; they
  run again when it is back. A service with replicas on public servers keeps serving from those.
- **It does not vote** on automatic takeover and holds no standby.
- **No TCP proxy** for a service on it: a TCP proxy is published on the service's own server.
- **Two such machines** reach each other through one of your public servers.

If a server says **Cannot reach** and the name of another, the encrypted network has not connected the
two for five minutes: UDP may be blocked where the machine is, or a machine behind a router joined
without `--no-public-address` (join it again with the flag).

## How work is placed

- New services go to the online server with the most free memory.
- A service stays on its server across deployments.
- A service with a volume (databases) always runs on the server that holds the volume, and so do all
  services that [share](volumes.md#sharing-a-volume) one.
- A server that **takes no new services** keeps the ones it has (**Stop Taking New Services** in its
  menu).
- A **build server** builds for the others and takes no new services
  ([Builds](builds.md#on-a-build-server)).
- The **replicas** of a service without a volume go to different servers: the second replica to the
  least loaded server that runs none yet, and so on; they share a server only when there are more
  replicas than servers. **Server**, under the service's Settings → Scale, names the ones they run on. A
  service with a volume runs one replica.

## Services on different servers

Services of an environment keep finding each other by their private names
(`postgres`, `postgres.servera.internal`, and `postgres.railway.internal` in a project imported
from Railway) wherever they run. Between
servers, traffic goes through the WireGuard mesh. On every server, each service's address holder owns
its names and forwards to its replicas wherever they run
([ADR 0028](../adr/0028-stable-service-addresses.md)), so moving a service to another server changes
nothing for its clients: same name, same address. TCP and UDP both work between servers. A new
service's name resolves on every server of its environment as soon as the service is created, before
its first container starts, wherever that container runs.

Projects stay isolated between servers too: a server accepts mesh traffic into an environment's
network only from the same environment on the others.

The servers themselves are kept apart as well. Over the mesh one reaches on another only what Servera uses
between them, such as copying a volume, and nothing else that runs there. SSH and tools of your own are reached
at a server's public or local address, not at its mesh address (`10.127.0.N`).

## Domains

When the dashboard moves to another name, the other servers check it and reconnect there on their own
([Move to another domain](moving-domains.md)).

Every server's edge proxy serves every domain and forwards to the servers that run the service's
replicas. Point DNS at any server, or at several for redundancy: a domain whose records all point at
one server is down while that server is, wherever its service runs.

Each server gets a certificate of its own for a domain that leads to several. Let's Encrypt may look at any of them to
check an order, and the one it finds asks the others for the answer over their private network. Let's Encrypt gives
the same name five certificates a week: point a domain at no more than five servers.

## Outbound address

Apps reach the internet from the public address of the server they run on: it stands beside the
server's name under **Servers**, and pressing it copies it. An API that accepts only known addresses
needs that address:

- A service stays on its server across deployments, so its outbound address stays too.
- A service with a volume never moves on its own. One without can move when its server is lost, and
  its replicas spread across servers: give the API every server's address, or keep that service to
  one replica.
- Settings → Scale → **Server** puts a service on the server whose address you gave. From a terminal:
  `servera service move --server <name>`; agents use the MCP tool `move-service`.

A shared outbound address for services on several servers (a NAT gateway or floating IP your
provider offers) is set up at the provider, outside Servera.

## Images on several servers

A service built on one server has its image copied to a second one over the mesh, so the image
survives the loss of the server that built it and a move does not need to build again. The receiver
loads a copy only after its SHA-256 matches the sender's. The deploy log says where the copy went;
a copy that fails is a warning and does not affect the deployment. Images from registries are not
copied: each server pulls them by digest. Design: [ADR 0031](../adr/0031-surviving-a-node-loss.md).

Servers of different processors can share an installation (a Mac, which is `arm64`, beside an
`amd64` VPS). A built image is copied only to servers of the processor it was built for; elsewhere
the same commit or upload is built again. An image from a registry runs where it has a build for
the server's processor: Servera's own images (Postgres, the edge, the agent) have `amd64` and
`arm64` builds, and an image with only one says so before anything starts
([ADR 0089](../adr/0089-moves-that-cannot-fail-halfway.md)).

## What uses a server

A server's page lists **What uses it**, the largest first. Choose **CPU**, **Memory** or **Disk** above the
list; each row says how much it takes and how much of the whole server that is.

- **CPU and memory**: each service, with its replicas there together, and every other container that runs:
  Servera's own (`servera-edge`, `servera-db`), its jobs, and what you started yourself. **Outside
  containers** is the rest: the system and its programs.
- **Disk**: each volume, what containers wrote **outside volumes** (it is gone with the next deploy; listed
  from 1 MB), **Images**, **Build cache**, **Servera's own data** and **Volumes of other software**.
  **Everything else** is logs, backups and the system.

The disk is measured every five minutes and after **Free Up Space**, the rest every few seconds. A
container that does not answer keeps the figures it had. A server whose agent is older than the
dashboard lists its services and volumes only, until it is updated.

## A memory limit for Servera

On a machine that also does other work, you can limit the memory of all containers together: with `MemoryMax=`
on the systemd slice they run in, or on one of your own that Docker's
[`cgroup-parent`](https://docs.docker.com/reference/cli/dockerd/) names. That limit then counts as the
server's memory, and what the containers use under it as what is in use. The dashboard shows both, the
[warning](alerts.md#platform-alerts) at 95% goes by them, and so does the choice of a server for a new service.

The lowest limit counts, and only if it is lower than what the machine has. The file cache is not counted as
used, as without a limit. This needs cgroup v2, which current Linux systems have.

## Disk: old images

Every deploy of a service Servera builds leaves an image, and with several servers a copy on a
second one. Every 6 hours each server removes the built images no longer needed: it keeps those of
deployments that run or are on their way, anything younger than 24 hours
(`SERVERA_IMAGE_GC_MIN_AGE`), and the last three deployments of each service that went live. An
image a container uses, even a stopped one, is never removed; images pulled from registries and
Servera's own images are not touched. **Free Up Space**, in a server's menu and beside its images, does it now, together with
the [volumes nobody can put back](volumes.md#deleting-a-volume), and says how much came free
(`POST /api/v1/system/image-gc` does it on every server; installation owner).

## Moving a service

Service → Settings → Scale → **Server**: choose another one. It says there what the move does, and
why a server cannot be chosen.

- **Without a volume:** the live deployment runs again on the target server, unchanged: its image is
  copied there over the mesh (nothing is rebuilt) and settings you have not deployed yet stay
  pending. Traffic switches without downtime. If no online server holds the image, the same
  commit or upload is built again on the target.
- **With a volume:** the move runs in the background, on a deployment of its own whose status is
  **Moving** and whose detail says each step, with the copy's progress as a bar in the dashboard and
  the apps ([ADR 0090](../adr/0090-a-move-shows-its-steps.md)). A backup is taken (databases), the
  image is copied ahead, the service stops, the volume is streamed directly to
  the target over the mesh, checked with SHA-256, and the service starts there. If anything fails,
  the service restarts on its old server with its untouched volume, also when it fails to start on the
  target after the copy. Until the move is done, the service cannot be deployed or put back to an
  earlier deployment (a push is deployed after it), and a move does not begin while a deployment is
  under way. The old copy stays on the previous server for a day, so moving back within it
  overwrites that copy, and is then removed
  ([ADR 0039](../adr/0039-removing-deleted-volumes.md)). Moving back to it a service that has not
  run since it moved takes no backup and no copy: that copy is current.

Before anything stops, the target is asked for the service's image and must be able to run it, and
must have room for the data; otherwise the move is refused with the reason, and nothing changes. An
app starts there with what it ran; settings you have not deployed yet stay pending. A database on an older image
of Servera's own (one built on a server of an installation once built from source, which only that
server has) moves onto this release's build of the same PostgreSQL major, as **Update** in Settings →
Database would, when the target can run that
([ADR 0089](../adr/0089-moves-that-cannot-fail-halfway.md)).

A server at home may lose its connection during the copy: the copy goes on between the servers, and
the move with it once the server is back. A move that failed halfway can be tried again.

Downtime is the time to copy the volume. Between servers with different processors (an Apple
computer and an x86 server) an app's image is built again on the target, and that time adds to it.
A bucket's files stay on the server that runs Servera, and go along when
[Servera itself moves](#moving-servera-to-another-server).

## Moving Servera to another server

Servera runs on one of your servers: the dashboard, its database and the buckets are there. It can
move to any other server that has joined and has a public address, and back again. Design: [ADR
0115](../adr/0115-moving-the-home.md).

On the page of the server it should go to: **⋯ → Move Servera Here…**. It asks for your password
or a passkey, and says first what is in the way, if anything is: an update that is running, a server that is
offline, on another version or in need of an update, or less than 1 GB of memory. Too little room on
the disk ends the move before anything has changed. If the provider of the new server has a firewall,
let in TCP 80 and 443 there before you point names at it; only an installation that had no address
of its own checks that for you.

- **What goes over:** projects, accounts, variables, settings and secrets, uploads, and the buckets
  with their files and keys. Your services stay on the servers they run on.
- **What is away, and for how long:** the dashboard, the API, buckets, addresses that only members
  may open, and functions for a moment. In our tests that was some 15 seconds, plus the time the
  last copy of Servera's own data takes. Everything is copied ahead while Servera runs, and the page
  then tells how long it will be. Whoever opens the dashboard meanwhile sees that it is moving.
- **What stays up:** your apps and databases, on every server, at the addresses they have.

The pages of both servers show each step. A deployment or backup that is running may finish first,
for up to two hours; new ones wait or are refused until the move is over.

- **Cancel** is there until Servera steps aside for the last copy.
- **If it fails**, or a server loses power or its connection, before the new one takes over, Servera
  goes on where it was, by itself and with everything it had. The new server's page says why, with
  **Try Again**. From the moment the new server takes over the move is carried to its end, also when
  the old one is gone. For the one case that needs you, see [disaster
  recovery](disaster-recovery.md#when-the-old-server-is-lost-during-a-move).

### After the move

The old server is a server like the others now, and passes on whatever still arrives there for the
dashboard and the buckets. So no DNS record has to change in a hurry.

- **Names That Lead Here**, on the old server's page, lists the names that still lead to it, each
  with the record to change. A free `servera.run` name follows by itself and is not among them. With
  a [Cloudflare token](domains.md#setting-up-with-cloudflare), **Point to …** changes the records at
  Cloudflare. It first looks whether the new server answers for the dashboard's address with a valid
  certificate. If it says that there is none yet, try again in a few minutes: the old server passes
  the check for it on. If it stays so, change the dashboard's own record by hand: the certificate
  comes once the name leads there.
- **A database reached from outside** at `tcp.<your apps domain>` keeps that name on the old server
  while the name leads there. Move the database before you change the record. A free `servera.run`
  name waits for it by itself, and the page of the server Servera runs on says so.
- **Backups:** Servera backs itself up on the new server a few minutes after it starts there. Its
  earlier backups stay on the old server, unless you have [copies
  elsewhere](backups.md#copies-elsewhere).
- **`/opt/servera/.env`:** keep a copy of the new server's file outside it, in place of the old one.
- **Servera's copy from before the move** stays on the old server, secrets included, until you press
  **Delete…** beside it. It stands still at the moment of the move, so it is no backup. A server that
  still has such a copy cannot take Servera back until it is deleted.

An update and a move never run at the same time.

## When a server is lost

Design: [ADR 0031](../adr/0031-surviving-a-node-loss.md).

1. **After about 45 seconds** of silence (a server that lost power never closes its connection),
   the control plane treats the server as disconnected. From **15 seconds** of silence its replicas
   already receive no traffic where the service has replicas on other servers; requests sent to them
   in those first seconds can fail.
2. **After 3 minutes** disconnected (`SERVERA_NODE_LOST_AFTER` in `/opt/servera/.env`, at least
   `30s`; `off` turns this off), the server is **lost**. Every service without a volume that ran on it
   runs again on the servers that are left: the same image (from the copy another one keeps) and the
   same settings, nothing rebuilt. A notification lists what moved where.
3. **Services with a volume stay**: their data is on that server. The notification names them; bring
   the server back, or restore their latest backup into the service on another one.
4. **When the server comes back**, it removes its old copies of the services that moved. Nothing moves
   back on its own: move services back when you want them there.

Nothing is moved while a server is being upgraded from Settings → Updates, or in the first minutes
after the control plane starts. If the server that runs the control plane is lost, nothing can be
decided: the others keep running their services until it is back. If it is gone for good, bring Servera
back on a new one ([disaster recovery](disaster-recovery.md)).

## Emptying a server

**⋯ → Move Services…** moves everything on a server to another one, the data included. With several
servers to choose from it asks where to. Nothing new starts on the server from then on.

- Services without data move at once, without downtime.
- Services with data go one after the other, the smallest first. Each is moved as in [Moving a
  service](#moving-a-service): backed up if it is a database, stopped, copied, checked and started.
  It is away while its data is copied. One that is being deployed, or waits for its checks, moves once
  that is over.
- The server's page shows which one is moving, and how many there are. **Stop** ends it after that
  one.
- What could not move keeps running where it was. The page names it with the reason, and leads to
  where you move it yourself.

It goes on after a restart of Servera, and waits while one of the two servers is offline. From a
server that is offline only services without data can be moved.

**After maintenance**, press **Take New Services** when the server is back. Nothing moves back on
its own.

**To give a server up**, press **Remove…** in its menu, once it runs no services, holds no volumes
and is not the one Servera runs on. The question names what goes with it: the backups that are
nowhere else, what can then no longer be put back, and the names that still lead there.

## From a small server to a larger one

You started on a small server, rented a larger one, and want to switch the small one off:

1. **Add the large server** ([Adding a server](#adding-a-server)). Its provider's firewall has to
   let in TCP 80 and 443 and UDP 51820.
2. **Move Servera:** on the large server's page, **⋯ → Move Servera Here…**
   ([what happens](#moving-servera-to-another-server)).
3. **Move everything else:** on the small server's page, **⋯ → Move Services…**
   ([Emptying a server](#emptying-a-server)).
4. **Point your domains at the large server.** The small server's page lists them under **Names That
   Lead Here**, with the address each one needs. A free `servera.run` name follows by itself.
   Everything keeps answering in the meantime, because the small server passes it on.
5. **Tell whoever knows the old address.** Apps now reach the internet from the large server's
   address: an API that accepts only known ones needs it ([Outbound address](#outbound-address)).
6. **Check the backups:** Settings → Backups shows one of Servera itself from after the move. Save
   the large server's `/opt/servera/.env` somewhere else.
7. **Wait a day** if you changed DNS records. Some visitors' networks remember the old ones for a
   while, and until then they still arrive at the small server, which passes them on.
8. **Remove the small server.** Press **Delete…** beside Servera's copy from before the move: it
   holds your secrets. The page offers to remove the server once everything has moved and no name
   leads there. After that, switch it off.

## Testing locally

```bash
scripts/dev-node.sh up        # adds a simulated second server (Docker-in-Docker) to the dev stack
NODE_NAME=home1 BEHIND_ROUTER=1 scripts/dev-node.sh up  # a server behind a router of its own (NAT)
scripts/multinode-test.sh     # routing between servers, private names, isolation, volume move, drain
scripts/image-copy-test.sh    # image copies, moves and drains without rebuilding
scripts/build-server-test.sh  # built on one server, running on another; waiting, and a build server that is off
scripts/replica-spread-test.sh  # replicas on both servers, by domain and private name, restart, drain
scripts/node-loss-test.sh     # the second server loses power under load; what keeps answering, what moves
scripts/image-gc-test.sh      # old built images removed on both servers; what must stay, stays
scripts/volume-gc-test.sh     # deleted volumes and moved copies removed a day later; live ones stay
scripts/dev-node.sh down      # removes it
NODE_NAME=node3 scripts/dev-node.sh up   # a third server, for automatic takeover (ADR 0033)
scripts/takeover-test.sh      # automatic takeover on three servers
```

The servers reach each other on their mesh addresses only at the ports Servera uses: 7600 (the voters of
automatic takeover), 51880 and 51881 (the home), 51900–52155 (volumes), 52000–52255 (images) and 80 (the edge,
for certificate checks, [ADR 0137](../adr/0137-certificates-for-names-of-several-servers.md)). The mesh
firewall opens these also through a host firewall such as the installer's ufw, and closes all others.

After rebuilding `servera-server` locally, run `scripts/dev-node.sh up` again: the simulated server
connects to the control plane's container by its address, which changes when the container is recreated.
