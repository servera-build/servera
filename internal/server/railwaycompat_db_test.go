package server

import (
	"log/slog"
	"slices"
	"testing"
)

// A new project's services get no RAILWAY_* variables and no .railway.internal names; with
// Railway's names, which only the importer gives, they get both, with the same values as the SERVERA_* ones (ADR 0068).
func TestRailwayCompat(t *testing.T) {
	t.Parallel()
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
	api, err := store.CreateService(ctx, NewService{ProjectID: p.ID, Name: "api", Kind: "app"})
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: store, log: slog.New(slog.DiscardHandler)}
	srv.deployer = &deployer{srv: srv, wake: make(chan struct{}, 1)}
	srv.hub = newHub(srv)

	if p.RailwayCompat {
		t.Fatal("a new project has Railway compatibility on")
	}
	vars, _, err := srv.ResolvedEnv(ctx, p.ID, env.ID, api.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k := range vars {
		if len(k) > 8 && k[:8] == "RAILWAY_" {
			t.Errorf("a new project's service has %s", k)
		}
	}
	if vars["SERVERA_SERVICE_NAME"] != "api" {
		t.Errorf("SERVERA_SERVICE_NAME = %q", vars["SERVERA_SERVICE_NAME"])
	}
	if got := serviceAliases("api", nil, false); slices.Contains(got, "api.railway.internal") {
		t.Errorf("names without compatibility: %v", got)
	}
	snap, err := srv.loadClusterSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.railway[p.ID] {
		t.Error("the planner sees compatibility on")
	}

	if err := store.SetProjectRailwayCompat(ctx, p.ID, true); err != nil {
		t.Fatal(err)
	}
	if p, _ = store.GetProject(ctx, p.ID); !p.RailwayCompat {
		t.Fatal("compatibility did not turn on")
	}
	vars, _, err = srv.ResolvedEnv(ctx, p.ID, env.ID, api.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if vars["RAILWAY_SERVICE_NAME"] != "api" || vars["RAILWAY_PROJECT_ID"] != vars["SERVERA_PROJECT_ID"] ||
		vars["RAILWAY_PRIVATE_DOMAIN"] != "api.railway.internal" {
		t.Errorf("with compatibility: %v", vars)
	}
	if got := serviceAliases("api", []string{"old-name"}, true); !slices.Equal(got, []string{
		"api", "api.servera.internal", "api.railway.internal", "old-name", "old-name.servera.internal", "old-name.railway.internal",
	}) {
		t.Errorf("names with compatibility: %v", got)
	}
	if snap, err = srv.loadClusterSnapshot(ctx); err != nil || !snap.railway[p.ID] {
		t.Errorf("the planner does not see compatibility on: %v", err)
	}

	// The importer marks the project it makes.
	res, err := srv.applyImport(ctx, workspace.ID, &ImportPlan{Source: sourceRailway, ProjectName: "Moved", Environments: []*ImportEnvPlan{{Name: "production"}}})
	if err != nil {
		t.Fatal(err)
	}
	if moved, _ := store.GetProject(ctx, res.Project.ID); !moved.RailwayCompat {
		t.Error("an imported project has no Railway names")
	}
}
