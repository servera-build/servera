package server

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/protocol"
)

// A service that its Compose file gives no address, or one on its own server only, stays inside its project, although it answers HTTP; so does
// its copy in a new environment.
func TestUnpublishedServiceStaysPrivate(t *testing.T) {
	t.Parallel()
	f := newKeptFixture(t)
	ctx := t.Context()
	f.s.cfg.BaseDomain = "apps.example.com"
	f.s.registry = newRegistryClient(&http.Client{Transport: noNetwork{}})
	rec := f.ask(t, http.MethodPost, "/projects/"+f.project.ID.String()+"/compose",
		`{"content":"services:\n  web:\n    image: nginx:1.29\n    ports: [\"8080:80\"]\n  browser:\n    image: ghcr.io/browserless/chromium:latest\n    expose: [\"3000\"]\n  admin:\n    image: adminer:5\n    ports: [\"127.0.0.1:8081:8080\"]\n"}`)
	if rec.Code/100 != 2 {
		t.Fatalf("import: %d %s", rec.Code, rec.Body)
	}
	staging, err := f.store.CreateEnvironment(ctx, f.project.ID, "Staging", &f.env.ID)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := f.store.CreateEnvironment(ctx, f.project.ID, "Empty", nil)
	if err != nil {
		t.Fatal(err)
	}
	answeringAgent(t, f.s.hub, *f.deployment.NodeID, nil, func(string) (any, error) { return protocol.InvokeResult{Status: 200}, nil })
	services, err := f.store.ListServices(ctx, f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, sv := range services {
		if sv.Slug != "web" && sv.Slug != "browser" && sv.Slug != "admin" {
			continue
		}
		seen++
		for _, env := range []uuid.UUID{f.env.ID, staging.ID, empty.ID} {
			dep := Deployment{ServiceID: sv.ID, EnvironmentID: env, NodeID: f.deployment.NodeID, Trigger: "manual"}
			if err := f.store.CreateDeployment(ctx, &dep); err != nil {
				t.Fatal(err)
			}
			f.exec(t, `UPDATE deployments SET status='active', live_at=now() WHERE id=$1`, dep.ID)
			f.s.autoDomain(ctx, dep)
			ds, err := f.store.ListDomains(ctx, sv.ID, env)
			if want := map[string]int{"web": 1}[sv.Slug]; err != nil || len(ds) != want {
				t.Errorf("%s in %s has %d domains, want %d (%v)", sv.Slug, env, len(ds), want, err)
			}
		}
	}
	if seen != 3 {
		t.Fatalf("%d of the file's services", seen)
	}
}

// Addresses an earlier version opened for services that came with a file are listed until a person decides;
// the ones people made by hand are not, nor are the ones a file asked for.
func TestUnaskedAddresses(t *testing.T) {
	t.Parallel()
	f := newKeptFixture(t)
	ctx := t.Context()
	raw, err := os.ReadFile("../db/migrations/00083_private_services.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, _ := strings.Cut(string(raw), "-- +goose Down")
	f.exec(t, down)
	made := map[string]Domain{}
	for name, how := range map[string][2]bool{"helper": {false, true}, "published": {false, false}, "byhand": {true, true}} {
		id := uuid.New()
		f.exec(t, `INSERT INTO services (id,project_id,name,slug,kind) VALUES ($1,$2,$3,$3,'app')`, id, f.project.ID, name)
		f.exec(t, `INSERT INTO service_instances (id,service_id,environment_id) VALUES ($1,$2,$3)`, uuid.New(), id, f.env.ID)
		domain := uuid.New()
		f.exec(t, `INSERT INTO domains (id,service_id,environment_id,hostname,kind,status) VALUES ($1,$2,$3,$4,'generated','active')`, domain, id, f.env.ID, name+".apps.example.com")
		if how[0] {
			f.exec(t, `INSERT INTO audit_log (id,action,target_kind,target_id) VALUES ($1,'service.create','service',$2)`, uuid.New(), id)
		}
		if how[1] {
			f.exec(t, `INSERT INTO audit_log (id,action,target_kind,target_id,data) VALUES ($1,'domain.create','domain',$2,'{"automatic":"true"}')`, uuid.New(), domain)
		}
		made[name] = Domain{ID: domain, ServiceID: id}
	}
	f.exec(t, up)
	for name, d := range made {
		got, err := f.store.GetDomain(ctx, d.ID)
		if err != nil || got.Unasked != (name == "helper") {
			t.Errorf("%s: unasked %v (%v)", name, got.Unasked, err)
		}
		var auto bool
		f.one(t, &auto, `SELECT auto_domain FROM service_instances WHERE service_id=$1`, d.ServiceID)
		if auto != (name == "byhand") {
			t.Errorf("%s: auto_domain %v", name, auto)
		}
	}
	helper, _ := f.store.GetDomain(ctx, made["helper"].ID)
	if got := serviceAttention(attentionInput{service: Service{Kind: "app"}, uploaded: true, domains: []Domain{helper}}); len(got) != 1 || got[0].Kind != "open" || got[0].Target != helper.Hostname || got[0].Idea {
		t.Errorf("attention: %+v", got)
	}
	for _, body := range []string{`{"keep":true}`, `{"protected":true}`} {
		f.exec(t, `UPDATE domains SET unasked=true WHERE id=$1`, helper.ID)
		if rec := f.ask(t, http.MethodPatch, "/domains/"+helper.ID.String(), body); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "unasked") {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
		if got, err := f.store.GetDomain(ctx, helper.ID); err != nil || got.Unasked || got.Protected != strings.Contains(body, "protected") {
			t.Errorf("after %s: %+v (%v)", body, got, err)
		}
	}
}
