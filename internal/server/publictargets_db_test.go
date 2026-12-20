package server

import (
	"fmt"
	"log/slog"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// Other nodes' edges reach a node's replicas of a service with a domain for as long as they run:
// a replaced deployment's through its overlap, a deploying one's before it is routed to. Closing the
// door when the routes change, before every edge has switched, dropped requests in a rollout (#149).
func TestPublicTargetsOutliveTheRoute(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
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
	a, _ := store.CreateNode(ctx, "a", hashToken("a"), true)
	b, _ := store.CreateNode(ctx, "b", hashToken("b"), true)
	idx := map[uuid.UUID]int{}
	for i, n := range []uuid.UUID{a.ID, b.ID} {
		key := fmt.Sprintf("%043d=", i) // distinct 44-character keys
		if idx[n], err = store.SetNodeMesh(ctx, n, key, ""); err != nil {
			t.Fatal(err)
		}
	}
	port := 8080
	if _, err := store.CreateDomain(ctx, sv.ID, env.ID, "shop.example.com", "generated", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateDomain(ctx, sv.ID, env.ID, "admin.example.com", "custom", &port); err != nil {
		t.Fatal(err)
	}
	deploy := func(status string, replicaNodes []uuid.UUID) Deployment {
		cfg := model.ServiceConfig{}
		cfg.Networking.Port = 80
		cfg.Deploy.Replicas = 2
		d := Deployment{ServiceID: sv.ID, EnvironmentID: env.ID, Trigger: "manual", Config: cfg}
		if err := store.CreateDeployment(ctx, &d); err != nil {
			t.Fatal(err)
		}
		if err := store.SetDeploymentNode(ctx, d.ID, a.ID); err != nil {
			t.Fatal(err)
		}
		if replicaNodes != nil {
			if err := store.SetDeploymentReplicaNodes(ctx, d.ID, replicaNodes); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := store.db.Exec(ctx, `UPDATE deployments SET status=$2, image='web:1', finished_at=now() WHERE id=$1`, d.ID, status); err != nil {
			t.Fatal(err)
		}
		return d
	}
	// The previous deployment, spread over both nodes, serves out its overlap; the live one runs on
	// node a alone (node b was drained); the next one is starting on both.
	old := deploy("removed", []uuid.UUID{a.ID, b.ID})
	deploy("active", nil)
	next := deploy("deploying", []uuid.UUID{a.ID, b.ID})

	s := &Server{store: store, log: slog.New(slog.DiscardHandler)}
	s.hub = newHub(s)
	ip := func(host int) string { return fmt.Sprintf("10.%d.0.%d", 128+idx[b.ID], host) }
	s.hub.status[a.ID] = protocol.NodeStatus{} // reported: its replicas are its own business here
	s.hub.status[b.ID] = protocol.NodeStatus{Workloads: []protocol.WorkloadStatus{
		{Name: "web-old-1", DeploymentID: old.ID.String(), State: protocol.StateHealthy, IP: ip(2)},
		{Name: "web-next-1", DeploymentID: next.ID.String(), State: protocol.StateStarting, IP: ip(3)},
	}}
	ds, err := s.desiredState(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ds.Mesh == nil {
		t.Fatal("no mesh")
	}
	for _, want := range []string{ip(2) + ":80", ip(2) + ":8080", ip(3) + ":80", ip(3) + ":8080"} {
		if !slices.Contains(ds.Mesh.PublicTargets, want) {
			t.Errorf("public targets %v lack %s", ds.Mesh.PublicTargets, want)
		}
	}
	// Node b serves no route itself: the edges of other nodes send to these addresses.
	for _, r := range ds.Routes {
		if r.Host == "shop.example.com" && slices.Contains(r.Upstreams, ip(2)+":80") {
			t.Errorf("node b routes to the replaced deployment: %v", r.Upstreams)
		}
	}
}
