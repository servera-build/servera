------------------------------ MODULE Takeover ------------------------------
(***************************************************************************)
(* Automatic takeover of a Postgres database by its standby (ADR 0033).    *)
(*                                                                         *)
(* Two data nodes: the database (primary) and its standby. A register      *)
(* kept by a majority of the installation's nodes (modelled here as one    *)
(* atomic register: Register.tla checks the protocol that keeps it) says   *)
(* which node is the primary and whether it may commit without its         *)
(* standby:                                                                *)
(*                                                                         *)
(*   mode = "sync"   commits wait for the standby; the standby may be      *)
(*                   promoted.                                             *)
(*   mode = "alone"  the primary may commit without the standby; the       *)
(*                   standby may not be promoted.                          *)
(*                                                                         *)
(* The property: a write acknowledged to a client is never lost by a       *)
(* takeover. Nothing here depends on clocks or on how long anything        *)
(* takes: a node may be paused, cut off or slow for any time, the network  *)
(* may drop at any moment, and a node told it is no longer the primary     *)
(* may never hear it. Timing only decides when a takeover happens.         *)
(*                                                                         *)
(* Two flags turn on flawed variants, to show the property is not true by  *)
(* accident:                                                               *)
(*   AsyncNeedsRegister = FALSE: the primary stops waiting for its standby  *)
(*     on its own, as the sync guard does with two nodes (ADR 0032).       *)
(*   CatchUpBeforeSync = FALSE: the primary records "sync" as soon as it    *)
(*     waits for the standby again, before the standby has every write it  *)
(*     acknowledged alone.                                                 *)
(*   CommandsCheckEpoch = FALSE: an agent carries out the control plane's  *)
(*     commands (promote, start, rebuild) without checking that the        *)
(*     register still says what it said when the command was sent. A       *)
(*     command may arrive late, twice, or after the next takeover.         *)
(***************************************************************************)
EXTENDS Naturals, Sequences, FiniteSets, TLC

CONSTANTS
    Nodes,               \* the database's two data nodes
    Writes,              \* the writes clients send (each once)
    MaxTakeovers,        \* how many takeovers to explore
    AsyncNeedsRegister,  \* see above
    CatchUpBeforeSync,   \* see above
    CommandsCheckEpoch   \* see above

ASSUME Cardinality(Nodes) = 2

VARIABLES
    reg,        \* the register: [epoch, primary, mode]
    role,       \* role[n]: "primary", "standby" or "stopped"
    upstream,   \* upstream[n]: the node a standby copies from
    syncConf,   \* syncConf[n]: commits on n wait for a standby (synchronous_standby_names)
    wal,        \* wal[n]: the writes on n's disk, in order
    pending,    \* writes a primary has on its disk and has not acknowledged: <<node, write>>
    acked,      \* writes acknowledged to a client
    used,       \* writes sent so far
    linkUp,     \* the network between the two nodes works
    agent,      \* agent[n]: what n's agent is in the middle of
    mark,       \* mark[n]: n's WAL length when it waited for its standby again
    cmds,       \* the control plane's commands sent so far: each may arrive at any time, again
    approved,   \* approved[n]: the command n's agent checked and will carry out (one at a time)
    nodeEpoch,  \* nodeEpoch[n]: the highest epoch n's agent acted on or read (kept on disk)
    takeovers   \* takeovers so far

vars == <<reg, role, upstream, syncConf, wal, pending, acked, used, linkUp, agent, mark, cmds, approved, nodeEpoch, takeovers>>

Other(n) == CHOOSE m \in Nodes : m # n
Has(n, w) == \E i \in 1..Len(wal[n]) : wal[n][i] = w
IsPrefix(s, t) == Len(s) <= Len(t) /\ SubSeq(t, 1, Len(s)) = s

TypeOK ==
    /\ reg.primary \in Nodes /\ reg.mode \in {"sync", "alone"} /\ reg.epoch \in Nat
    /\ role \in [Nodes -> {"primary", "standby", "stopped"}]
    /\ upstream \in [Nodes -> Nodes]
    /\ syncConf \in [Nodes -> BOOLEAN]
    /\ pending \subseteq Nodes \X Writes
    /\ acked \subseteq Writes /\ used \subseteq Writes
    /\ agent \in [Nodes -> {"idle", "goAsync", "recordSync"}]
    /\ cmds \subseteq [kind : {"promote", "start", "rebuild"}, to : Nodes, src : Nodes, epoch : Nat]
    /\ approved \in [Nodes -> SUBSET cmds] /\ \A n \in Nodes : Cardinality(approved[n]) <= 1
    /\ nodeEpoch \in [Nodes -> Nat]

Init ==
    /\ \E p \in Nodes :
        /\ reg = [epoch |-> 1, primary |-> p, mode |-> "sync"]
        /\ role = [n \in Nodes |-> IF n = p THEN "primary" ELSE "standby"]
        /\ upstream = [n \in Nodes |-> p]
        /\ syncConf = [n \in Nodes |-> n = p]
    /\ wal = [n \in Nodes |-> <<>>]
    /\ pending = {}
    /\ acked = {}
    /\ used = {}
    /\ linkUp = TRUE
    /\ agent = [n \in Nodes |-> "idle"]
    /\ mark = [n \in Nodes |-> 0]
    /\ cmds = {}
    /\ approved = [n \in Nodes |-> {}]
    /\ nodeEpoch = [n \in Nodes |-> 1]
    /\ takeovers = 0

-----------------------------------------------------------------------------
(* Clients and replication                                                 *)

\* A client commits on a primary: the commit is on its disk, not yet acknowledged.
Write(n, w) ==
    /\ role[n] = "primary"
    /\ w \notin used
    /\ wal' = [wal EXCEPT ![n] = Append(@, w)]
    /\ used' = used \cup {w}
    /\ pending' = pending \cup {<<n, w>>}
    /\ UNCHANGED <<reg, role, upstream, syncConf, acked, linkUp, agent, mark, cmds, approved, nodeEpoch, takeovers>>

\* The primary acknowledges the commit: at once when it does not wait for a standby, else once
\* the other node has the write on its disk (synchronous_commit = on).
Ack(n, w) ==
    /\ <<n, w>> \in pending
    /\ role[n] = "primary"
    /\ ~syncConf[n] \/ Has(Other(n), w)
    /\ acked' = acked \cup {w}
    /\ pending' = pending \ {<<n, w>>}
    /\ UNCHANGED <<reg, role, upstream, syncConf, wal, used, linkUp, agent, mark, cmds, approved, nodeEpoch, takeovers>>

\* The standby copies the next write of the primary it follows, over the network.
Replicate(s) ==
    /\ role[s] = "standby"
    /\ linkUp
    /\ LET u == upstream[s] IN
        /\ u # s
        /\ role[u] = "primary"
        /\ IsPrefix(wal[s], wal[u])
        /\ Len(wal[s]) < Len(wal[u])
        /\ wal' = [wal EXCEPT ![s] = Append(@, wal[u][Len(wal[s]) + 1])]
    /\ UNCHANGED <<reg, role, upstream, syncConf, pending, acked, used, linkUp, agent, mark, cmds, approved, nodeEpoch, takeovers>>

LinkDown == linkUp /\ linkUp' = FALSE /\ UNCHANGED <<reg, role, upstream, syncConf, wal, pending, acked, used, agent, mark, cmds, approved, nodeEpoch, takeovers>>
LinkUp == ~linkUp /\ linkUp' = TRUE /\ UNCHANGED <<reg, role, upstream, syncConf, wal, pending, acked, used, agent, mark, cmds, approved, nodeEpoch, takeovers>>

-----------------------------------------------------------------------------
(* The primary's agent: committing alone, and waiting for the standby again *)

\* The standby does not keep up (or the agent thinks so; any time is allowed here): the agent
\* asks the majority to let the primary commit alone, and stops waiting only once it may.
AskAlone(n) ==
    /\ role[n] = "primary" /\ syncConf[n] /\ agent[n] = "idle"
    /\ IF AsyncNeedsRegister
         THEN /\ reg.primary = n /\ reg.mode = "sync"
              /\ reg' = [reg EXCEPT !.mode = "alone"]
              /\ agent' = [agent EXCEPT ![n] = "goAsync"]
              /\ UNCHANGED syncConf
         ELSE /\ syncConf' = [syncConf EXCEPT ![n] = FALSE]
              /\ UNCHANGED <<reg, agent>>
    /\ UNCHANGED <<role, upstream, wal, pending, acked, used, linkUp, mark, cmds, approved, nodeEpoch, takeovers>>

GoAsync(n) ==
    /\ agent[n] = "goAsync"
    /\ syncConf' = [syncConf EXCEPT ![n] = FALSE]
    /\ agent' = [agent EXCEPT ![n] = "idle"]
    /\ UNCHANGED <<reg, role, upstream, wal, pending, acked, used, linkUp, mark, cmds, approved, nodeEpoch, takeovers>>

\* The standby follows again: commits wait for it first, then the register is told.
SyncAgain(n) ==
    /\ role[n] = "primary" /\ ~syncConf[n] /\ agent[n] = "idle"
    /\ role[Other(n)] = "standby" /\ upstream[Other(n)] = n
    /\ syncConf' = [syncConf EXCEPT ![n] = TRUE]
    /\ mark' = [mark EXCEPT ![n] = Len(wal[n])]
    /\ agent' = [agent EXCEPT ![n] = IF AsyncNeedsRegister THEN "recordSync" ELSE "idle"]
    /\ UNCHANGED <<reg, role, upstream, wal, pending, acked, used, linkUp, cmds, approved, nodeEpoch, takeovers>>

\* Only once the standby has everything the primary wrote while alone (its flush position is at
\* least the primary's WAL position when it started waiting again) is the register told "sync".
RecordSync(n) ==
    /\ agent[n] = "recordSync"
    /\ CatchUpBeforeSync => (upstream[Other(n)] = n /\ Len(wal[Other(n)]) >= mark[n] /\ IsPrefix(wal[Other(n)], wal[n]))
    /\ reg' = IF reg.primary = n /\ reg.mode = "alone" THEN [reg EXCEPT !.mode = "sync"] ELSE reg
    /\ agent' = [agent EXCEPT ![n] = "idle"]
    /\ UNCHANGED <<role, upstream, syncConf, wal, pending, acked, used, linkUp, mark, cmds, approved, nodeEpoch, takeovers>>

\* The agent restarts (or its process is killed) in the middle of anything: it forgets what it
\* was doing. Postgres keeps its settings.
AgentRestart(n) ==
    /\ agent[n] # "idle"
    /\ agent' = [agent EXCEPT ![n] = "idle"]
    /\ UNCHANGED <<reg, role, upstream, syncConf, wal, pending, acked, used, linkUp, mark, cmds, approved, nodeEpoch, takeovers>>

\* After a restart the agent reads the register again (through the majority) and goes on from
\* what it finds: allowed to commit alone, it may stop waiting; waiting already, it records
\* "sync" once the standby has everything written so far.
Reconcile(n) ==
    /\ role[n] = "primary" /\ agent[n] = "idle"
    /\ reg.primary = n /\ reg.mode = "alone" /\ syncConf[n]
    /\ \/ /\ syncConf' = [syncConf EXCEPT ![n] = FALSE]
          /\ UNCHANGED <<agent, mark>>
       \/ /\ agent' = [agent EXCEPT ![n] = "recordSync"]
          /\ mark' = [mark EXCEPT ![n] = Len(wal[n])]
          /\ UNCHANGED syncConf
    /\ UNCHANGED <<reg, role, upstream, wal, pending, acked, used, linkUp, cmds, approved, nodeEpoch, takeovers>>

-----------------------------------------------------------------------------
(* The takeover                                                            *)

\* The control plane takes over (when the primary's lease has run out; timing is not modelled:
\* it may happen at any moment): the majority records the standby as the primary, which only
\* succeeds while the primary may not commit alone; then it tells the standby's agent to promote.
Decide(s) ==
    /\ takeovers < MaxTakeovers
    /\ role[s] = "standby"
    /\ reg.primary = upstream[s] /\ reg.primary # s
    /\ reg.mode = "sync"
    /\ reg' = [epoch |-> reg.epoch + 1, primary |-> s, mode |-> "alone"]
    /\ cmds' = cmds \cup {[kind |-> "promote", to |-> s, src |-> s, epoch |-> reg.epoch + 1]}
    /\ takeovers' = takeovers + 1
    /\ UNCHANGED <<role, upstream, syncConf, wal, pending, acked, used, linkUp, agent, mark, approved, nodeEpoch>>

\* The register's primary is stopped (fenced while cut off): the control plane tells its agent to
\* start it again.
SendStart(n) ==
    /\ role[n] = "stopped" /\ reg.primary = n
    /\ cmds' = cmds \cup {[kind |-> "start", to |-> n, src |-> n, epoch |-> reg.epoch]}
    /\ UNCHANGED <<reg, role, upstream, syncConf, wal, pending, acked, used, linkUp, agent, mark, approved, nodeEpoch, takeovers>>

\* A node that is not the primary is to become its standby again, with a fresh copy (Add Standby).
SendRebuild(n) ==
    /\ role[n] # "standby" /\ reg.primary # n
    /\ cmds' = cmds \cup {[kind |-> "rebuild", to |-> n, src |-> reg.primary, epoch |-> reg.epoch]}
    /\ UNCHANGED <<reg, role, upstream, syncConf, wal, pending, acked, used, linkUp, agent, mark, approved, nodeEpoch, takeovers>>

\* The agent checks a command against the register (a read through the majority): the register
\* must still name the command's primary at the command's epoch, and the agent keeps the epoch it
\* read. It acts on it later: the read and the act are two steps, with anything in between. At the
\* act, a local and atomic step, it refuses a command older than the newest epoch it knows, and
\* keeps the command's epoch: a command checked long ago can no longer undo a later takeover.
Check(c) ==
    /\ c \in cmds /\ approved[c.to] = {}
    /\ CommandsCheckEpoch => (reg.epoch = c.epoch /\ reg.primary = c.src)
    /\ approved' = [approved EXCEPT ![c.to] = {c}]
    /\ nodeEpoch' = IF CommandsCheckEpoch /\ reg.epoch > nodeEpoch[c.to] THEN [nodeEpoch EXCEPT ![c.to] = reg.epoch] ELSE nodeEpoch
    /\ UNCHANGED <<reg, role, upstream, syncConf, wal, pending, acked, used, linkUp, agent, mark, cmds, takeovers>>

Act(c) ==
    /\ c \in approved[c.to]
    /\ approved' = [approved EXCEPT ![c.to] = {}]
    /\ CommandsCheckEpoch => c.epoch >= nodeEpoch[c.to]
    /\ nodeEpoch' = IF c.epoch > nodeEpoch[c.to] THEN [nodeEpoch EXCEPT ![c.to] = c.epoch] ELSE nodeEpoch
    /\ CASE c.kind = "promote" ->
            /\ role[c.to] = "standby"
            /\ role' = [role EXCEPT ![c.to] = "primary"]
            /\ upstream' = [upstream EXCEPT ![c.to] = c.to]
            /\ syncConf' = [syncConf EXCEPT ![c.to] = FALSE]
            /\ UNCHANGED <<wal, pending>>
         [] c.kind = "start" ->
            \* Postgres starts with the settings it had: syncConf is unchanged.
            /\ role[c.to] = "stopped"
            /\ role' = [role EXCEPT ![c.to] = "primary"]
            /\ upstream' = [upstream EXCEPT ![c.to] = c.to]
            /\ UNCHANGED <<syncConf, wal, pending>>
         [] c.kind = "rebuild" ->
            /\ c.to # c.src /\ role[c.src] = "primary" /\ linkUp
            /\ role' = [role EXCEPT ![c.to] = "standby"]
            /\ upstream' = [upstream EXCEPT ![c.to] = c.src]
            /\ wal' = [wal EXCEPT ![c.to] = wal[c.src]]
            /\ syncConf' = [syncConf EXCEPT ![c.to] = FALSE]
            /\ pending' = {x \in pending : x[1] # c.to}
    /\ UNCHANGED <<reg, acked, used, linkUp, agent, mark, cmds, takeovers>>

\* A primary that learns it no longer is one stops (it may never learn).
Fence(n) ==
    /\ role[n] = "primary" /\ reg.primary # n
    /\ role' = [role EXCEPT ![n] = "stopped"]
    /\ pending' = {x \in pending : x[1] # n}
    /\ agent' = [agent EXCEPT ![n] = "idle"]
    /\ UNCHANGED <<reg, upstream, syncConf, wal, acked, used, linkUp, mark, cmds, approved, nodeEpoch, takeovers>>

\* A primary cut off from the majority stops too (ADR 0033, section 4): any time.
SelfFence(n) ==
    /\ role[n] = "primary"
    /\ role' = [role EXCEPT ![n] = "stopped"]
    /\ pending' = {x \in pending : x[1] # n}
    /\ agent' = [agent EXCEPT ![n] = "idle"]
    /\ UNCHANGED <<reg, upstream, syncConf, wal, acked, used, linkUp, mark, cmds, approved, nodeEpoch, takeovers>>

-----------------------------------------------------------------------------

Next ==
    \/ \E n \in Nodes, w \in Writes : Write(n, w) \/ Ack(n, w)
    \/ \E n \in Nodes :
        \/ Replicate(n) \/ AskAlone(n) \/ GoAsync(n) \/ SyncAgain(n) \/ RecordSync(n)
        \/ AgentRestart(n) \/ Reconcile(n)
        \/ Decide(n) \/ SendStart(n) \/ SendRebuild(n) \/ Fence(n) \/ SelfFence(n)
    \/ \E c \in cmds : Check(c) \/ Act(c)
    \/ LinkDown \/ LinkUp

Spec == Init /\ [][Next]_vars

\* The property: every acknowledged write is on the node the register names as the primary,
\* so a takeover never loses one.
NoLostAck == \A w \in acked : Has(reg.primary, w)

\* The two nodes can change places, and so can the writes: nothing above tells one from another but
\* by equality. States that differ only by that are one to TLC, which leaves the property as it is.
Symmetric == Permutations(Nodes) \cup Permutations(Writes)

=============================================================================
