package agent

import (
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"

	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/takeover"
)

func testTakeoverSvc(t *testing.T, dir string) *takeoverSvc {
	a := &Agent{cfg: Config{DataDir: dir}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s, err := newTakeoverSvc(a)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A fenced database stays held, and a workload deployed for an older epoch is held, across agent
// restarts (ADR 0033): the agent may start again while the control plane is out of reach.
func TestTakeoverHoldSurvivesRestarts(t *testing.T) {
	dir := t.TempDir()
	s := testTakeoverSvc(t, dir)
	w := protocol.Workload{Name: "srv-db-1", TakeoverKey: "svc/env/1", TakeoverEpoch: 2}
	if s.Hold(w) {
		t.Fatal("held without a reason")
	}
	if s.Hold(protocol.Workload{Name: "app"}) {
		t.Fatal("held a workload without takeover")
	}
	if err := s.setFenced("svc/env/1", true); err != nil {
		t.Fatal(err)
	}
	if err := s.gate("svc/env/1").Admit(takeover.Command{Kind: "promote", Epoch: 3}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}

	s = testTakeoverSvc(t, dir) // the agent restarts
	if !s.Hold(w) {
		t.Fatal("a fenced database is started again after a restart")
	}
	_ = s.setFenced("svc/env/1", false)
	if !s.Hold(w) {
		t.Fatal("a workload of epoch 2 runs on a node that knows epoch 3")
	}
	w.TakeoverEpoch = 3
	if s.Hold(w) {
		t.Fatal("the current epoch is held")
	}
	if err := s.Forget("svc/env/1"); err != nil {
		t.Fatal(err)
	}
	w.TakeoverEpoch = 1
	if s.Hold(w) {
		t.Fatal("a forgotten register still holds")
	}
}

// The guards of several databases stop them, and start them again, at the same moment: when their server is
// cut off or comes back. Each is written down, or a guard goes on believing that its database is stopped, and
// no voter hears of it again.
func TestTakeoverFencesAtOnce(t *testing.T) {
	dir := t.TempDir()
	s := testTakeoverSvc(t, dir)
	keys := []string{"a/env/1", "b/env/1", "c/env/1", "d/env/1"}
	for round := range 50 {
		on := round%2 == 0
		var wg sync.WaitGroup
		for _, k := range keys {
			wg.Go(func() {
				if err := s.setFenced(k, on); err != nil {
					t.Errorf("round %d, %s: %v", round, k, err)
				}
			})
		}
		wg.Wait()
		again := testTakeoverSvc(t, dir) // as an agent that starts now reads it
		for _, k := range keys {
			if s.isFenced(k) != on || again.isFenced(k) != on {
				t.Fatalf("round %d, %s: %v in memory, %v on disk, want %v", round, k, s.isFenced(k), again.isFenced(k), on)
			}
		}
	}
	// What cannot be written down as free stays stopped, and its guard tries again.
	if err := s.setFenced("a/env/1", true); err != nil {
		t.Fatal(err)
	}
	s.dir = filepath.Join(dir, "gone")
	if err := s.setFenced("a/env/1", false); err == nil || !s.isFenced("a/env/1") {
		t.Errorf("free without being written down: %v", err)
	}
}

func TestTakeoverManages(t *testing.T) {
	s := testTakeoverSvc(t, t.TempDir())
	s.cfg = &protocol.Takeover{Self: "n1", Registers: []protocol.TakeoverRegister{{Key: "k", Container: "srv-db-1"}, {Key: "k2"}}}
	if !s.Manages("srv-db-1") || s.Manages("srv-other") || s.Manages("") {
		t.Fatal("manages")
	}
}
