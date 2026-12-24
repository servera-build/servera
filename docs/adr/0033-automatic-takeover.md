# 0033. Automatic takeover of a Postgres database, decided by a majority

- **Status:** Accepted (2026-12-10); built as a beta (2026-12-10); tested on real servers
  (2026-12-10, section 5e), for 72 hours (2026-12-21) and under the simulation's faults (2026-12-24,
  section 5f); still a beta until 12 more hours under load on the code of section 5g
- **Date:** 2026-12-10

## Context

[ADR 0032](0032-postgres-high-availability.md) gives a Postgres database a synchronous standby on
another server, and a **confirmed** takeover when the database's server is lost. With two servers
that is the best that can be done: nothing can tell a dead server from one that is only cut off, so
a person confirms. ADR 0032 decided that with three or more servers the takeover becomes
automatic, with a lease granted by a majority (its step 2b). This ADR is that design.

### What makes it hard

Promoting the standby is only safe if the old database cannot acknowledge a write that the
standby does not have. Otherwise a client is told "committed", and the write is gone after the
takeover.

Today the database's own agent stops waiting for its standby when the standby stops following:
the **sync guard** (ADR 0032) makes commits asynchronous after about 10 seconds, on its own, so the
database never blocks on a standby that is gone. With a person confirming the takeover that is
right. With an automatic takeover it is the bug: a database only cut off from the others turns
asynchronous, keeps acknowledging writes, while the others promote its standby. The model checker
found this in five steps (below).

### How others do it

- **pg_auto_failover:** a monitor (a separate Postgres) runs a state machine. The primary stops
  waiting for its standby only when the monitor moves it to `wait_primary`; with the monitor
  unreachable, the standby cannot be promoted.
- **Patroni:** the primary holds a leader key with a time to live in etcd, Consul or ZooKeeper; a
  primary that cannot renew it demotes itself. `synchronous_mode` only promotes a synchronous
  standby; `synchronous_mode_strict` never commits without one.
- **CloudNativePG:** a lease keeps a replica from being promoted while the old primary holds it,
  and an isolation check restarts a primary that can reach neither the Kubernetes API nor another
  instance.

All three separate the same two questions: **who may be the primary**, decided by something a
majority agrees on, and **whether the primary may commit without its standby**, which must never
be decided by the primary alone if the standby can be promoted.

## Decision

### 1. One rule, kept by a majority

Every database with a standby and automatic takeover has a small **register** with three fields:

| Field | Meaning |
| --- | --- |
| `epoch` | how many takeovers there have been |
| `primary` | the server whose database is the primary |
| `mode` | `sync`: commits wait for the standby, and the standby may be promoted. `alone`: the primary may commit without its standby, and the standby may **not** be promoted |

The register changes only by compare-and-set, and two changes exclude each other:

- **The primary's agent** asks for `alone` when its standby stops following, and stops waiting for
  the standby only after the register says `alone`. Back in step, it **first** makes commits wait
  for the standby again, then waits until the standby has written everything up to the database's
  WAL position at that moment (its flush position, not a lag below a threshold), and only then
  records `sync`.
- **The takeover** changes `(primary: A, mode: sync)` to `(primary: B, mode: alone, epoch + 1)`, and
  only then promotes B.

Whichever comes first wins; the other fails and changes nothing. So a primary that may commit alone
is never replaced, and a primary that is replaced can only commit through its standby, which, once
promoted, no longer follows it: its commits wait forever and are never acknowledged.

**Nothing in this depends on clocks or timing.** A server may be paused, cut off or slow for any
time, the network may drop at any moment, an agent may restart mid-step, and a replaced primary may
never learn that it was. The checked property holds in all of them (section 5). Timing only decides
*when* a takeover happens.

### 2. The register: CASPaxos among the agents

The register is kept by the **agents of all servers**, each one a voter, with
[CASPaxos](https://arxiv.org/abs/1802.07000): a change reads the latest value from a majority and
writes the changed value to a majority, with no leader and no log. A read goes through the majority
too: every read is linearizable. Agents talk to each other over the encrypted mesh
([ADR 0011](0011-multi-node.md)), on a port of their mesh address, so the register works while the
control plane is down: a primary whose standby fails can still get `alone` and keep committing.

- **Voters** are every server, including **witnesses**: servers that take no work (`schedulable:
  false`) and exist to vote. Two data servers and a small witness are enough.
- **Automatic takeover needs three voters or more.** With two, there is no majority to agree, and
  ADR 0032's confirmed takeover and sync guard stay as they are.
- Adding or removing a voter changes what a majority is. It follows the CASPaxos paper's procedure,
  is modelled before it is built, and until then the voter set is fixed while a database has
  automatic takeover (adding a server asks for it to be turned off and on again).

### 3. The lease: when a takeover is tried

The register says whether a takeover is **allowed**; the lease says when it is **worth trying**.
The primary's agent sends a heartbeat to every voter every 2 seconds. Each voter remembers when it
last heard one, on its own monotonic clock. The control plane tries a takeover when a majority of
voters have not heard from the primary for **15 seconds**, and the register is in `sync`.

A heartbeat is not part of the register: losing one can delay or cause a takeover, never make one
unsafe.

**The lease counts only while the control plane reads the register** (added 2026-12-17). A voter's
silence counts from when the control plane last began reading the register through a majority: its
own start, or the end of a stretch with no majority. Before then it could not have acted, and the
primary may have been cut off from the voters together with it: a primary that fenced itself while
cut off starts again once it hears the majority and the register still names it (section 4). The
72-hour soak found the race this closes: the database and the control plane on one server, which
lost power and stayed cut off for two minutes; the primary fenced itself, as it should, and when
the cut healed the control plane read a lease long expired and took the database over four seconds
later, ahead of the primary starting again. Now the primary gets one lease (15 seconds) after the
majority answers again; a primary still silent then is taken over. The cost is the same delay for a
database whose server really is lost while the control plane cannot read the register, or right
after the control plane starts.

### 4. Who does what

- **The control plane carries out the takeover**, as for a confirmed one (ADR 0032): it changes the
  register, promotes the standby, hands its volume to the database, deploys it there and takes a
  base backup. If it stops between two steps, it finishes them when it starts again, from the
  register. **While the control plane is down there is no takeover**: the control plane is still a
  single point for deploys, domains and the dashboard too, and making it highly available is a
  milestone of its own. Databases with automatic takeover are therefore placed, where there is a
  choice, away from the control plane's server.
- **The primary's agent** keeps the register and the database's waiting in step (section 1), and
  **fences** its database: it stops it as soon as it reads that the register names another primary,
  and when it has reached no majority for 10 seconds (less than the 15 of the lease), so that its
  clients reconnect to the new primary instead of waiting.
- **A server that comes back** after a takeover reads the register before starting anything, as the
  confirmed takeover already ensures through its desired state.
- **The register's primary stopped** (it fenced itself while cut off, and no takeover happened
  because it was allowed to commit alone) is started again by the control plane once it is
  reachable: otherwise the database would stay down for good.

### 4b. Commands are fenced by epoch

The control plane's commands to an agent (promote, start, rebuild) can arrive late, twice, or after
the next takeover: a desired state pushed again, a retried request, a server that was paused. The
simulation (below) found the consequence: a promotion sent for one takeover arrived after the next
one, when that server had been rebuilt as the standby of the other, and made a second primary that
acknowledged a write the register's primary never had. The TLA+ model, once it let commands arrive
late, found a second form: a rebuild checked against the register, then carried out after a later
takeover had made its server the primary, overwrote the primary's data.

So every command carries the register's epoch and primary, and an agent carries one out in two
steps (Go: `takeover.Gate`):

1. it reads the register through the majority, which must still say what the command assumes;
2. in one local step with the act, it refuses a command older than the highest epoch it has acted
   on or read, and keeps the command's epoch on disk **before** acting.

A read alone is not enough (the register can move between the read and the act), nor is the local
epoch alone (a node does not know of a takeover it took no part in until it reads one).

### 4c. Proposers retry with a higher ballot

A proposer outbid by another (a voter promised a higher ballot) tries again after a short random
wait with a higher ballot. The control plane reads the register every few hundred milliseconds; an
agent that gave up when outbid never got its read through, and a takeover was never carried out
(found by the simulation's check that the database works again once the faults end).

### 5. Checked before it is built

Both protocols are written in TLA+ under [`docs/formal`](../formal) and checked with TLC, which
explores every order of events within the model's bounds:

- **`Takeover.tla`**: two data servers, the register, writes and acknowledgements, replication,
  the network dropping and returning, agents restarting mid-step, takeovers, fencing that may never
  happen or happen at any moment, and the control plane's commands (promote, start, rebuild), each
  of which may arrive at any later time, again. Property: every acknowledged write is on the server
  the register names as the primary. With three writes and two takeovers TLC explored 11,987,064
  distinct states: **no violation**. `TakeoverDeep.cfg` (four writes, three takeovers) ran for an
  hour on a laptop and explored 136 million distinct states without a violation before it was
  stopped. On 2026-12-24 it ran to its end: told that the two servers can change places, and so can the
  writes (`SYMMETRY`), TLC has up to 48 times fewer states to visit for the same cases. It explored all
  11,380,976 of them in two and a half minutes: **no violation**. It is in CI since, and the smaller
  check with it (1,029,242 states). Three flawed variants show the property is not true by accident:
  - *the primary stops waiting for its standby on its own* (today's sync guard): a lost write in 5
    steps (write, stop waiting, takeover, acknowledgement);
  - *`sync` recorded as soon as commits wait again*: a lost write in 8 steps. This is why the
    standby's flush position, not "less than 16 MB behind", decides;
  - *commands carried out without the gate* (section 4b): a lost write in 16 steps.
- **`Register.tla`**: CASPaxos with three voters, two proposers (an agent and the control plane),
  messages delayed, duplicated or lost, proposers giving up at any point. Property: the values a
  majority accepted are totally ordered, each extending the last (linearizability). With three
  ballots TLC explored 365,025 distinct states (the voters' symmetry reduced): **no violation**;
  `RegisterDeep.cfg`, run by hand with four ballots (two attempts per proposer),
  explored 26,359,089 distinct states in under three minutes: no violation. A proposer that takes any promised value instead of
  the newest loses an accepted change in 13 steps.

`scripts/tla-check.sh` runs all of them; CI runs it on every change.

### 5b. The code, in simulation

The register (CASPaxos acceptor and proposer), the primary's guard and the gate are written in Go
(`internal/takeover`) as state machines with no network or clock of their own. A deterministic
simulation drives them: two data servers and a witness, a simulated Postgres with streaming
replication and synchronous commits, clients writing numbered rows, and the control plane trying
takeovers when the lease runs out and also at random moments. Faults: partitions one way or both,
servers paused for up to ten seconds, messages lost, duplicated or up to 1.5 s late, agents
restarted mid-operation, the control plane down between deciding and promoting. After every event
it checks both properties (no acknowledged write missing from the register's primary; no two
values chosen for one version), and at the end, with the faults gone, that writes are acknowledged
again.

It found the two defects of sections 4b and 4c and the stopped-primary case of section 4, all
before any of it ran on a server. With them fixed: **2,000 runs of 90 simulated seconds, 8,678
takeovers, no failure**; CI runs 1,000 on every change. The three flawed variants are caught there
too (at the 5th, 81st and 40th seed), and so are a register that forks and a database that never
recovers.

### 5c. How it is built into Servera

**How the voters reach each other.** The agent runs on the system bridge, not on the host's
network, and the register must work while the control plane is down. A first design gave the
agents a network of their own in the mesh's container range; it would have worked only with
replies leaving the agent by another path than the requests came in, which a server with strict
reverse-path filtering drops. So the voter is reached like volume and image transfers already are:
on the server's own mesh address (`10.127.0.N:7600`), by a small container on the host's network
(`servera-voter`, the agent's image, no capabilities, read-only) that passes each connection to the
agent's voter over a unix socket on the agent's data volume. It takes connections only from other
servers' mesh addresses; a container of an environment keeps its own address across the mesh and
is turned away, on its own server and on others. Every request is also signed (HMAC-SHA256 over
the body, the path and a timestamp, refused when more than 60 seconds off) with an installation
secret the control plane gives the agents. Requests the agent sends to another server's mesh
address leave through its bridge and the host, as every other request between servers does.

The mesh firewall now lets other servers' mesh addresses in to the server itself: the installer's
ufw denies incoming traffic, and without this rule the voter, and volume and image transfers
between real servers, were turned away (the dev stack has no ufw, which is why it never showed).

**What the agents keep on disk** (`/var/lib/servera/takeover`): the acceptor state of every register
(written to a temporary file, synced, renamed, the directory synced, before the acceptor answers),
each register's gate epoch, the voters and the secret (so an agent that restarts while the control
plane is down still votes and guards), and which databases it fenced.

**One register per database and generation.** The key is `<service>/<environment>/<generation>`.
The voters of a register are fixed when automatic takeover is turned on (CASPaxos needs a fixed set:
a majority of one set and a majority of another need not overlap). Adding or removing a server, or
turning automatic takeover off and on, starts a new generation with the servers that vote then.

**Turning it on** (installation owner; the database has a standby; three voters or more, all online
with an agent that has the feature): the control plane records the generation and its voters, pushes
the desired state in which the database is managed by its register (ADR 0032's sync guard stops
managing it), and writes the register's first value: **always `alone`**. A database that already
waits for its standby may have acknowledged, before, commits the standby does not have (ADR 0032's
guard waits again once the standby is less than 16 MB behind); so the guard goes the whole way:
waits, catches up, records `sync`.

**The guard on the primary's server** drives `takeover.Guard` against Postgres every 500 ms:

- *waits for the standby*: `synchronous_standby_names` set, read in a new session;
- *the standby*: `pg_stat_replication` (`state = 'streaming'`, `flush_lsn`);
- *stop waiting* (after the register says `alone`): `ALTER SYSTEM RESET synchronous_standby_names`
  and a reload;
- *wait again, then mark*: `ALTER SYSTEM SET synchronous_standby_names` and a reload are not in force
  when they return: a commit waits for a standby only once the checkpointer has read the new
  setting. The guard therefore waits until a new session sees the setting (the postmaster has
  reloaded and signalled every process), runs `CHECKPOINT` (which the checkpointer only starts
  after it handled the reload), and only then reads `pg_current_wal_lsn()` as the mark. Every commit
  acknowledged before the mark is in the WAL before it, and every one after waited for the standby.
- *fence*: stops the database's container and records it, so that the agent's supervision does not
  start it again. When the guard later reads the register through the majority and it still names
  this server at the epoch it knows, it starts the database again itself: no takeover happened.

**Heartbeats** go from the primary's agent to every voter every 2 seconds; each voter answers the
control plane's question "how long since you heard it?" from its own monotonic clock.

**The control plane** runs, for every database with automatic takeover, every 2 seconds: it reads
the register (relaying its proposer's messages to the voters through their connections to it), asks
the voters for the lease, and when a majority have not heard the primary for 15 seconds and the
standby's agent is connected, it takes over: `TakeOver` through the register, then a **promote
command** to the standby's agent (which reads the register itself, checks it with its gate, and runs
`pg_promote`), then the volume handover, the deployment on the standby's server and the base backup
of ADR 0032. The deployment carries the register's epoch: an agent does not start a database whose
epoch is older than its gate's, so a desired state pushed late cannot start an old primary. A
person's **Make the Standby the Database** goes through the register too when automatic takeover
is on.

**Several of these run at once** without stepping on each other: one operation per register on the
agent (the guard and commands take turns), one takeover at a time per register on the control plane,
and every proposer outbid retries with a higher ballot after a random wait, as long as the refusal
took; the control plane's waits longer, so that the agent, which must hear a majority to keep its
database running, gets through first.

**On slow links** (2026-12-24, section 5f). A voter that has not answered is asked the same
question again every 800 ms, at the same ballot, so that its answer to an earlier asking still counts;
only a refusal starts an operation over. In the model this is a message delivered twice. An
operation has 8 seconds, less than the 10 after which the guard stops the database, and runs beside the guard's loop: heartbeats
go on, and the database is stopped in time, while one waits.

**A standby that streams but crawls** is as good as gone: the guard also asks for `alone` when the
standby has not reached a position the database had 8 seconds earlier, and waits for it again only
once it has kept within 2 seconds for 10. PostgreSQL itself notices only a connection that
carries nothing at all. ADR 0032's sync guard follows the same rule.

**The guard speaks to its own database** over the socket in its container. The name its clients use
(`PGHOST` in that container) leads to the new primary after a takeover.

### 6. What a person chooses

**Add Standby** asks *Take over automatically* or *Ask me first*. Automatic is preselected when the
installation has three voters or more; either can be changed later.

### 5d. Measured on the dev stack

`scripts/takeover-test.sh`, three servers (Docker-in-Docker for two of them), the database on
node 2, its standby on node 3, node 1 the third voter, a client writing a row every 100 ms
through the database's name:

- turned on, the register went from `alone` to `sync` once the standby had caught up; an
  environment's container sending a request to a voter, on its own server and across the mesh,
  got no answer;
- node 3 (the standby's) frozen: the database committed alone and wrote again (24 s with the
  first timing, which waited 10 s more after PostgreSQL noticed; now 2 s), and no takeover
  happened in the 25 s after;
- node 2 (the database's) frozen: the standby took over 27 s after the power cut, the client
  wrote again a second later, and all 533 commits it had been told succeeded were there; node 2,
  back, did not start the old database and kept its data;
- with a new standby, node 3 (now the database's) cut off from the network but running: it
  stopped its database 12 s later, the standby on node 2 took over, all 844 acknowledged commits
  were there, and node 3 kept its database stopped once back;
- the agent of the database's server restarted: no takeover, back in sync;
- turned off: ADR 0032's guard made commits wait for the standby again; all 1,394 acknowledged
  commits there.

## Alternatives

- **Patroni with etcd.** Proven for a decade, and what Railway runs. It runs Postgres itself, so
  every database container would carry it, which breaks running any PostgreSQL image that keeps the
  official image's contract (ADR 0027), and it overlaps with what the agent already does: starting,
  stopping, configuring and fencing containers.
- **pg_auto_failover.** Its monitor is the single arbiter: with the monitor unreachable and the
  standby failing, the primary cannot stop waiting and writes block. It also needs its extension in
  the image.
- **The control plane as the arbiter.** The same limit as pg_auto_failover's monitor: a control
  plane outage plus a standby failure would block writes.
- **Raft (an embedded etcd or hashicorp/raft).** A replicated log, leader election and membership
  changes, to keep a few fields per database. CASPaxos keeps exactly a register, with less to get
  wrong.
- **Allowing a promotion that may lose the last writes** (Patroni's `maximum_lag_on_failover`).
  More availability for a bounded loss. Not the default; it can be added as a choice later.

## Consequences

- With three servers, or two and a witness, the loss of the database's server is handled without
  a person, with no acknowledged write lost. With two, nothing changes.
- **When the standby is gone and the primary reaches no majority either**, commits wait until one
  of them is back. That is the price of never losing an acknowledged write; pg_auto_failover and
  Patroni's strict mode make the same trade.
- A mistaken takeover (a network that drops for longer than the lease) costs about a minute of
  downtime and a new copy for the standby. The 15 seconds are a balance; they are measured, not
  guessed (below).
- **PostgreSQL's own limit stays:** a commit whose wait for the standby is cancelled (the client
  cancels, or the primary restarts) is committed locally, and visible to other sessions, without
  the client having been told it committed. If a takeover follows, it is gone. No synchronous
  replication in PostgreSQL avoids this; it is documented.
- The agents get a server-to-server port on the mesh, authenticated with the installation's
  credentials.

### 5e. Measured on real servers

`scripts/takeover-real-test.sh`, three servers of three providers in three countries: the control
plane's in Frankfurt (2 vCPU, 4 GB), which also ran the standby; the database's in Helsinki (2 vCPU,
4 GB); a witness in Amsterdam (1 vCPU, 1 GB, joined with `--witness`, with the installer's ufw
active). Round trips over the mesh: 9 to 37 ms. A writer with a replica on each of the two first
servers wrote a row every 100 ms through the database's name, with TCP keepalives as an application
should set them.

A power cut is a reboot through sysrq (no sync, no unmount) after which the server stays cut off
from the others for 90 s, set up at boot before Docker: a cloud VM is back in about 20 s, sooner
than a takeover is decided, so a plain reboot tested a blip and not a lost server. Cuts are the
server's own iptables, not the provider's firewall; the power was not cut through the providers'
APIs, as section "How it is tested" planned: the test needs no provider account.

Three runs in a row, each of every step, on the same code:

| Step | Result |
|---|---|
| on | `sync` once the standby caught up; a commit waits 36 to 39 ms for the standby across the WAN |
| the witness rebooted | no takeover |
| the standby's server, and the control plane's, cut off | the database committed alone after 17 to 18 s, with no control plane; back to `sync` once healed |
| power cut on the database's server | taken over after 32 to 33 s; the writer wrote again after 37 to 38 s; all acknowledged commits there (1,222, 1,249, 1,285); the old server kept its database stopped |
| the database's server cut off, running | it stopped its database after 14 to 15 s; taken over; all rows there; it kept it stopped once healed |
| the agent of a primary restarted | no takeover |

Getting there, the real servers found what the dev stack could not, all fixed and in the changelog:
the agent's own traffic left for the mesh with its container's address (the installer's Docker pool
lies inside the range kept unmasqueraded), so the voters never heard each other and the guard
stopped the database for want of a majority, as it should; a cancelled request closed the agent's
whole connection; a nested read lock froze the control plane when an agent connected in between;
a send to a server that lost power held its caller for the write timeout; the address of ADR 0028
never forgot connections to a target that went away; a replaced agent connection marked its node
offline; and the dashboard showed a stale register reading as current. One run found the control
plane refusing a takeover: the database had gone alone during a cut the test had just healed, and
the test, fooled by that stale reading, cut the power before the standby caught up. That refusal is
the rule of section 1 at work.

### 5f. Faults on real servers: a frozen server, one-way cuts, slow links

`scripts/takeover-faults-test.sh` (2026-12-24), on the servers of section 5e: the faults that only the
simulation had met. Two writers commit through the database's name, and four clients in each
database's own container commit straight into it, so the times also say which of the two databases
acknowledged. Each fault three times in a row, on the same code:

| Fault | Result |
|---|---|
| every container on the database's server (database, agent, voter, mesh) frozen for 120 s, 9 times: a third of them silent on the mesh, a third with an agent that wakes 15 s after its database | taken over after 28 s, during the freeze; 17 to 20 s between the old database's last acknowledgement and the new one's first; awake, the old one was seen running for up to 8.5 s, acknowledged nothing, and was stopped |
| the mesh cut one way for 200 s, 12 times: database → standby, standby → database, database → witness, witness → database | no takeover; without its standby the database went on alone after a longest wait of 8.7 s; without the witness 0.8 s |
| the mesh loses 15 % and adds 150 ± 50 ms each way, for 300 s, 3 times | no takeover; longest wait 9.8 to 10.6 s |
| the mesh loses 15 % and adds 300 ± 100 ms each way, for 300 s, 3 times | twice no takeover, longest wait 14.8 and 21.6 s; once taken over, 31.8 s between the two databases' acknowledgements |

After each one every acknowledged commit was there (123,488 in all), one server ran the database, and
it was in sync with a standby again.

The freezes and the one-way cuts passed on the code as it was. The slow links did not, and no commit
was lost there either, but the database did not serve: 298 s, all of the fault, at 300 ms each way, and
up to 125 s at 150 ms. Three defects, fixed as section 5c says under *On slow links* and after it:

- a proposer gave each round 800 ms and then started over at a higher ballot, so from about 400 ms for a
  round trip no answer ever counted: no majority for the guard, which stopped the database as it
  should, and none for the takeover either;
- a standby that kept its connection and hardly received anything held every commit, because PostgreSQL
  counts it as streaming;
- the guard's `psql` followed the `PGHOST` of its container, which after a takeover leads to the other
  server's database.

What this does not test: a whole virtual machine paused, with its clocks (here the kernel, Docker and
SSH went on), and loss on the agents' connections to the control plane, which do not use the mesh.

### 5g. The second soak: two databases on one server

`scripts/takeover-soak-test.sh` again (2026-12-24), on the code of section 5f, with a second protected
database on the control plane's server. 47 rounds were clean (160,704 acknowledged commits checked); the
48th, a power cut of the server that held the control plane and both databases, ended in a takeover that
should not have happened. All 4,508 commits acknowledged around it were there, and one server ran the
database.

The guards of all primaries on a server stop and start their databases at the same moment, and each writes
down what is fenced, in one file. Two wrote the same temporary file at once. The one that lost, while its
database was being freed, never took up its guard again: the database ran, no voter heard of it, and once
the lease was over its standby took over, as the protocol says. The writes now go one after the other, a
database that cannot be written down as free stays stopped, and its guard tries again
(`TestTakeoverFencesAtOnce`). The register kept both properties throughout: this was availability, not
safety. The 12 hours start over on this code.

## How it is tested (before it is called done)

1. The TLA+ models (section 5), in CI.
2. The Go code of the register and the agent's decisions written against an interface for the
   network and the clock, run in **simulation** with thousands of random schedules of partitions,
   delays, restarts and clock jumps, checking the same two properties, in CI.
3. The dev stack with **three nodes** and a nemesis that freezes nodes, cuts links one way or both
   (iptables), adds delay and loss (tc netem), kills agents and restarts the control plane
   mid-takeover, for hours, while long-running clients write numbered rows; a checker verifies
   that every acknowledged row is there and that no row was acknowledged by two primaries.
4. **Real servers**: three cloud servers in three data centres (and two plus a witness), with hard
   power-offs through the provider's API, partitions through its firewall, and reboots. Done
   (section 5e) with two servers and a witness, power cuts by sysrq and a cut at boot, partitions
   by the servers' own iptables, and (section 5f) freezes, one-way cuts and slow links.
5. **72 hours** under load with the nemesis on real servers, then a first release where automatic
   takeover is a beta the person turns on, before it becomes the default.
