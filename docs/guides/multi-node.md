# Running Servera on several servers

Start with one server; add more whenever you need capacity or want to separate workloads. Design
details: [ADR 0011](../adr/0011-multi-node.md).

## Adding a node

1. Prepare a fresh Ubuntu 24.04/26.04 server. It needs:
   - UDP **51820** reachable from your other Servera servers (the encrypted mesh),
   - TCP 80/443 if you want it to serve traffic directly.
2. Dashboard → **Nodes → Add node**. Copy the join command (the token is shown once).
3. Run it on the new server:
   ```bash
   curl -fsSL https://servera.example.com/install.sh -o install.sh && \
     sudo bash install.sh --join https://servera.example.com --node-token srvnode_...
   ```
4. The node appears as online within a minute. All nodes connect to each other over WireGuard
   automatically.

If you reinstall a node's server, use **New join token** in its menu and run the installer again.

## A machine behind a router

A computer at home or in an office (a mini PC, a Raspberry Pi, a box with a GPU or a large disk, an
Ubuntu VM on a Mac) can join too, with nothing opened on its router. Design:
[ADR 0085](../adr/0085-servers-without-a-public-address.md).

1. Servers → **Add Server** → **Behind a router**. The join command ends with
   `--no-public-address`.
2. Run it on the machine (Ubuntu 24.04/26.04, amd64 or arm64). It only needs to reach the internet:
   it connects out to your public servers, and they answer over the same connection.
3. Move services to it from their **Settings → Server**. Domains keep pointing at your public
   servers, whose edges forward the traffic over the encrypted network.

What is different about it:

- **It runs only what you move to it.** New services, replicas, standbys and the services of a lost
  server never land there on their own.
- **Nothing moves off it.** While it is off, its services are down and a notification says so; they
  run again when it is back. A service with replicas on public servers keeps serving from those.
- **It does not vote** on automatic takeover and holds no standby.
- **No TCP proxy** for a service on it: a TCP proxy is published on the service's own server.
- **Two such machines** reach each other through one of your public servers.

If the Servers page shows **No private network** for a server, the encrypted network has not
connected to the servers it names for five minutes: UDP may be blocked where the machine is, or a
machine behind a router joined without `--no-public-address` (join it again with the flag).

## How work is placed

- New services go to the online node with the most free memory.
- A service stays on its node across deployments.
- A service with a volume (databases) always runs on the node holding its volume.
- A **cordoned** node keeps its services but receives no new ones.
- The **replicas** of a service without a volume go to different nodes: the second replica to the
  least loaded node that runs none yet, and so on; nodes are shared only when there are more replicas
  than nodes. The deploy log, the service's Overview (Replicas) and its Deployments tab say where
  each one runs. A service with a volume runs one replica.

## Services on different nodes

Services of an environment keep finding each other by their private names
(`postgres`, `postgres.servera.internal`, and `postgres.railway.internal` in a project imported
from Railway) wherever they run. Between
nodes, traffic goes through the WireGuard mesh. On every node, each service's address holder owns its
names and forwards to its replicas wherever they run ([ADR 0028](../adr/0028-stable-service-addresses.md)),
so moving a service to another node changes nothing for its clients: same name, same address. TCP
and UDP both work across nodes. A new service's name resolves on every node of its environment as
soon as the service is created, before its first container starts, wherever that container runs.

Projects stay isolated across nodes too: a node accepts mesh traffic into an environment's network only
from the same environment on other nodes.

## Domains

Every node's edge proxy serves every domain and forwards to the nodes running the service's replicas.
Point DNS at any node, or at several for redundancy: a domain whose records all point at one node is
down while that node is, wherever its service runs.

## Outbound address

Apps reach the internet from the public address of the server they run on (Servers → the server →
Public address). An API that accepts only known addresses needs that address:

- A service stays on its server across deployments, so its outbound address stays too.
- A service with a volume never moves on its own. One without can move when its server is lost, and
  its replicas spread across servers: give the API every server's address, or keep that service to
  one replica.
- **Move** (Settings → Scale) puts a service on the server whose address you gave.

A shared outbound address for services on several servers (a NAT gateway or floating IP your
provider offers) is set up at the provider, outside Servera.

## Images on several nodes

A service built on one node has its image copied to a second node over the mesh, so the image
survives the loss of the node that built it and a move does not need to build again. The receiver
loads a copy only after its SHA-256 matches the sender's. The deploy log says where the copy went;
a copy that fails is a warning and does not affect the deployment. Images from registries are not
copied: each node pulls them by digest. Design: [ADR 0031](../adr/0031-surviving-a-node-loss.md).

## Disk: old images

Every deploy of a service Servera builds leaves an image, and with several servers a copy on a
second one. Every 6 hours each server removes the built images no longer needed: it keeps those of
deployments that run or are on their way, anything younger than 24 hours
(`SERVERA_IMAGE_GC_MIN_AGE`), and the last three deployments of each service that went live. An
image a container uses, even a stopped one, is never removed; images pulled from registries and
Servera's own images are not touched. `POST /api/v1/system/image-gc` (installation owner) runs it
now and says what each server freed.

## Moving a service

Service → Settings → **Node → Move to…**

- **Without a volume:** the live deployment runs again on the target node, unchanged: its image is
  copied there over the mesh (nothing is rebuilt) and settings you have not deployed yet stay
  pending. Traffic switches without downtime. If no online node holds the image, the same commit or
  upload is built again on the target.
- **With a volume:** a backup is taken (databases), the service stops, the volume is streamed directly to
  the target node over the mesh, checked with SHA-256, and the service starts there. If anything fails,
  the service restarts on its old node with its untouched volume. The old copy stays on the previous
  node for a day, so moving back within it overwrites that copy, and is then removed
  ([ADR 0039](../adr/0039-removing-deleted-volumes.md)).

Downtime for a database move is the time to copy its volume.

## When a server is lost

Design: [ADR 0031](../adr/0031-surviving-a-node-loss.md).

1. **After about 45 seconds** of silence (a server that lost power never closes its connection),
   the control plane treats the node as disconnected. From **15 seconds** of silence its replicas
   already receive no traffic where the service has replicas on other nodes; requests sent to them
   in those first seconds can fail.
2. **After 3 minutes** disconnected (`SERVERA_NODE_LOST_AFTER` in `/opt/servera/.env`, at least
   `30s`; `off` turns this off), the node is **lost**. Every service without a volume that ran on it
   runs again on the nodes that are left: the same image (from the copy another node keeps) and the
   same settings, nothing rebuilt. A notification lists what moved where.
3. **Services with a volume stay**: their data is on that node. The notification names them; bring
   the node back, or restore their latest backup into the service on another node.
4. **When the node comes back**, it removes its old copies of the services that moved. Nothing moves
   back on its own: move services back when you want them there.

Nothing is moved while a node is being upgraded from Settings → Updates, or in the first minutes
after the control plane starts. If the node running the control plane is lost, nothing can be
decided: the other nodes keep running their services until it is back.

## Maintenance: draining a node

Nodes → node menu → **Drain**: the node is cordoned and every service without a volume is redeployed on
other nodes. Services with volumes are listed; move them one by one (or leave them during a short
maintenance). **Uncordon** when the node is back.

A node can be removed once it runs no services and holds no volumes.

## Testing locally

```bash
scripts/dev-node.sh up        # adds a simulated second node (Docker-in-Docker) to the dev stack
NODE_NAME=home1 BEHIND_ROUTER=1 scripts/dev-node.sh up  # a node behind a router of its own (NAT)
scripts/multinode-test.sh     # cross-node routing, private names, isolation, volume move, drain
scripts/image-copy-test.sh    # image copies, moves and drains without rebuilding
scripts/replica-spread-test.sh  # replicas on both nodes, by domain and private name, restart, drain
scripts/node-loss-test.sh     # node 2 loses power under load; what keeps answering, what moves
scripts/image-gc-test.sh      # old built images removed on both nodes; what must stay, stays
scripts/volume-gc-test.sh     # deleted volumes and moved copies removed a day later; live ones stay
scripts/dev-node.sh down      # removes it
NODE_NAME=node3 scripts/dev-node.sh up   # a third node, for automatic takeover (ADR 0033)
scripts/takeover-test.sh      # automatic takeover on three nodes
```

The servers reach each other on their mesh addresses (volume and image transfers, the voters of
automatic takeover): the mesh firewall lets the other servers' mesh addresses in, also through a
host firewall such as the installer's ufw, and nothing else from the mesh.

After rebuilding `servera-server` locally, run `scripts/dev-node.sh up` again: the simulated node connects
to the server container's address, which changes when the container is recreated.
