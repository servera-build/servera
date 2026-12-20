package server

import "testing"

func TestSweepRemovedNodeAlerts(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	kept, err := store.CreateNode(ctx, "kept", []byte("kept-token-hash"), true)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := store.CreateNode(ctx, "gone", []byte("gone-token-hash"), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"node:" + kept.ID.String() + ":offline",
		"node:" + gone.ID.String() + ":lost",
		"node:" + gone.ID.String() + ":disk",
		"platform:backup",
	} {
		if _, err := store.db.Exec(ctx, `INSERT INTO platform_alerts (key,state,message) VALUES ($1,'alerting','x')`, key); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.DeleteNode(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.sweepRemovedNodeAlerts(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := store.db.Query(ctx, `SELECT key FROM platform_alerts ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		left = append(left, k)
	}
	rows.Close()
	want := []string{"node:" + kept.ID.String() + ":offline", "platform:backup"}
	if len(left) != 2 || left[0] != want[0] || left[1] != want[1] {
		t.Errorf("alerts left = %v, want %v (the removed server's gone, the rest kept)", left, want)
	}
}

// A removed server leaves its history behind: a past deployment, where a service last ran, a deleted
// volume. Removing it forgets the server in them instead of failing on a foreign key (migration 64).
func TestRemovedServerKeepsHistory(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	gone, err := store.CreateNode(ctx, "gone", []byte("gone-token-hash"), true)
	if err != nil {
		t.Fatal(err)
	}
	_, workspace, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "x")
	if err != nil {
		t.Fatal(err)
	}
	p, env, err := store.CreateProject(ctx, workspace.ID, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := store.CreateService(ctx, NewService{ProjectID: p.ID, Name: "web", Kind: "app"})
	if err != nil {
		t.Fatal(err)
	}
	d := Deployment{ServiceID: sv.ID, EnvironmentID: env.ID, Trigger: "manual"}
	if err := store.CreateDeployment(ctx, &d); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDeploymentNode(ctx, d.ID, gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(ctx, `UPDATE deployments SET status='removed' WHERE id=$1`, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.SetInstanceNode(ctx, sv.ID, env.ID, gone.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteNode(ctx, gone.ID); err != nil {
		t.Fatalf("remove a server with history: %v", err)
	}
	var node *string
	if err := store.db.QueryRow(ctx, `SELECT node_id::text FROM deployments WHERE id=$1`, d.ID).Scan(&node); err != nil || node != nil {
		t.Errorf("deployment's server %v, %v", node, err)
	}
}
