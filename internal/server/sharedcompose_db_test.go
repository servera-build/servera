package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/compose"
)

const sharingFile = `services:
  backup: {image: "nginx:1.29", volumes: ["uploads:/up:ro"]}
  web: {image: "nginx:1.29", volumes: ["uploads:/srv/uploads", "cache:/cache"]}
  worker: {image: "nginx:1.29", volumes: ["uploads:/data"]}
volumes: {uploads: , cache: }
`

// oneVolume fails unless backup, web and worker mount one volume of web's in an environment, and every
// deployment there is came after they were given it.
func (f *planFixture) oneVolume(t *testing.T, env uuid.UUID, services []Service, deployed int) {
	t.Helper()
	var shared []Volume
	for _, sv := range services {
		vols, err := f.store.ServiceVolumes(t.Context(), sv.ID, env)
		if err != nil {
			t.Fatal(err)
		}
		at := map[string]string{"backup": "/up", "web": "/srv/uploads", "worker": "/data"}[sv.Slug]
		i := slices.IndexFunc(vols, func(v Volume) bool { return v.MountPath == at })
		if want := map[string]int{"backup": 1, "web": 2, "worker": 1}[sv.Slug]; i < 0 || len(vols) != want {
			t.Fatalf("%s mounts %+v", sv.Slug, vols)
		}
		if vols[i].ownedBy(sv.ID) != (sv.Slug == "web") {
			t.Errorf("%s: the volume belongs to web, which writes to it: %+v", sv.Slug, vols[i])
		}
		shared = append(shared, vols[i])
	}
	if len(shared) != 3 || shared[0].ID != shared[1].ID || shared[0].ID != shared[2].ID {
		t.Fatalf("not one volume: %+v", shared)
	}
	if n := f.count(t, `SELECT count(*) FROM deployments WHERE environment_id=$1`, env); n != deployed {
		t.Errorf("%d deployments, want %d", n, deployed)
	}
	if n := f.count(t, `SELECT count(*) FROM deployments d, volume_mounts m WHERE d.created_at < m.created_at`); n != 0 {
		t.Errorf("%d deployments were queued before a volume was shared", n)
	}
}

func TestComposeImportSharesAVolume(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t)
	p, env, err := f.store.CreateProject(t.Context(), f.ws, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	staging, err := f.store.CreateEnvironment(t.Context(), p.ID, "staging", &env.ID)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{"content": sharingFile})
	if err != nil {
		t.Fatal(err)
	}
	var made []Service
	if code := f.call(t, f.owner, "/projects/"+p.ID.String()+"/compose", body, "application/json", &made); code != http.StatusCreated || len(made) != 3 {
		t.Fatalf("import: %d %+v", code, made)
	}
	f.oneVolume(t, env.ID, made, 3)
	f.oneVolume(t, staging.ID, made, 3)
}

// An environment that is being made while the file is imported gets the services with what they share.
func TestComposeImportBesideANewEnvironment(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t)
	p, env, err := f.store.CreateProject(t.Context(), f.ws, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{"content": sharingFile})
	if err != nil {
		t.Fatal(err)
	}
	var made []Service
	var staging Environment
	code := make(chan int, 1)
	err = f.store.atomically(t.Context(), func(ctx context.Context) error {
		var err error
		if staging, err = f.store.CreateEnvironment(ctx, p.ID, "staging", &env.ID); err != nil {
			return err
		}
		go func() {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/projects/"+p.ID.String()+"/compose", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+f.owner)
			rec := httptest.NewRecorder()
			f.mux.ServeHTTP(rec, req)
			_ = json.Unmarshal(rec.Body.Bytes(), &made)
			code <- rec.Code
		}()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			var waits bool
			if err := f.store.db.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock')`).Scan(&waits); err != nil || waits {
				return err
			}
		}
		return errors.New("the import does not wait for the environment")
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := <-code; got != http.StatusCreated {
		t.Fatalf("import: %d", got)
	}
	f.oneVolume(t, env.ID, made, 3)
	f.oneVolume(t, staging.ID, made, 3)
}

func TestAFolderSharesAVolume(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t)
	pl := f.plan(t, f.owner, "", packed(t, "shop", map[string]string{"compose.yaml": sharingFile}))
	var made appliedPlan
	if code := f.apply(t, f.owner, pl.ID, applyPlanRequest{}, &made); code != http.StatusCreated {
		t.Fatalf("apply: %d", code)
	}
	f.oneVolume(t, made.Environment.ID, made.Services, 3)
}

// Services without the volume they share would write to their own disk: none is made.
func TestComposeImportThatCannotShareLeavesNothing(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t)
	p, _, err := f.store.CreateProject(t.Context(), f.ws, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	pv := &composePreview{Plan: compose.Plan{Services: []compose.Service{
		{Name: "web", Slug: "web", Image: "nginx:1.29", Volumes: []compose.Volume{{Path: "/srv", Source: "up"}}},
		{Name: "worker", Slug: "worker", Image: "nginx:1.29", Volumes: []compose.Volume{{Path: "/a", Source: "up", SharedWith: "web", OwnerPath: "/srv"}, {Path: "/b", Source: "up", SharedWith: "web", OwnerPath: "/srv"}}},
	}}}
	if _, err := f.s.createPlanned(t.Context(), p, pv, nil, plannedOptions{}); err == nil {
		t.Fatal("a service mounts a volume twice")
	}
	if n := f.count(t, `SELECT count(*) FROM services`) + f.count(t, `SELECT count(*) FROM deployments`); n != 0 {
		t.Errorf("%d services and deployments were left behind", n)
	}
}

// Dokploy's data comes over one service at a time: each keeps a volume of its own, and says so.
func TestDokploySaysWhatIsNotShared(t *testing.T) {
	t.Parallel()
	p := &dkPlanner{s: dokployServer(), slugs: map[string]bool{}}
	warns := func(sp ImportServicePlan) string { return strings.Join(sp.Warnings, "\n") }

	services, notes := p.compose(t.Context(), "c", dkService{Name: "stack", AppName: "stack-1", SourceType: "raw", ComposeFile: sharingFile}, "production", nil)
	if len(services) != 3 {
		t.Fatalf("%+v %v", services, notes)
	}
	for i, at := range []string{"/up", "/srv/uploads", "/data"} {
		sp := services[i]
		if own := sp.VolumeMount == at; !own || strings.Contains(warns(sp), "uploads is shared with web") != (i != 1) || strings.Contains(warns(sp), "read-only") {
			t.Errorf("%s: %s, %q", sp.Name, sp.VolumeMount, sp.Warnings)
		}
	}

	app := func(name, server, mounts string) ImportServicePlan {
		var d dkService
		if err := json.Unmarshal([]byte(`{"name":"`+name+`","serverId":"`+server+`","sourceType":"docker","dockerImage":"nginx","mounts":[`+mounts+`]}`), &d); err != nil {
			t.Fatal(err)
		}
		return p.application(name, d, "production", nil)
	}
	const files, media, socket = `{"type":"volume","volumeName":"files","mountPath":"/files"}`, `{"type":"bind","hostPath":"/srv/media","mountPath":"/media"}`,
		`{"type":"bind","hostPath":"/var/run/docker.sock","mountPath":"/var/run/docker.sock"}`
	if first := app("shop", "", files+","+media+","+socket); strings.Contains(warns(first), "is shared") {
		t.Errorf("the first: %q", first.Warnings)
	}
	second := app("jobs", "", files+","+media+","+socket)
	if said := warns(second); !strings.Contains(said, "files is shared with shop") || !strings.Contains(said, "/srv/media is shared with shop") || strings.Count(said, "is shared") != 2 {
		t.Errorf("the second: %q", second.Warnings)
	}
	if other := app("far", "another-server", files); strings.Contains(warns(other), "is shared") {
		t.Errorf("another server has another volume of that name: %q", other.Warnings)
	}
}
