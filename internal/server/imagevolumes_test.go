package server

import (
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

func TestDataPaths(t *testing.T) {
	for _, c := range []struct{ declared, want []string }{
		{[]string{"/app/data"}, []string{"/app/data"}},
		{[]string{"/data/", "/data/db", "/config", "/database"}, []string{"/config", "/data", "/database"}},
		{[]string{"/tmp", "/var/cache/nginx", "/run/x", "/", "relative", "/a/../b"}, []string{"/b"}},
		{nil, nil},
	} {
		if got := dataPaths(c.declared); !slices.Equal(got, c.want) {
			t.Errorf("%q: got %q, want %q", c.declared, got, c.want)
		}
	}
}

// What an image declares as its data gets a volume with the first deployment. A service that had one
// before keeps what somebody decided, also when that was to delete it.
func TestImageDataIsKept(t *testing.T) {
	t.Parallel()
	f := newKeptFixture(t)
	ctx := t.Context()
	cfg := model.ServiceConfig{}
	cfg.Source.Type, cfg.Source.Image = model.SourceImage, "louislam/uptime-kuma:1"
	kuma, err := f.store.CreateService(ctx, NewService{ProjectID: f.project.ID, Name: "uptime-kuma", Kind: "app", Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	dep := Deployment{ServiceID: kuma.ID, EnvironmentID: f.env.ID, Trigger: "manual", Config: cfg}
	if err := f.store.CreateDeployment(ctx, &dep); err != nil {
		t.Fatal(err)
	}
	keep := func(replicas int, declared ...string) []Volume {
		t.Helper()
		c := cfg.Defaults()
		c.Deploy.Replicas = replicas
		if err := f.s.deployer.keepImageData(ctx, dep, kuma, c, *f.deployment.NodeID, declared); err != nil {
			t.Fatal(err)
		}
		vols, err := f.store.ServiceVolumes(ctx, kuma.ID, f.env.ID)
		if err != nil {
			t.Fatal(err)
		}
		return vols
	}
	if vols := keep(2, "/app/data"); len(vols) != 0 {
		t.Errorf("two replicas cannot share a volume: %+v", vols)
	}
	vols := keep(1, "/app/data", "/config")
	if len(vols) != 2 || vols[0].MountPath != "/app/data" || vols[0].NodeID == nil || vols[0].Name != "uptime-kuma-volume" || vols[1].Name != "uptime-kuma-volume-2" {
		t.Fatalf("got %+v", vols)
	}
	if again := keep(1, "/app/data", "/other"); len(again) != 2 {
		t.Errorf("another deployment made more: %+v", again)
	}
	inst, err := f.store.GetInstance(ctx, kuma.ID, f.env.ID)
	if err != nil || inst.Config.Backup.Schedule == "" {
		t.Errorf("the volume is not backed up: %+v (%v)", inst.Config.Backup, err)
	}
	f.exec(t, `UPDATE volumes SET deleted_at=now() WHERE service_id=$1`, kuma.ID)
	if vols := keep(1, "/app/data"); len(vols) != 0 {
		t.Errorf("a deleted volume was made again: %+v", vols)
	}
}

// An app that prepares its database before it listens gets its address once it answers.
func TestAddressWaitsForTheApp(t *testing.T) {
	t.Parallel()
	f := newKeptFixture(t)
	ctx := t.Context()
	f.s.cfg.BaseDomain = "apps.example.com"
	sv, err := f.store.CreateService(ctx, NewService{ProjectID: f.project.ID, Name: "umami", Kind: "app"})
	if err != nil {
		t.Fatal(err)
	}
	dep := Deployment{ServiceID: sv.ID, EnvironmentID: f.env.ID, NodeID: f.deployment.NodeID, Trigger: "manual"}
	if err := f.store.CreateDeployment(ctx, &dep); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE deployments SET status='active', live_at=now() WHERE id=$1`, dep.ID)
	var asked atomic.Int32
	answeringAgent(t, f.s.hub, *f.deployment.NodeID, nil, func(kind string) (any, error) {
		if kind == protocol.RequestInvoke && asked.Add(1) < 2 {
			return nil, errors.New("connection refused")
		}
		return protocol.InvokeResult{Status: 200}, nil
	})
	f.s.autoDomain(ctx, dep)
	if ds, err := f.store.ListDomains(ctx, sv.ID, f.env.ID); err != nil || len(ds) != 1 || asked.Load() != 2 {
		t.Errorf("domains %+v (%v) after asking %d times", ds, err, asked.Load())
	}
	// Removed, it does not come back in an environment made from this one; while it is there, a copy gets its own.
	mayOpen := func(name string) (open bool) {
		env, err := f.store.CreateEnvironment(ctx, f.project.ID, name, &f.env.ID)
		if err != nil {
			t.Fatal(err)
		}
		f.one(t, &open, `SELECT auto_domain FROM service_instances WHERE service_id=$1 AND environment_id=$2`, sv.ID, env.ID)
		return open
	}
	if !mayOpen("staging") {
		t.Error("the copy of an app with a domain gets none")
	}
	f.exec(t, `DELETE FROM domains WHERE service_id=$1`, sv.ID)
	if mayOpen("testing") {
		t.Error("a removed domain comes back in a new environment")
	}
	f.exec(t, `UPDATE deployments SET status='removed' WHERE id=$1`, dep.ID)
	asked.Store(0)
	f.s.autoDomain(ctx, dep)
	if ds, _ := f.store.ListDomains(ctx, sv.ID, f.env.ID); len(ds) != 0 || asked.Load() != 1 {
		t.Errorf("a stopped app was given %+v after asking %d times", ds, asked.Load())
	}
}
