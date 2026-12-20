package server

import (
	"testing"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/ids"
)

// A database taken over again and again keeps only its latest previous data on each server
// (ADR 0076): the older copies are deleted, and nothing else is touched.
func TestSupersedePreviousDataKeepsTheLatestPerServer(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	_, workspace, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	project, env, err := store.CreateProject(ctx, workspace.ID, "Soak", "")
	if err != nil {
		t.Fatal(err)
	}
	pg, err := store.CreateService(ctx, NewService{ProjectID: project.ID, Name: "postgres", Kind: "database", Template: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := store.CreateNode(ctx, "a", []byte("a-token-hash"), true)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateNode(ctx, "b", []byte("b-token-hash"), true)
	if err != nil {
		t.Fatal(err)
	}

	detached := func(name string, node uuid.UUID) uuid.UUID {
		t.Helper()
		id := ids.New()
		if _, err := store.db.Exec(ctx, `INSERT INTO volumes (id, project_id, environment_id, service_id, name, mount_path, node_id)
			VALUES ($1, $2, $3, NULL, $4, '/var/lib/postgresql', $5)`, id, project.ID, env.ID, name, node); err != nil {
			t.Fatal(err)
		}
		return id
	}
	oldest := detached("postgres-previous-20261215-2303", a.ID)
	middle := detached("postgres-previous-20261216-0015", a.ID)
	newest := detached("postgres-previous-20261216-2240", a.ID)
	onB := detached("postgres-previous-20261215-2348", b.ID)
	other := detached("redis-previous-20261201-1000", a.ID)
	// The database's own volume, whatever its name, is never previous data.
	own, err := store.CreateVolume(ctx, project.ID, env.ID, pg.ID, "postgres-previous-20261101-0900", "/var/lib/postgresql")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetVolumeNode(ctx, own.ID, a.ID); err != nil {
		t.Fatal(err)
	}

	n, err := store.SupersedePreviousData(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("deleted %d copies, want the 2 older ones on a", n)
	}
	deleted := func(id uuid.UUID) bool {
		t.Helper()
		var gone bool
		if err := store.db.QueryRow(ctx, `SELECT deleted_at IS NOT NULL FROM volumes WHERE id = $1`, id).Scan(&gone); err != nil {
			t.Fatal(err)
		}
		return gone
	}
	for name, c := range map[string]struct {
		id   uuid.UUID
		gone bool
	}{
		"oldest on a": {oldest, true}, "middle on a": {middle, true}, "newest on a": {newest, false},
		"the only one on b": {onB, false}, "another database's": {other, false}, "the database's own volume": {own.ID, false},
	} {
		if got := deleted(c.id); got != c.gone {
			t.Errorf("%s: deleted = %v, want %v", name, got, c.gone)
		}
	}

	// Once is enough: a second pass finds nothing to do.
	if n, err := store.SupersedePreviousData(ctx); err != nil || n != 0 {
		t.Fatalf("second pass deleted %d (err %v), want 0", n, err)
	}
}
