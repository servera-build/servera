package server

import (
	"fmt"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/servera-build/servera/internal/protocol"
)

// A node reports on the deployments placed on it, and only those (ADR 0072).
func TestNodeReportsOnlyItsOwn(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	_, workspace, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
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
	other, err := store.CreateService(ctx, NewService{ProjectID: p.ID, Name: "api", Kind: "app"})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := store.CreateNode(ctx, "a", hashToken("a"), true)
	b, _ := store.CreateNode(ctx, "b", hashToken("b"), true)
	c, _ := store.CreateNode(ctx, "c", hashToken("c"), true)
	d := Deployment{ServiceID: sv.ID, EnvironmentID: env.ID, Trigger: "manual"}
	if err := store.CreateDeployment(ctx, &d); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDeploymentNode(ctx, d.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDeploymentReplicaNodes(ctx, d.ID, []uuid.UUID{a.ID, b.ID}); err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: store, log: slog.New(slog.DiscardHandler)}
	ws := []protocol.WorkloadStatus{{Name: "w", DeploymentID: d.ID.String(), State: protocol.StateExited, IP: "10.0.0.9"},
		{Name: "x", DeploymentID: uuid.NewString()}, {Name: "y", DeploymentID: "not-an-id"}}
	for node, want := range map[uuid.UUID]int{a.ID: 1, b.ID: 1, c.ID: 0} {
		if got := srv.ownWorkloads(ctx, node, ws, nil); len(got) != want {
			t.Errorf("node %v kept %d workloads, want %d", node, len(got), want)
		}
	}
	// A line says it belongs to another service: it lands in its deployment's own.
	// A node that already ran a deployment goes on reporting it while it stops there.
	if got := srv.ownWorkloads(ctx, c.ID, ws, map[string]bool{d.ID.String(): true}); len(got) != 1 {
		t.Errorf("a node that ran the deployment: %d", len(got))
	}
	lines := srv.ownLogs(ctx, b.ID, []protocol.ShippedLog{
		{DeploymentID: d.ID.String(), ServiceID: other.ID.String(), EnvironmentID: uuid.NewString(), Line: "hi"},
		{DeploymentID: uuid.NewString(), ServiceID: other.ID.String(), Line: "not mine"},
	}, nil)
	if len(lines) != 1 || lines[0].ServiceID != sv.ID.String() || lines[0].EnvironmentID != env.ID.String() {
		t.Fatalf("logs: %+v", lines)
	}
	if got := srv.ownLogs(ctx, c.ID, []protocol.ShippedLog{{DeploymentID: d.ID.String(), Line: "x"}}, nil); len(got) != 0 {
		t.Fatalf("a node wrote logs for a deployment it does not run: %+v", got)
	}
}

func TestValidMeshKey(t *testing.T) {
	key := "YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXphYmNkZWY=" // 32 bytes
	for _, c := range []struct {
		key, endpoint string
		ok            bool
	}{
		{key, "", true}, {key, "203.0.113.5:51820", true}, {key, "[2001:db8::1]:51820", true}, {key, "node.example.com:51820", true},
		{"short", "", false}, {key + "\nPostUp = id", "", false}, {key, "203.0.113.5", false}, {key, "203.0.113.5:0", false},
		{key, "a b:51820", false},
	} {
		if got := validMeshKey(c.key, c.endpoint); got != c.ok {
			t.Errorf("%q %q: %v", c.key, c.endpoint, got)
		}
	}
}

func TestOwnAddresses(t *testing.T) {
	ws := []protocol.WorkloadStatus{{IP: "10.130.4.2"}, {IP: "10.129.0.9"}, {IP: "10.200.1.5"}, {IP: "172.18.0.3"}, {IP: "nonsense"}}
	ownAddresses(ws, 2)
	got := []string{}
	for _, w := range ws {
		got = append(got, w.IP)
	}
	// Its own range and Docker's pool stay; node 1's range and nonsense go.
	if want := []string{"10.130.4.2", "", "10.200.1.5", "172.18.0.3", ""}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%v, want %v", got, want)
	}
}
