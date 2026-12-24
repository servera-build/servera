package server

import (
	"encoding/json"
	"testing"

	"github.com/servera-build/servera/internal/protocol"
)

// A backup restored where it was taken brings its accounts back; one restored into another
// environment (a preview started from it) must leave that database's own password alone.
func TestRestoreIntoAnotherEnvironmentKeepsItsAccounts(t *testing.T) {
	t.Parallel()
	f := newKeptFixture(t)
	ctx := t.Context()
	f.exec(t, `UPDATE services SET template='mongo' WHERE id=$1`, f.service.ID)
	other, err := f.store.CreateEnvironment(ctx, f.project.ID, "staging", &f.env.ID)
	if err != nil {
		t.Fatal(err)
	}
	sv, err := f.store.GetService(ctx, f.service.ID)
	if err != nil {
		t.Fatal(err)
	}
	asked := make(chan protocol.RestoreRequest, 1)
	fakeAgent(t, f.s, *f.deployment.NodeID, func(kind string, payload json.RawMessage) (any, error) {
		if kind == protocol.RequestRestore {
			var req protocol.RestoreRequest
			err := json.Unmarshal(payload, &req)
			asked <- req
			return nil, err
		}
		return nil, nil
	})
	for _, from := range []Environment{f.env, other} {
		b, err := f.store.CreateBackup(ctx, sv.ID, from.ID, "logical", "manual")
		if err != nil {
			t.Fatal(err)
		}
		if err := f.s.restoreInto(ctx, b, sv, f.env.ID); err != nil {
			t.Fatalf("a backup of %s: %v", from.Name, err)
		}
		if req := <-asked; req.KeepAccounts != (from.ID != f.env.ID) {
			t.Errorf("a backup of %s into %s: keepAccounts = %v", from.Name, f.env.Name, req.KeepAccounts)
		}
	}
}
