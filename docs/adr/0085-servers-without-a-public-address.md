# 0085. Servers without a public address

- **Status:** Accepted
- **Date:** 2026-12-20
- **Refines:** [0011 Multi-node](0011-multi-node.md), [0031 Surviving a node loss](0031-surviving-a-node-loss.md),
  [0033 Automatic takeover](0033-automatic-takeover.md)

## Context

A machine at home (a mini PC, a Raspberry Pi, an Ubuntu VM on a Mac, a box with a GPU or a large
disk) is cheap capacity, but it sits behind a router: it has no public address, and nothing on the
internet can open a connection to it. Today a server joins only if the other servers reach its UDP
port 51820 (ADR 0011), so such a machine cannot join at all.

The goal: a small public server stays the front door (domains, certificates, the control plane), and
a machine at home joins it and runs the services its owner puts there, reached through the encrypted
mesh. No port is opened on the router, and no relay outside the installation is involved: Servera
stays self-hosted only.

A machine at home is also less dependable than a server in a data center: its internet connection
and power go away, its address changes, and it may be switched off. The design keeps that from
weakening anything that runs on the public servers.

## Decision

### 1. Declared when it joins

The installer takes `--no-public-address` with `--join`. The agent then reports no mesh endpoint and
says in its hello that it has no public address; the control plane records `public = false` for the
server and clears any endpoint it had. Joining again without the flag makes it public again. The
dashboard's **Add server** dialog has the choice and shows the matching command, and the Servers
page shows such a server as *No public address*.

Not guessed: a cloud server's public address is often not on its interface either (AWS, GCP), and a
wrong guess in either direction breaks the mesh. The installer prints a hint when the detected public
address is not on any interface of a machine that joins without the flag.

The control plane's own server is always public (the other servers and the people using it reach
it). A witness (ADR 0033) cannot be one: it exists to vote, which such a server does not (section 4).

### 2. The mesh: it dials out, others answer

- It has no endpoint in anyone's peer list. It lists every public server with its endpoint, as every
  server does, and its keepalive every 25 seconds (already set for every peer) opens and keeps the
  router's mapping. A public server learns its current address from its packets (WireGuard roaming):
  the agent sets a peer's endpoint only when the desired state has one, so a learned one is never
  overwritten.
- Its WireGuard listens on a random port, not 51820: nobody dials it, and a home machine may run
  another WireGuard on 51820.
- **Two servers without public addresses** cannot reach each other directly. Their traffic goes
  through one public server, the **hub**: the online public server with the lowest mesh index. On
  each of them, the hub's peer entry also carries the other ones' ranges (their mesh address and
  container range), so packets to them go to the hub, which forwards them out of the mesh interface
  (its rule `-o servera0 -j ACCEPT` already passes them). Sources keep their addresses, so the
  receiving server's isolation rules see the environment the traffic comes from, as today; and the
  hub accepts from each peer only that peer's own ranges (WireGuard's cryptokey routing), so a server
  cannot pass as another through the hub. When the hub goes offline, the next desired state names
  another one.
- The trust model is unchanged: every server of an installation is trusted with what runs on it.

### 3. No public traffic, no automatic work

- **No traffic from the internet.** Its address is not among the installation's public addresses
  (domain checks, DNS set up through Cloudflare), its edge publishes no ports, and a service on it
  is reached through the edges of the public servers, which forward over the mesh. A TCP proxy is
  published on the server its service runs on, so a service with one cannot run there, and one
  cannot be added to a service that runs there (later: published on a public server, see below).
- **Work only when asked.** It is never picked automatically: not for a new service, a replica, a
  stateless service of a lost server, a drained server's services, a standby, a function, an image
  copy or a preview. A service runs there only after someone **moves** it there, and then stays, as
  every service stays on its server.
- **It is not abandoned when it is offline, and nothing moves off it on its own.** A home machine
  that is off for the night is not a lost server: its services are down until it is back, its
  replicas leave the routing tables as any silent server's do, and an alert says so. They are not
  run elsewhere: they were put there for its hardware (a GPU, a disk), and the public servers may
  not have the room. A service with replicas on public servers keeps serving from those.
  A deployment of a service whose server is offline waits for it for a while (as one whose volume
  is on an offline server does), says why, and fails with that reason rather than starting on
  another server.

### 4. Not a voter, not a standby

Automatic takeover's voters (ADR 0033) and a database's standby are chosen only among public
servers. A voter that is often away makes a majority harder to reach, and a primary that cannot
reach a majority stops its database; a standby that is often away keeps its primary committing
alone. Registers created before a server stops being public keep their voters (the voter set of a
register never changes, ADR 0033); the server keeps voting from behind its router, over the mesh.

### 5. Seeing the mesh

Every agent reports, for each peer, when the last WireGuard handshake was. A server that has had no
handshake with a peer for three minutes while both are online is shown on the Servers page ("No
private network to *server*"), for every server, public or not. This is how a server marked public
that is in fact behind a router shows up, and how a network that blocks outgoing UDP does.

## Failure modes

| What happens | Effect | Why it is safe |
| --- | --- | --- |
| The home internet or power goes away | Its services are down; its replicas leave the routing tables after the usual delay; an alert | Nothing moves; nothing on the public servers depends on it (section 3, 4) |
| Its public address changes (the provider's DHCP, the router restarts) | The next keepalive (25 s at most) carries the new address; peers update their endpoint | Roaming is WireGuard's own; no endpoint is ever pinned for it |
| A public server restarts | Until the home server's next keepalive (25 s at most), the public server has no address for it | The home server keeps a peer entry with the public server's endpoint, so it reconnects on its own |
| The hub goes offline | Traffic between two home servers stops until the control plane names a new hub in the next desired state | Public ↔ home traffic does not use the hub |
| The control plane is down | No new hub can be named; everything else on the mesh keeps working | As for every server today |
| The router forgets an idle mapping in under 25 s | The home server's mesh drops in and out | Shown by section 5; rare (most routers keep UDP mappings 30 s or more) |
| Outgoing UDP is blocked (some office networks) | The mesh never connects | Shown by section 5; not supported (it would need a TCP fallback) |
| A server behind a router joined *without* the flag | Its own keepalives still connect it, but every new desired state points the peers back at an address that does not answer until its next keepalive (up to 25 s without traffic to it), and its router's address counts as public | The installer's hint; section 5 when its router also drops the keepalives' replies; joining again with the flag fixes it |
| Two home servers behind one router | Each has its own mapping on the router | Nothing to do |

## Alternatives considered

- **A relay run by the Servera project** (as `relay.servera.build` relays notifications): against
  self-hosting, and the project would carry everyone's traffic and its abuse.
- **Cloudflare Tunnel for each home server:** needs a Cloudflare account and its terms for every
  installation, and covers HTTP only; it is the right tool for an installation with no public
  server at all, which is a separate decision.
- **A full mesh with NAT traversal (hole punching):** two home servers could often talk directly,
  but not behind every router (symmetric NAT), so a relay is needed anyway; the hub is the relay,
  and direct paths can be added later without changing anything here.
- **Treating such a server as cordoned (`schedulable = false`):** a cordoned server is still a voter,
  a standby target for an administrator and public; the reasons differ, and an administrator may
  want to cordon a home server too.

## Consequences

- A home machine joins with one more flag, opens nothing on its router, and runs what is moved to it.
- Its services are as available as the machine; the Move dialog says so.
- Traffic between two home servers takes two mesh hops through a public server.
- Later, on the same model: TCP proxies for services on such servers, published on a public server.

## Verified

On the local stack (`scripts/dev-node.sh` with `BEHIND_ROUTER=1`: each home machine behind a
container that masquerades its traffic and drops new connections from outside), with three public
servers and two home machines:

- Both home machines connected to every public server, on random ports, with nothing forwarded;
  traffic flowed public → home, home → public, and home → home through the hub.
- New services were placed on public servers only; a service moved to a home machine answered on
  its domain through a public edge, and a service on the other home machine reached it by name
  (`web`, `web.servera.internal`).
- A TCP proxy for a service on a home machine, and moving a service with one there, were refused.
- One home machine paused (power lost) for seven minutes: its service stayed, its deployment count
  did not change, the notification said what was down; it served again within a minute of coming
  back.
- The other home machine's router dropped all UDP: after five minutes the Servers page showed it and
  the three public servers as unable to reach each other; it cleared once UDP passed again.
- The router gave the machine a new outside port: the public server learned it in 6 s. A public
  server restarted: traffic to the home machines came back in 12–17 s.
