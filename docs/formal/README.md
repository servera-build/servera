# Formal models

TLA+ models of the protocols where a mistake would lose data and tests would rarely catch it: the
order of events matters, and the wrong order is rare. TLC, the model checker, tries every order
within the model's bounds.

| Model | What it checks | Decision |
| --- | --- | --- |
| [`Takeover.tla`](Takeover.tla) | An automatic takeover never loses an acknowledged write | [ADR 0033](../adr/0033-automatic-takeover.md) |
| [`Register.tla`](Register.tla) | The majority register (CASPaxos) is linearizable | [ADR 0033](../adr/0033-automatic-takeover.md) |

Each design has a configuration that must hold, and flawed variants that must be caught, so a
model that stopped checking anything does not pass unnoticed:

| Configuration | Expected |
| --- | --- |
| `Takeover.cfg` | holds |
| `TakeoverAsyncAlone.cfg`: the primary stops waiting for its standby on its own | a lost write |
| `TakeoverNoCatchUp.cfg`: `sync` recorded before the standby caught up | a lost write |
| `TakeoverStaleCommand.cfg`: an agent carries out a command without its gate | a lost write |
| `TakeoverDeep.cfg`: four writes, three takeovers | holds |
| `Register.cfg` | holds |
| `RegisterAnyValue.cfg`: a proposer takes any promised value, not the newest | a lost change |
| `RegisterDeep.cfg`: four ballots (by hand, it takes a while) | holds |

The two servers, and the writes, are symmetric: TLC takes states that differ only by which is which for
one (`SYMMETRY`), which makes the deep check minutes instead of hours.

```bash
scripts/tla-check.sh            # all of them (CI runs this)
scripts/tla-check.sh Takeover   # one model
```

A model describes the design, not the Go code: the code that implements it
([`internal/takeover`](../../internal/takeover)) is tested against the same properties in a
deterministic simulation with random partitions, pauses, lost, duplicated and late messages, agent
and control-plane restarts, which must also catch the same flawed variants:

```bash
go test ./internal/takeover/                                      # 100 runs
TAKEOVER_SEEDS=5000 go test -run TestSimulatedTakeovers ./internal/takeover/
TAKEOVER_SEED=28 TAKEOVER_TRACE=1 go test -run TestSimulatedTakeovers ./internal/takeover/  # replay one
```
