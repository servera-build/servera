package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/model"
)

// Over the API: what a person leaves out is neither made nor part of the move, and importing the
// same project again says that its domains are here already.
func TestImportRailwayWithout(t *testing.T) {
	fakeRailway(t, `{"id":"p","name":"Shop","environments":{"edges":[{"node":{"id":"e","name":"production"}}]},
		"services":{"edges":[{"node":{"id":"web","name":"web"}},{"node":{"id":"old","name":"old"}},{"node":{"id":"db","name":"Postgres"}}]}}`,
		map[string]string{"e": `{"services":{
			"web":{"source":{"image":"acme/web:1"},"networking":{"customDomains":{"shop.example.test":{},"www.example.test":{}}}},
			"old":{"source":{"image":"acme/old:1"},"networking":{"customDomains":{"old.example.test":{}}}},
			"db":{"source":{"image":"postgres:16"}}}}`})
	store := newTestStore(t)
	ctx := t.Context()
	owner, _, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	token, hash := newToken(tokenPrefix)
	if _, err := store.CreateAPIToken(ctx, owner.ID, "test", hash, token[:8]); err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: store, log: slog.New(slog.DiscardHandler)}
	srv.deployer = &deployer{srv: srv, wake: make(chan struct{}, 1)}
	srv.hub = newHub(srv)
	mux := srv.routes()
	call := func(path, body string, into any) int {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return rec.Code
	}

	var refused map[string]any
	if code := call("/import/railway", `{"token":"t","projectId":"p","deploy":false,"withoutServices":["web","old","db"]}`, &refused); code != http.StatusUnprocessableEntity {
		t.Fatalf("an import of nothing: %d %v", code, refused)
	}
	var res ImportResult
	if code := call("/import/railway", `{"token":"t","projectId":"p","deploy":false,"withoutServices":["old"],"withoutDomains":["www.example.test"]}`, &res); code != http.StatusCreated {
		t.Fatalf("import: %d", code)
	}
	services, err := store.ListServices(ctx, res.Project.ID)
	if err != nil {
		t.Fatal(err)
	}
	var made []string
	for _, sv := range services {
		made = append(made, sv.Name)
	}
	hosts, err := store.DomainHostnames(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Sort(made); !slices.Equal(made, []string{"Postgres", "web"}) || !slices.Equal(hosts, []string{"shop.example.test"}) {
		t.Errorf("made %v with the domains %v", made, hosts)
	}
	m, err := store.ProjectMigration(ctx, res.Project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(m.Environments[0].Services); n != 2 {
		t.Errorf("the move has %d services", n)
	}

	var plan ImportPlan
	if code := call("/import/railway/plan", `{"token":"t","projectId":"p"}`, &plan); code != http.StatusOK {
		t.Fatalf("plan: %d", code)
	}
	var taken []string
	for _, d := range plan.Domains {
		if d.Taken {
			taken = append(taken, d.Hostname)
		}
	}
	if len(plan.Domains) != 3 || !slices.Equal(taken, []string{"shop.example.test"}) {
		t.Errorf("%d domains, taken %v", len(plan.Domains), taken)
	}
}

// A custom domain that Railway's answer names passes the same checks as one added by hand: the names
// Servera hands out, its own and what is no hostname stay behind, and the plan says why.
func TestImportRailwayRefusesDomains(t *testing.T) {
	fakeRailway(t, `{"id":"p","name":"Shop","environments":{"edges":[{"node":{"id":"e","name":"production"}}]},
		"services":{"edges":[{"node":{"id":"web","name":"web"}}]}}`,
		map[string]string{"e": `{"services":{"web":{"source":{"image":"acme/web:1"},"networking":{"customDomains":{
			"Shop.Example.test":{},"*.shop.example.test":{},
			"other.apps.test":{},"*.apps.test":{},"OLD.apps.test.":{},"s3.apps.test":{},
			"panel.test":{},"*.test":{},"not a name":{}}}}}}`})
	store := newTestStore(t)
	ctx := t.Context()
	owner, ws, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: store, log: slog.New(slog.DiscardHandler)}
	srv.domainSnap.Store(&domainNames{Panel: "panel.test", Base: "apps.test"})
	srv.deployer = &deployer{srv: srv, wake: make(chan struct{}, 1)}
	srv.hub = newHub(srv)
	mux := srv.routes()
	run := func(token, path string, into any) {
		t.Helper()
		body := `{"token":"t","projectId":"p","deploy":false,"workspaceId":"` + ws.ID.String() + `"}`
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code/100 != 2 || json.Unmarshal(rec.Body.Bytes(), into) != nil {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	tokenFor := func(user uuid.UUID) string {
		t.Helper()
		token, hash := newToken(tokenPrefix)
		if _, err := store.CreateAPIToken(ctx, user, "test", hash, token[:8]); err != nil {
			t.Fatal(err)
		}
		return token
	}
	member := ids.New()
	if _, err := store.db.Exec(ctx, `INSERT INTO users (id,email,name,password_hash) VALUES ($1,'member@example.com','Member','unused')`, member); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(ctx, `INSERT INTO workspace_members (workspace_id,user_id,role) VALUES ($1,$2,'member')`, ws.ID, member); err != nil {
		t.Fatal(err)
	}

	own := []string{"*.shop.example.test", "shop.example.test"}
	var plan ImportPlan
	run(tokenFor(member), "/import/railway/plan", &plan)
	sp := plan.Environments[0].Services[0]
	if got := slices.Sorted(slices.Values(sp.CustomDomains)); !slices.Equal(got, own) {
		t.Errorf("a member's plan has %v, want %v", got, own)
	}
	if n := len(slices.DeleteFunc(slices.Clone(sp.Warnings), func(w string) bool { return !strings.Contains(w, "does not come over") })); n != 7 {
		t.Errorf("%d refused domains are explained, want 7: %v", n, sp.Warnings)
	}
	var res ImportResult
	run(tokenFor(member), "/import/railway", &res)
	hosts, err := store.DomainHostnames(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Sort(hosts); !slices.Equal(hosts, own) {
		t.Errorf("a member's import stored %v, want %v", hosts, own)
	}

	// The administrator may choose a name under the apps domain, but none of Servera's own.
	run(tokenFor(owner.ID), "/import/railway/plan", &plan)
	want := []string{"*.apps.test", "*.shop.example.test", "old.apps.test", "other.apps.test", "shop.example.test"}
	if got := slices.Sorted(slices.Values(plan.Environments[0].Services[0].CustomDomains)); !slices.Equal(got, want) {
		t.Errorf("the administrator's plan has %v, want %v", got, want)
	}
}

// A volume that came with an import is backed up daily, as one added by hand is (ADR 0035).
func TestImportBacksUpVolumes(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	ctx := t.Context()
	_, ws, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: store, log: slog.New(slog.DiscardHandler)}
	srv.hub = newHub(srv)
	image := model.ServiceConfig{Source: model.SourceConfig{Type: model.SourceImage, Image: "nginx:1.29"}}
	for _, source := range []string{sourceRailway, sourceDokploy} {
		res, err := srv.applyImport(ctx, ws.ID, &ImportPlan{Source: source, ProjectName: source, Environments: []*ImportEnvPlan{{Name: "production", Services: []ImportServicePlan{
			{SourceID: "a", Name: "files", Kind: "app", Config: image, VolumeMount: "/data"},
			{SourceID: "b", Name: "plain", Kind: "app", Config: image},
		}}}})
		if err != nil {
			t.Fatal(err)
		}
		for id, want := range map[string]string{"a": volumeBackupSchedule, "b": ""} {
			inst, err := store.GetInstance(ctx, res.services[id].ID, res.Environment.ID)
			if err != nil || inst.Config.Backup.Schedule != want {
				t.Errorf("%s: %s is backed up at %q, want %q (%v)", source, id, inst.Config.Backup.Schedule, want, err)
			}
		}
	}
}
