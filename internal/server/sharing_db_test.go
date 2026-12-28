package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// sharedFixture is web, which runs with its volume uploads on a server, and worker, which runs beside it
// without one, behind the API. A second server is there too.
type sharedFixture struct {
	*keptFixture
	web, worker       Service
	webDep, workerDep Deployment
	uploads           Volume
	here, there       uuid.UUID // servers: where all of it is, and the other one
	call              func(method, path, body string, want int) string
}

func appConfig() model.ServiceConfig {
	cfg := model.ServiceConfig{Source: model.SourceConfig{Type: model.SourceImage, Image: "nginx:1"}}
	cfg.Deploy.Replicas = 1
	return cfg
}

func newSharedFixture(t *testing.T) *sharedFixture {
	t.Helper()
	f := &sharedFixture{keptFixture: newKeptFixture(t)}
	ctx := t.Context()
	f.here = *f.deployment.NodeID
	other, err := f.store.CreateNode(ctx, "other-node", hashToken("other"), true)
	if err != nil {
		t.Fatal(err)
	}
	f.there = other.ID
	f.web, err = f.store.CreateService(ctx, NewService{ProjectID: f.project.ID, Name: "web", Kind: "app", Config: appConfig()})
	if err != nil {
		t.Fatal(err)
	}
	if f.uploads, err = f.store.CreateVolume(ctx, f.project.ID, f.env.ID, f.web.ID, "uploads", "/srv/uploads"); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE volumes SET node_id=$2, used_bytes=2000000 WHERE id=$1`, f.uploads.ID, f.here)
	f.webDep = f.runs(t, f.web, f.here)
	if f.worker, err = f.store.CreateService(ctx, NewService{ProjectID: f.project.ID, Name: "worker", Kind: "app", Config: appConfig()}); err != nil {
		t.Fatal(err)
	}
	f.workerDep = f.runs(t, f.worker, f.here)
	ask := f.signedIn(t)
	f.call = func(method, path, body string, want int) string {
		t.Helper()
		if !strings.Contains(path, "?") {
			path += "?environment=" + f.env.ID.String()
		}
		w := ask(context.WithoutCancel(ctx), method, path, body)
		if w.Code != want {
			t.Fatalf("%s %s %s: %d %s, want %d", method, path, body, w.Code, w.Body, want)
		}
		return w.Body.String()
	}
	return f
}

// runs makes a deployment of a service that is live on a server.
func (f *sharedFixture) runs(t *testing.T, sv Service, node uuid.UUID) Deployment {
	t.Helper()
	inst, err := f.store.GetInstance(t.Context(), sv.ID, f.env.ID)
	if err != nil {
		t.Fatal(err)
	}
	d := Deployment{ServiceID: sv.ID, EnvironmentID: f.env.ID, Trigger: "manual", Config: inst.Config, NodeID: &node}
	if err := f.store.CreateDeployment(t.Context(), &d); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE deployments SET status='removed' WHERE service_id=$1 AND id<>$2`, sv.ID, d.ID)
	f.exec(t, `UPDATE deployments SET status='active', image='nginx:1', live_at=now() WHERE id=$1`, d.ID)
	f.exec(t, `UPDATE service_instances SET node_id=$2 WHERE service_id=$1`, sv.ID, node)
	return d
}

func (f *sharedFixture) stops(t *testing.T, sv Service) {
	t.Helper()
	f.exec(t, `UPDATE deployments SET status='removed', finished_at=now() - interval '1 hour' WHERE service_id=$1`, sv.ID)
}

func (f *sharedFixture) attach(t *testing.T, sv Service, at string) Volume {
	t.Helper()
	v, err := f.store.AttachVolume(t.Context(), f.uploads.ID, sv.ID, at)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (f *sharedFixture) app(t *testing.T, name string) Service {
	t.Helper()
	sv, err := f.store.CreateService(t.Context(), NewService{ProjectID: f.project.ID, Name: name, Kind: "app", Config: appConfig()})
	if err != nil {
		t.Fatal(err)
	}
	return sv
}

func (f *sharedFixture) configure(t *testing.T, sv Service, change func(*model.ServiceConfig)) {
	t.Helper()
	cfg := appConfig()
	change(&cfg)
	if err := f.store.UpdateInstanceConfig(t.Context(), sv.ID, f.env.ID, cfg); err != nil {
		t.Fatal(err)
	}
}

// has is a service's volumes as name@path.
func (f *sharedFixture) has(t *testing.T, sv Service) string {
	t.Helper()
	vols, err := f.store.ServiceVolumes(t.Context(), sv.ID, f.env.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(vols))
	for i, v := range vols {
		out[i] = v.Name + "@" + v.MountPath
	}
	return strings.Join(out, " ")
}

func (f *sharedFixture) online(t *testing.T, features ...string) {
	t.Helper()
	for _, n := range []uuid.UUID{f.here, f.there} {
		answeringAgent(t, f.s.hub, n, features, func(string) (any, error) { return nil, nil })
	}
}

func TestWhoMayShareAVolume(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	ctx := t.Context()
	volume := func(sv Service, name, at string, node *uuid.UUID) Volume {
		v, err := f.store.CreateVolume(ctx, f.project.ID, f.env.ID, sv.ID, name, at)
		if err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE volumes SET node_id=$2 WHERE id=$1`, v.ID, node)
		return v
	}
	bucket, err := f.store.CreateService(ctx, NewService{ProjectID: f.project.ID, Name: "files", Kind: "bucket", Template: bucketTemplate})
	if err != nil {
		t.Fatal(err)
	}
	function, cron, ran, plain, extension := f.app(t, "hello"), f.app(t, "nightly"), f.app(t, "hourly"), f.app(t, "own-postgres"), f.app(t, "helper")
	f.configure(t, function, func(c *model.ServiceConfig) { c.Source = model.SourceConfig{Type: model.SourceCode} })
	f.configure(t, cron, func(c *model.ServiceConfig) { c.Deploy.CronSchedule = "0 3 * * *" })
	f.configure(t, ran, func(c *model.ServiceConfig) { c.Deploy.CronSchedule = "0 * * * *" })
	f.runs(t, ran, f.here)
	f.configure(t, ran, func(*model.ServiceConfig) {})
	f.configure(t, plain, func(c *model.ServiceConfig) { c.Source.Image = "postgres:17" })
	f.exec(t, `INSERT INTO extensions (id, name, contract, level, service_id, environment_id) VALUES (gen_random_uuid(), 'Helper', 1, 1, $1, $2)`, extension.ID, f.env.ID)
	crons := volume(cron, "nightlies", "/n", &f.here)
	away, elsewhere := f.app(t, "away"), f.app(t, "elsewhere")
	volume(away, "logs", "/logs", &f.there)
	volume(elsewhere, "fresh", "/fresh", nil) // it runs on the other server, and no deployment brought its volume yet
	f.runs(t, elsewhere, f.there)
	nested := f.app(t, "nested")
	volume(nested, "data", "/data/", &f.here)
	moved := f.app(t, "moved")
	left := volume(moved, "left", "/left", &f.there)
	f.exec(t, `UPDATE volumes SET moved_from_node=$2, moved_at=now() WHERE id=$1`, left.ID, f.here)
	moving := f.app(t, "moving")
	if err := f.store.CreateDeployment(ctx, &Deployment{ServiceID: moving.ID, EnvironmentID: f.env.ID, Trigger: "move", Status: StatusMoving}); err != nil {
		t.Fatal(err)
	}
	staging, err := f.store.CreateEnvironment(ctx, f.project.ID, "staging", &f.env.ID)
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := f.store.OwnVolumes(ctx, f.web.ID, staging.ID)
	if err != nil || len(theirs) != 1 {
		t.Fatalf("%+v %v", theirs, err)
	}

	for name, tc := range map[string]struct {
		sv     Service
		volume uuid.UUID
		at     string
		code   int
		says   string
	}{
		"a database":                 {f.service, f.uploads.ID, "/up", 409, "Test Database is a database, which cannot share a volume"},
		"a database's volume":        {f.worker, f.volume.ID, "/up", 409, "Test Database is a database, which cannot share a volume"},
		"a database's own container": {plain, f.uploads.ID, "/up", 409, "own-postgres is a database"},
		"a bucket":                   {bucket, f.uploads.ID, "/up", 409, "files is a bucket"},
		"a function":                 {function, f.uploads.ID, "/up", 409, "hello is a function"},
		"a cron job":                 {cron, f.uploads.ID, "/up", 409, "nightly is a cron job, which cannot share a volume: remove its schedule first"},
		"a cron job's volume":        {f.worker, crons.ID, "/up", 409, "nightly is a cron job"},
		"what still runs as one":     {ran, f.uploads.ID, "/up", 409, "hourly still runs as a cron job"},
		"an extension":               {extension, f.uploads.ID, "/up", 409, "helper belongs to an extension"},
		"no path":                    {f.worker, f.uploads.ID, "", 422, "starts with a slash"},
		"a relative path":            {f.worker, f.uploads.ID, "data", 422, "starts with a slash"},
		"the root":                   {f.worker, f.uploads.ID, "//", 422, "starts with a slash"},
		"a way out":                  {f.worker, f.uploads.ID, "/data/../etc", 422, "starts with a slash"},
		"the same path":              {nested, f.uploads.ID, "/data", 409, "nested has the volume data at /data/: choose a folder outside of it"},
		"inside another":             {nested, f.uploads.ID, "/data/up", 409, "choose a folder outside"},
		"around another":             {nested, left.ID, "/data/..x", 422, "starts with a slash"},
		"its own":                    {f.web, f.uploads.ID, "/again", 409, "web has the volume uploads already"},
		"another environment's":      {f.worker, theirs[0].ID, "/up", 404, ""},
		"none":                       {f.worker, uuid.New(), "/up", 404, ""},
		"one of another server":      {away, f.uploads.ID, "/up", 409, "uploads is on test-node, and logs, which away has too, is on other-node"},
		"with a volume elsewhere":    {elsewhere, f.uploads.ID, "/up", 409, "fresh, which elsewhere has too, is on other-node"},
		"one that has just moved":    {f.worker, left.ID, "/up", 409, "moved has moved to another server and has not run there yet"},
		"while it moves":             {moving, f.uploads.ID, "/up", 409, "moving is moving to another server"},
	} {
		body, _ := json.Marshal(map[string]any{"mountPath": tc.at, "volumeId": tc.volume})
		if got := f.call(http.MethodPost, "/services/"+tc.sv.ID.String()+"/volumes", string(body), tc.code); !strings.Contains(got, tc.says) {
			t.Errorf("%s: %s, want %q", name, got, tc.says)
		}
	}
	var n int
	if f.one(t, &n, `SELECT count(*) FROM volume_mounts`); n != 0 {
		t.Fatalf("%d were shared after all", n)
	}
	// Two programs that may share do.
	before := f.call(http.MethodGet, "/services/"+f.worker.ID.String()+"/config", "", 200)
	var got Volume
	if err := json.Unmarshal([]byte(f.call(http.MethodPost, "/services/"+f.worker.ID.String()+"/volumes", `{"mountPath":"/data","volumeId":"`+f.uploads.ID.String()+`"}`, 201)), &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != f.uploads.ID || got.MountPath != "/data" || !got.ownedBy(f.web.ID) || len(got.Users) != 2 {
		t.Errorf("answered %+v", got)
	}
	if after := f.call(http.MethodGet, "/services/"+f.worker.ID.String()+"/config", "", 200); after != before {
		t.Errorf("sharing changed the worker's settings, its backups too: %s", after)
	}
	f.call(http.MethodPost, "/services/"+f.worker.ID.String()+"/volumes", `{"mountPath":"/other","volumeId":"`+f.uploads.ID.String()+`"}`, 409)
	f.call(http.MethodPost, "/services/"+f.worker.ID.String()+"/volumes", `{"mountPath":"/data/own"}`, 409)
	f.call(http.MethodPost, "/services/"+f.worker.ID.String()+"/volumes", `{"mountPath":"/own"}`, 201)
	if got := f.has(t, f.worker); got != "worker-volume@/own uploads@/data" {
		t.Errorf("the worker has %s", got)
	}
	var data map[string]string
	f.one(t, &data, `SELECT data FROM audit_log WHERE action='volume.attach' AND target_kind='volume' AND target_id=$1`, f.uploads.ID)
	if data["serviceName"] != "worker" || data["name"] != "uploads" || data["mountPath"] != "/data" {
		t.Errorf("the activity says %v", data)
	}
}

// A shared volume is mounted from the service's own next deployment on, and only where it is.
func TestSharedVolumeIsMountedByADeployment(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.configure(t, f.worker, func(c *model.ServiceConfig) { c.Deploy.Replicas = 3 })
	f.runs(t, f.worker, f.here)
	for _, n := range []uuid.UUID{f.here, f.there} {
		f.s.hub.status[n] = protocol.NodeStatus{} // it has reported
	}
	mounts := func(sv Service, node uuid.UUID) (containers int, at []protocol.Mount) {
		t.Helper()
		ds, err := f.s.desiredState(t.Context(), node)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range ds.Workloads {
			if w.ServiceID == sv.ID.String() {
				containers, at = containers+1, w.Mounts
			}
		}
		if len(at) > 0 && !slices.ContainsFunc(ds.Volumes, func(v protocol.Volume) bool { return v.Name == at[0].Volume }) {
			t.Errorf("the server is not told of %s", at[0].Volume)
		}
		return containers, at
	}
	_, webs := mounts(f.web, f.here)
	want := []protocol.Mount{{Volume: f.uploads.DockerName(), Path: "/srv/uploads"}}
	if !slices.Equal(webs, want) {
		t.Fatalf("web mounts %v", webs)
	}
	f.attach(t, f.worker, "/data")
	if n, at := mounts(f.worker, f.here); n != 3 || len(at) != 0 {
		t.Errorf("before its deployment the worker runs %d times with %v", n, at)
	}
	f.runs(t, f.worker, f.here)
	if n, at := mounts(f.worker, f.here); n != 1 || !slices.Equal(at, []protocol.Mount{{Volume: f.uploads.DockerName(), Path: "/data"}}) {
		t.Errorf("after it %d times with %v", n, at)
	}
	if _, at := mounts(f.web, f.here); !slices.Equal(at, want) {
		t.Errorf("web mounts %v now", at)
	}
	// An empty volume of that name on another server would look like the lost files.
	f.runs(t, f.worker, f.there)
	if n, at := mounts(f.worker, f.there); n != 3 || len(at) != 0 {
		t.Errorf("on another server %d times with %v", n, at)
	}
}

// Whoever deploys first decides the server for all that share a volume, however many do at once.
func TestServicesThatShareRunOnOneServer(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.online(t)
	ctx := t.Context()
	for round := range 8 {
		// web and api each have a volume, and worker uses both beside its own.
		name := func(s string) string { return s + itoa(round) }
		web, api, worker := f.app(t, name("web")), f.app(t, name("api")), f.app(t, name("worker"))
		for _, of := range []Service{web, api, worker} {
			v, err := f.store.CreateVolume(ctx, f.project.ID, f.env.ID, of.ID, of.Name, "/"+of.Name)
			if err != nil {
				t.Fatal(err)
			}
			if of.ID != worker.ID {
				v.MountPath = "/of-" + of.Name
				if err := f.s.mayShare(ctx, v, worker, f.env.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := f.store.AttachVolume(ctx, v.ID, worker.ID, v.MountPath); err != nil {
					t.Fatal(err)
				}
			}
		}
		// Each would go to another server by itself.
		f.exec(t, `UPDATE service_instances SET node_id=$2 WHERE service_id=$1`, api.ID, f.there)
		f.exec(t, `UPDATE service_instances SET node_id=$2 WHERE service_id=$1`, worker.ID, f.here)
		var wg sync.WaitGroup
		got := make([]uuid.UUID, 3)
		for i, sv := range []Service{web, api, worker} {
			wg.Go(func() {
				var err error
				if got[i], err = f.s.placeService(ctx, sv.ID, f.env.ID, time.Now()); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		var servers int
		f.one(t, &servers, `SELECT count(DISTINCT node_id) FROM volumes WHERE service_id = ANY($1) AND node_id=$2`, []uuid.UUID{web.ID, api.ID, worker.ID}, got[0])
		if got[0] != got[1] || got[0] != got[2] || servers != 1 {
			t.Fatalf("round %d: placed on %v, with volumes on %d of them", round, got, servers)
		}
	}
	// One that runs keeps its server: the volume it was given is there, and the other comes to it.
	runs, comes := f.app(t, "runs"), f.app(t, "comes")
	v, err := f.store.CreateVolume(ctx, f.project.ID, f.env.ID, runs.ID, "new", "/new")
	if err != nil {
		t.Fatal(err)
	}
	f.runs(t, runs, f.there)
	f.exec(t, `UPDATE service_instances SET node_id=$2 WHERE service_id=$1`, comes.ID, f.here)
	if _, err := f.store.AttachVolume(ctx, v.ID, comes.ID, "/new"); err != nil {
		t.Fatal(err)
	}
	if node, err := f.s.placeService(ctx, comes.ID, f.env.ID, time.Now()); err != nil || node != f.there {
		t.Errorf("placed on %s, %v; want where the other runs", node, err)
	}
	// What two servers hold cannot be mounted by one service.
	apart, err := f.store.CreateVolume(ctx, f.project.ID, f.env.ID, comes.ID, "apart", "/apart")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE volumes SET node_id=$2 WHERE id=$1`, apart.ID, f.here)
	if _, err := f.s.placeService(ctx, comes.ID, f.env.ID, time.Now()); err == nil || !strings.Contains(err.Error(), "different servers") {
		t.Errorf("placed all the same: %v", err)
	}
}

// A deployment of a service that was given a volume goes to that volume's server, once the version before has
// stopped. One whose settings cannot share it, as an older version's may, does not start.
func TestDeployWithASharedVolume(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.online(t)
	for _, n := range []uuid.UUID{f.here, f.there} {
		f.s.hub.status[n] = protocol.NodeStatus{}
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	f.runs(t, f.worker, f.there)
	was := f.newest(t, f.worker)
	f.attach(t, f.worker, "/data")
	deploy := func(cfg model.ServiceConfig, ends DeploymentStatus) Deployment {
		t.Helper()
		dep := Deployment{ServiceID: f.worker.ID, EnvironmentID: f.env.ID, Trigger: "manual", Config: cfg}
		if err := f.store.CreateDeployment(ctx, &dep); err != nil {
			t.Fatal(err)
		}
		claimed, err := f.store.ClaimQueuedDeployment(ctx, true)
		if err != nil || claimed.ID != dep.ID {
			t.Fatalf("claimed %+v, %v", claimed, err)
		}
		go f.s.deployer.process(ctx, claimed, &buildSlot{d: f.s.deployer})
		for range 200 {
			if dep, err = f.store.GetDeployment(ctx, dep.ID); err != nil {
				t.Fatal(err)
			}
			if dep.Status == ends {
				return dep
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("it is %s (%s), want %s", dep.Status, dep.StatusDetail, ends)
		return dep
	}
	status := func(d Deployment) DeploymentStatus {
		t.Helper()
		d, err := f.store.GetDeployment(ctx, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d.Status
	}
	old := appConfig()
	old.Deploy.CronSchedule = "0 3 * * *"
	if d := deploy(old, StatusFailed); !strings.Contains(d.StatusDetail, "which a cron job cannot do") {
		t.Errorf("failed with %q", d.StatusDetail)
	}
	if got := status(was); got != StatusActive {
		t.Errorf("the version before is %s", got)
	}
	d := deploy(appConfig(), StatusDeploying)
	if d.NodeID == nil || *d.NodeID != f.here || status(was) != StatusRemoved {
		t.Errorf("it starts on %v while the version before is %s", d.NodeID, status(was))
	}
	ds, err := f.s.desiredState(ctx, f.here)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ds.Workloads, func(w protocol.Workload) bool { return w.DeploymentID == d.ID.String() })
	if i < 0 || !slices.Equal(ds.Workloads[i].Mounts, []protocol.Mount{{Volume: f.uploads.DockerName(), Path: "/data"}}) {
		t.Errorf("its server is told %+v", ds.Workloads)
	}
	if status(f.webDep) != StatusActive {
		t.Error("web was stopped for it")
	}
}

// Nothing deletes a volume that another service uses, whichever way and at whichever moment.
func TestSharedVolumeIsNotDeleted(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	ctx := t.Context()
	f.attach(t, f.worker, "/data")
	web, service := "/services/"+f.web.ID.String(), `{"confirmName":"web"}`
	for path, body := range map[string]string{web + "/volumes/" + f.uploads.ID.String(): "", web: service} {
		if got := f.call(http.MethodDelete, path, body, 409); !strings.Contains(got, "worker uses web's volume uploads in production: remove it from worker first") {
			t.Errorf("DELETE %s: %s", path, got)
		}
	}
	// An agent is told so as well, rather than asking somebody for a yes that would not help.
	for path, body := range map[string]string{web + "/volumes/" + f.uploads.ID.String(): "", web: service} {
		if w := f.ask(t, http.MethodDelete, path+"?environment="+f.env.ID.String(), body); w.Code != 409 || !strings.Contains(w.Body.String(), "worker") {
			t.Errorf("DELETE %s with a token: %d %s", path, w.Code, w.Body)
		}
	}
	// In another environment only: the service is deleted in all of them.
	if err := f.store.DetachVolume(ctx, f.uploads.ID, f.worker.ID); err != nil {
		t.Fatal(err)
	}
	staging, err := f.store.CreateEnvironment(ctx, f.project.ID, "staging", &f.env.ID)
	if err != nil {
		t.Fatal(err)
	}
	copied, err := f.store.OwnVolumes(ctx, f.web.ID, staging.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.AttachVolume(ctx, copied[0].ID, f.worker.ID, "/data"); err != nil {
		t.Fatal(err)
	}
	if got := f.call(http.MethodDelete, web, service, 409); !strings.Contains(got, "in staging") {
		t.Errorf("used in staging: %s", got)
	}
	var live int
	if f.one(t, &live, `SELECT count(*) FROM volumes WHERE service_id=$1 AND deleted_at IS NULL`, f.web.ID); live != 2 {
		t.Fatalf("%d of its volumes are left", live)
	}
	var kept int
	if f.one(t, &kept, `SELECT count(*) FROM deletions`); kept != 0 {
		t.Errorf("%d deletions are on record", kept)
	}
	// With its environment, all of it goes.
	if err := f.store.RemoveEnvironment(ctx, staging.ID, f.drop(deletedEnvironment, staging.ID, "staging")); err != nil {
		t.Fatal(err)
	}

	// Shared and deleted in the same moment, one of the two is refused.
	for i := range 20 {
		owner, user := f.app(t, "owner"+itoa(i)), f.app(t, "user"+itoa(i))
		v, err := f.store.CreateVolume(ctx, f.project.ID, f.env.ID, owner.ID, "v", "/v")
		if err != nil {
			t.Fatal(err)
		}
		var attached, deleted error
		var wg sync.WaitGroup
		wg.Go(func() { _, attached = f.store.AttachVolume(ctx, v.ID, user.ID, "/v") })
		wg.Go(func() {
			if i%2 == 0 {
				deleted = f.store.SoftDeleteService(ctx, owner.ID, nil)
			} else {
				deleted = f.store.SoftDeleteVolume(ctx, v.ID, owner.ID, f.env.ID, nil)
			}
		})
		wg.Wait()
		var conflict conflictError
		if (attached == nil) == (deleted == nil) || attached != nil && !errors.Is(attached, ErrNotFound) || deleted != nil && !errors.As(deleted, &conflict) {
			t.Fatalf("round %d: attached %v, deleted %v", i, attached, deleted)
		}
	}
}

// Taking a volume away from a service it was shared with deletes nothing.
func TestSharedVolumeIsTakenAway(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	path := "/services/" + f.worker.ID.String()
	give := func() {
		t.Helper()
		f.call(http.MethodPost, path+"/volumes", `{"mountPath":"/data","volumeId":"`+f.uploads.ID.String()+`"}`, 201)
	}
	take := path + "/volumes/" + f.uploads.ID.String()
	waits := func(when string, count int) {
		t.Helper()
		var c canvas
		if err := json.Unmarshal([]byte(f.call(http.MethodGet, "/projects/"+f.project.ID.String()+"/canvas", "", 200)), &c); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(c.Services, func(n canvasService) bool { return n.Service.ID == f.worker.ID })
		var list ServiceChanges
		if err := json.Unmarshal([]byte(f.call(http.MethodGet, path+"/changes", "", 200)), &list); err != nil {
			t.Fatal(err)
		}
		if n := c.Services[i]; n.Changes != count || n.SettingsChanged != (count > 0) || list.count() != count {
			t.Errorf("%s: the canvas counts %d (%v) and the service lists %+v, want %d", when, n.Changes, n.SettingsChanged, list.Fields, count)
		}
	}
	safe := func(when string) {
		t.Helper()
		if vols, err := f.store.ServiceVolumes(t.Context(), f.web.ID, f.env.ID); err != nil || len(vols) != 1 || vols[0].ID != f.uploads.ID {
			t.Fatalf("%s web has %+v, %v", when, vols, err)
		}
	}

	// Until it is mounted it can go while the service runs: by itself, or with what else is discarded.
	give()
	waits("shared", 1)
	var all environmentChanges
	if err := json.Unmarshal([]byte(f.call(http.MethodGet, "/projects/"+f.project.ID.String()+"/changes", "", 200)), &all); err != nil {
		t.Fatal(err)
	}
	if len(all.Services) != 1 || len(all.Services[0].Changes.Fields) != 1 || all.Services[0].Changes.Fields[0].By != "Owner" {
		t.Errorf("who shared it: %+v", all.Services)
	}
	f.call(http.MethodDelete, take, "", 204)
	waits("taken away", 0)
	give()
	f.call(http.MethodPost, path+"/changes/discard", `{"paths":["volume"]}`, 200)
	waits("discarded", 0)
	safe("after both")

	// web's own new volume is not discarded under the worker.
	f.exec(t, `UPDATE volumes SET node_id=NULL, created_at=now() WHERE id=$1`, f.uploads.ID)
	f.attach(t, f.worker, "/data")
	if got := f.call(http.MethodPost, "/services/"+f.web.ID.String()+"/changes/discard", "", 409); !strings.Contains(got, "worker") {
		t.Errorf("discard: %s", got)
	}
	safe("after a refused discard")
	f.exec(t, `UPDATE volumes SET node_id=$2, created_at=now() - interval '1 day' WHERE id=$1`, f.uploads.ID, f.here)

	// Once it runs with it, it is stopped first.
	f.runs(t, f.worker, f.here)
	waits("deployed", 0)
	if got := f.call(http.MethodDelete, take, "", 409); !strings.Contains(got, "stop the service") {
		t.Errorf("while it runs: %s", got)
	}
	f.stops(t, f.worker)
	d := Deployment{ServiceID: f.worker.ID, EnvironmentID: f.env.ID, Trigger: "manual", Config: appConfig()}
	if err := f.store.CreateDeployment(t.Context(), &d); err != nil {
		t.Fatal(err)
	}
	f.call(http.MethodDelete, take, "", 409)
	f.stops(t, f.worker)
	// Nothing is lost by it, so an agent need not ask.
	if w := f.ask(t, http.MethodDelete, take+"?environment="+f.env.ID.String(), ""); w.Code != 204 {
		t.Errorf("with a token: %d %s", w.Code, w.Body)
	}
	if got := f.has(t, f.worker); got != "" {
		t.Errorf("the worker still has %s", got)
	}
	safe("in the end")
	f.call(http.MethodDelete, take, "", 404)
	var n int
	if f.one(t, &n, `SELECT count(*) FROM audit_log WHERE action='volume.detach' AND target_id=$1 AND data->>'serviceName'='worker'`, f.uploads.ID); n != 2 {
		t.Errorf("the activity has it %d times", n)
	}
}

func TestSharedVolumeIsBackedUpWithItsService(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.online(t)
	ctx := t.Context()
	f.attach(t, f.worker, "/data")
	for _, query := range []string{"", "&volume=" + f.uploads.ID.String()} {
		if got := f.call(http.MethodPost, "/services/"+f.worker.ID.String()+"/backups?environment="+f.env.ID.String()+query, "", 409); !strings.Contains(got, "uploads is backed up with web") {
			t.Errorf("%q: %s", query, got)
		}
	}
	own, err := f.store.CreateVolume(ctx, f.project.ID, f.env.ID, f.worker.ID, "cache", "/cache")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE volumes SET node_id=$2 WHERE id=$1`, own.ID, f.here)
	for sv, want := range map[Service]uuid.UUID{f.web: f.uploads.ID, f.worker: own.ID} {
		if vols, err := f.s.volumesToBackUp(ctx, sv.ID, f.env.ID, nil); err != nil || len(vols) != 1 || vols[0].ID != want {
			t.Errorf("with %s: %+v %v", sv.Name, vols, err)
		}
	}
	if _, err := f.s.volumesToBackUp(ctx, f.worker.ID, f.env.ID, &f.uploads.ID); err == nil || err.Error() != "uploads is backed up with web" {
		t.Errorf("asked for by name: %v", err)
	}
	// A backup of the worker's that is left of a volume it had is never restored over web's.
	f.exec(t, `DELETE FROM volumes WHERE id=$1`, own.ID)
	b, err := f.store.CreateVolumeBackup(ctx, f.uploads, f.worker.ID, f.env.ID, "manual")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE backups SET volume_id=NULL, status='succeeded' WHERE id=$1`, b.ID)
	if b, err = f.store.GetBackup(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.restoreVolumeBackup(ctx, b); err == nil || !strings.Contains(err.Error(), "backed up with web") {
		t.Errorf("restored: %v", err)
	}
}

// A worker that had a volume of its own keeps its schedule and its old backups: nobody waits for new ones.
func TestNoBackupIsMissedOfASharedVolume(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.configure(t, f.worker, func(c *model.ServiceConfig) { c.Backup.Schedule = "0 3 * * *" })
	f.exec(t, `INSERT INTO backups (id, service_id, environment_id, kind, trigger, status, created_at, finished_at)
		VALUES (gen_random_uuid(), $1, $2, 'volume', 'schedule', 'succeeded', now() - interval '9 days', now() - interval '9 days')`, f.worker.ID, f.env.ID)
	late := func() bool {
		t.Helper()
		snap, err := f.s.lookForNeeds(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(snap.rows, func(n Need) bool { return strings.Contains(n.Title, "The last backup of worker") })
	}
	if !late() {
		t.Fatal("a schedule that stopped is not noticed")
	}
	f.attach(t, f.worker, "/data")
	if late() {
		t.Error("a backup of the worker is waited for")
	}
}

// Whoever says yes to writing over a shared volume hears who else works in it.
func TestQuestionsNameWhoSharesAVolume(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	ctx := t.Context()
	f.attach(t, f.worker, "/data")
	f.attach(t, f.app(t, "thumbs"), "/in")
	if got := f.s.usedBy(ctx, f.web, f.env); got != "worker and thumbs use uploads too" {
		t.Errorf("a question about web says %q", got)
	}
	if got := f.s.usedBy(ctx, f.worker, f.env); got != "" {
		t.Errorf("one about the worker says %q", got)
	}
	facts := strings.Join(f.s.dataIn(ctx, inEnv([]Service{f.web, f.worker}, f.env)), "\n")
	if facts != "web: 1.9 MB at /srv/uploads; worker and thumbs use uploads too" {
		t.Errorf("their data, counted once: %q", facts)
	}
}

// A shared volume does not move, and who empties the server hears why for each service that stays.
func TestSharedVolumeDoesNotMove(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.online(t)
	ctx := t.Context()
	const why = "uploads is used by web and worker; a shared volume cannot move to another server yet. Remove it from worker, move web, and add it again"
	f.attach(t, f.worker, "/data")
	for _, sv := range []Service{f.web, f.worker} {
		if got := f.call(http.MethodPost, "/services/"+sv.ID.String()+"/move", `{"nodeId":"`+f.there.String()+`"}`, 409); !strings.Contains(got, why) {
			t.Errorf("move %s: %s", sv.Name, got)
		}
	}
	f.runs(t, f.worker, f.here)
	n, err := f.store.GetNode(ctx, f.here)
	if err != nil {
		t.Fatal(err)
	}
	moved, stateful, err := f.s.moveWithoutData(ctx, n, &f.there, nil)
	if slices.Sort(stateful); err != nil || len(moved) != 0 || !slices.Equal(stateful, []string{"Test Database", "web", "worker"}) {
		t.Errorf("moved %v and left %v, %v", moved, stateful, err)
	}
	todo, err := f.s.withData(ctx, f.here)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, v := range todo {
		names = append(names, v.ServiceName)
	}
	if slices.Sort(names); !slices.Equal(names, []string{"Test Database", "web", "worker"}) {
		t.Fatalf("to move: %v", names)
	}
	if err := f.store.SetSetting(ctx, settingEmptying, emptyingRecord{NodeEmptying: NodeEmptying{NodeID: f.here, ToID: f.there, State: emptyingRuns, Total: len(todo), Left: []EmptyingLeft{}}}); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		if err := f.s.tendEmptying(ctx); err != nil {
			t.Fatal(err)
		}
	}
	e, err := f.s.emptying(ctx)
	if err != nil {
		t.Fatal(err)
	}
	left := map[string]string{}
	for _, l := range e.Left {
		left[l.Name] = l.Why
	}
	if left["web"] != why || left["worker"] != why {
		t.Errorf("left behind: %v", left)
	}
	var node uuid.UUID
	if f.one(t, &node, `SELECT node_id FROM volumes WHERE id=$1`, f.uploads.ID); node != f.here {
		t.Error("the volume moved")
	}
	var begun int
	if f.one(t, &begun, `SELECT count(*) FROM deployments WHERE trigger='move' AND service_id = ANY($1)`, []uuid.UUID{f.web.ID, f.worker.ID}); begun != 0 {
		t.Errorf("%d moves began", begun)
	}
	vols, err := f.s.nodeVolumes(ctx, f.here)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(vols, func(v NodeVolume) bool { return v.ID == f.uploads.ID })
	if want := []NodeVolumeUser{{f.web.ID, "web"}, {f.worker.ID, "worker"}}; !slices.Equal(vols[i].Users, want) {
		t.Errorf("the server's page names %+v", vols[i].Users)
	}
}

// What shares a volume does not become something that cannot, whichever way its settings are saved.
func TestSettingsOfAServiceThatSharesAVolume(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	ctx := t.Context()
	f.attach(t, f.worker, "/data")
	for sv, says := range map[Service]string{
		f.worker: "worker shares the volume uploads with web, which a cron job cannot do: remove it from worker first",
		f.web:    "web shares the volume uploads with worker, which a cron job cannot do: remove it from worker first",
	} {
		cfg := appConfig()
		cfg.Deploy.CronSchedule = "0 3 * * *"
		body, _ := json.Marshal(cfg)
		if got := f.call(http.MethodPut, "/services/"+sv.ID.String()+"/config", string(body), 409); !strings.Contains(got, says) {
			t.Errorf("a schedule for %s: %s", sv.Name, got)
		}
		cfg = appConfig()
		cfg.Source.Image = "postgres:17"
		body, _ = json.Marshal(cfg)
		f.call(http.MethodPut, "/services/"+sv.ID.String()+"/config", string(body), 409)
		cfg.Source.Image = "nginx:2"
		body, _ = json.Marshal(cfg)
		f.call(http.MethodPut, "/services/"+sv.ID.String()+"/config", string(body), 200)
	}

	// Copied from an environment where it is alone.
	staging, err := f.store.CreateEnvironment(ctx, f.project.ID, "staging", &f.env.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `DELETE FROM volume_mounts m USING volumes v WHERE v.id=m.volume_id AND v.environment_id=$1`, staging.ID)
	nightly := appConfig()
	nightly.Source.Image, nightly.Deploy.CronSchedule = "nginx:2", "0 3 * * *"
	if err := f.store.UpdateInstanceConfig(ctx, f.worker.ID, staging.ID, nightly); err != nil {
		t.Fatal(err)
	}
	sync, _ := json.Marshal(envSyncRequest{From: staging.ID, To: f.env.ID, Services: []serviceSyncItems{{ServiceID: f.worker.ID, Paths: []string{"deploy.cronSchedule"}}}})
	if got := f.call(http.MethodPost, "/projects/"+f.project.ID.String()+"/environments/sync", string(sync), 409); !strings.Contains(got, "cron job") {
		t.Errorf("copied: %s", got)
	}
	// An older version, or a railway.json, brings settings of its own: it does not start.
	if err := f.store.staysShared(ctx, f.worker, f.env.ID, nightly); err == nil {
		t.Error("deployed as a cron job")
	}
	if err := f.store.staysShared(ctx, f.worker, staging.ID, nightly); err != nil {
		t.Errorf("where it shares nothing: %v", err)
	}
	// An app without a source becomes no function either.
	empty := f.app(t, "empty")
	f.configure(t, empty, func(c *model.ServiceConfig) { c.Source = model.SourceConfig{} })
	f.attach(t, empty, "/data")
	f.call(http.MethodPut, "/services/"+empty.ID.String()+"/code", `{"runtime":"node","files":[{"path":"index.ts","content":"export default () => 1"}]}`, 409)
	if inst, err := f.store.GetInstance(ctx, f.worker.ID, f.env.ID); err != nil || inst.Config.Deploy.CronSchedule != "" {
		t.Errorf("saved after all: %+v %v", inst.Config.Deploy, err)
	}
}

// A service that is put back has its shared folder again, or says that it is gone; it never starts without it.
func TestWhatSharedAVolumeComesBack(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) *sharedFixture {
		f := newSharedFixture(t)
		f.attach(t, f.worker, "/data")
		f.workerDep = f.runs(t, f.worker, f.here)
		return f
	}
	drop := func(t *testing.T, f *sharedFixture, sv Service) {
		t.Helper()
		f.call(http.MethodDelete, "/services/"+sv.ID.String(), `{"confirmName":"`+sv.Name+`"}`, 204)
	}
	back := func(t *testing.T, f *sharedFixture, id uuid.UUID) (out restoreDeletedResponse) {
		t.Helper()
		if err := json.Unmarshal([]byte(f.call(http.MethodPost, "/deleted/"+id.String()+"/restore", "", 200)), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	notes := func(t *testing.T, r restoreDeletedResponse, starting int, want ...string) {
		t.Helper()
		if r.Starting != starting || !slices.Equal(r.Notes, append([]string{}, want...)) {
			t.Errorf("%d start, with %q; want %d with %q", r.Starting, r.Notes, starting, want)
		}
	}

	t.Run("as it was", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		drop(t, f, f.worker)
		notes(t, back(t, f, f.worker.ID), 1)
		if got := f.has(t, f.worker); got != "uploads@/data" {
			t.Errorf("it has %q", got)
		}
		if d := f.newest(t, f.worker); d.CreatedAt.Before(f.workerDep.CreatedAt) || d.Trigger != "undelete" {
			t.Errorf("started by %+v", d)
		}
	})
	t.Run("without its volume", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		drop(t, f, f.worker)
		f.stops(t, f.web)
		f.call(http.MethodDelete, "/services/"+f.web.ID.String()+"/volumes/"+f.uploads.ID.String(), "", 204)
		notes(t, back(t, f, f.worker.ID), 0, "worker used web's volume uploads, which has been deleted: worker is not running. Put web volume back too, then deploy worker.")
		notes(t, back(t, f, f.uploads.ID), 0, "Deploy web to use it.", "Deploy worker to have uploads in it again.")
		if got := f.has(t, f.worker); got != "uploads@/data" {
			t.Errorf("it has %q", got)
		}
	})
	t.Run("without the service it belongs to", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		drop(t, f, f.worker)
		drop(t, f, f.web)
		notes(t, back(t, f, f.worker.ID), 0, "worker used web's volume uploads, which has been deleted: worker is not running. Put web back too, then deploy worker.")
		// It runs without the folder by now: that comes with its next deployment, not under its feet.
		dep := f.runs(t, f.worker, f.here)
		notes(t, back(t, f, f.web.ID), 1, "Deploy worker to have uploads in it again.")
		if vols, err := f.store.MountedVolumes(t.Context(), dep); err != nil || len(vols) != 0 {
			t.Errorf("mounted at once: %+v %v", vols, err)
		}
		if vols, err := f.store.MountedVolumes(t.Context(), f.runs(t, f.worker, f.here)); err != nil || len(vols) != 1 {
			t.Errorf("after its deployment: %+v %v", vols, err)
		}
	})
	t.Run("without what is gone for good", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		drop(t, f, f.worker)
		drop(t, f, f.web)
		f.exec(t, `UPDATE deletions SET gone_at=now() WHERE subject_id=$1`, f.web.ID)
		f.exec(t, `UPDATE volumes SET purged_at=now() WHERE id=$1`, f.uploads.ID)
		notes(t, back(t, f, f.worker.ID), 0, "worker used web's volume uploads, which has been deleted: worker is not running. Deploy it to run it without that folder.")
		// It was, and is not told again.
		f.runs(t, f.worker, f.here)
		drop(t, f, f.worker)
		notes(t, back(t, f, f.worker.ID), 1)
	})
	t.Run("while the volume moves", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		drop(t, f, f.worker)
		move := Deployment{ServiceID: f.web.ID, EnvironmentID: f.env.ID, Trigger: "move", Status: StatusMoving}
		if err := f.store.CreateDeployment(t.Context(), &move); err != nil {
			t.Fatal(err)
		}
		restore := "/deleted/" + f.worker.ID.String() + "/restore"
		if got := f.call(http.MethodPost, restore, "", 409); !strings.Contains(got, "web is moving to another server") {
			t.Errorf("during the copy: %s", got)
		}
		f.exec(t, `UPDATE deployments SET status='queued', node_id=$2 WHERE id=$1`, move.ID, f.there)
		f.exec(t, `UPDATE volumes SET node_id=$2, moved_from_node=$3, moved_at=now() WHERE id=$1`, f.uploads.ID, f.there, f.here)
		if got := f.call(http.MethodPost, restore, "", 409); !strings.Contains(got, "has not run there yet") {
			t.Errorf("before web runs there: %s", got)
		}
		f.runs(t, f.web, f.there)
		notes(t, back(t, f, f.worker.ID), 1)
	})
	t.Run("to a service that is no longer one that shares", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		drop(t, f, f.worker)
		f.configure(t, f.web, func(c *model.ServiceConfig) { c.Deploy.CronSchedule = "0 3 * * *" })
		r := back(t, f, f.worker.ID)
		if r.Starting != 0 || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "web is a cron job") || !strings.HasSuffix(r.Notes[0], "worker is not running.") {
			t.Errorf("%+v", r)
		}
		if got := f.has(t, f.worker); got != "" {
			t.Errorf("it has %q", got)
		}
	})
	t.Run("where another volume is now", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		drop(t, f, f.worker)
		drop(t, f, f.web)
		back(t, f, f.worker.ID)
		f.call(http.MethodPost, "/services/"+f.worker.ID.String()+"/volumes", `{"mountPath":"/data"}`, 201)
		r := back(t, f, f.web.ID)
		if r.Starting != 1 || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "worker does not have the volume uploads any more: worker has the volume worker-volume at /data") {
			t.Errorf("%+v", r)
		}
		if got := f.has(t, f.worker); got != "worker-volume@/data" {
			t.Errorf("the worker has %q", got)
		}
	})
	t.Run("the volume where its service has a shared one", func(t *testing.T) {
		t.Parallel()
		f := newSharedFixture(t)
		f.stops(t, f.web)
		f.call(http.MethodDelete, "/services/"+f.web.ID.String()+"/volumes/"+f.uploads.ID.String(), "", 204)
		v, err := f.store.CreateVolume(t.Context(), f.project.ID, f.env.ID, f.worker.ID, "theirs", "/theirs")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.AttachVolume(t.Context(), v.ID, f.web.ID, "/srv"); err != nil {
			t.Fatal(err)
		}
		f.call(http.MethodPost, "/deleted/"+f.uploads.ID.String()+"/restore", "", 409)
	})
	t.Run("the whole project", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		if err := f.store.SoftDeleteProject(t.Context(), f.project.ID, f.drop(deletedProject, f.project.ID, f.project.Name)); err != nil {
			t.Fatal(err)
		}
		notes(t, back(t, f, f.project.ID), 3)
		if got := f.has(t, f.worker); got != "uploads@/data" {
			t.Errorf("the worker has %q", got)
		}
		if vols, err := f.store.MountedVolumes(t.Context(), f.newest(t, f.worker)); err != nil || len(vols) != 1 {
			t.Errorf("%+v %v", vols, err)
		}
	})
	t.Run("a service put back while its volume is deleted", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		for i := range 10 {
			if err := f.store.SoftDeleteService(t.Context(), f.worker.ID, f.drop(deletedService, f.worker.ID, "worker")); err != nil {
				t.Fatal(err)
			}
			var deleted, failed error
			var r restored
			var wg sync.WaitGroup
			wg.Go(func() {
				deleted = f.store.SoftDeleteVolume(t.Context(), f.uploads.ID, f.web.ID, f.env.ID, f.drop(deletedVolume, f.uploads.ID, "web volume"))
			})
			wg.Go(func() { r, failed = f.store.Restore(t.Context(), f.worker.ID) })
			wg.Wait()
			if failed != nil {
				t.Fatal(failed)
			}
			if has := f.has(t, f.worker) != ""; has != (deleted != nil) || has != (len(r.Notes) == 0) {
				t.Fatalf("round %d: deleting said %v, and the worker came back with %q", i, deleted, r.Notes)
			}
			if deleted == nil {
				if _, err := f.store.Restore(t.Context(), f.uploads.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}

// An image's own data folders do not get a volume beside a shared one.
func TestImageDataBesideASharedVolume(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.attach(t, f.worker, "/data")
	if err := f.s.deployer.keepImageData(t.Context(), f.workerDep, f.worker, appConfig(), f.here, []string{"/data", "/config"}); err != nil {
		t.Fatal(err)
	}
	if got := f.has(t, f.worker); got != "uploads@/data" {
		t.Errorf("the worker has %s", got)
	}
}

// What a migration brings for a service goes into its own volumes, never over the files of another one.
func TestMovedDataStaysOutOfASharedVolume(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.attach(t, f.worker, "/data")
	env := &MigrationEnv{EnvironmentID: f.env.ID, Services: []MigrationService{
		{ServiceID: f.web.ID, Container: "web", Volumes: []string{"/srv/uploads"}},
		{ServiceID: f.worker.ID, Container: "worker", Volumes: []string{"/data"}},
	}}
	items, err := f.s.movable(t.Context(), &Migration{ProjectID: f.project.ID}, env)
	if err != nil || len(items) != 1 || items[0].ms.ServiceID != f.web.ID {
		t.Errorf("%+v %v", items, err)
	}
	if err := f.s.loadMovedVolume(t.Context(), f.worker, f.env.ID, "/data", &protocol.Upload{}); err == nil || !strings.Contains(err.Error(), "no volume at /data") {
		t.Errorf("loaded: %v", err)
	}
}

func TestTemplateSaysWhatItDoesNotShare(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.attach(t, f.worker, "/data")
	c, _, err := f.s.readTemplate(t.Context(), f.project, f.env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"web and worker share the volume uploads. Made from the template, each gets a volume of its own, and does not see the files of the others."}; !slices.Equal(c.Notes, want) {
		t.Errorf("notes: %q", c.Notes)
	}
	if web, worker := c.service("web"), c.service("worker"); !slices.Equal(web.Volumes, []string{"/srv/uploads"}) || !slices.Equal(worker.Volumes, []string{"/data"}) {
		t.Errorf("volumes: %v and %v", web.Volumes, worker.Volumes)
	}
}

func TestProjectCardShowsASharedVolume(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.attach(t, f.worker, "/data")
	for _, p := range f.store.ProjectPreviews(t.Context())[f.project.ID] {
		if own := p.ID != f.worker.ID; !p.Volume || len(p.Volumes) != map[bool]int{true: 1}[own] {
			t.Errorf("%s: %v %+v", p.Name, p.Volume, p.Volumes)
		}
	}
}

// putBack is what the API answers to putting a deleted thing back.
func (f *sharedFixture) putBack(t *testing.T, id uuid.UUID) (out restoreDeletedResponse) {
	t.Helper()
	if err := json.Unmarshal([]byte(f.call(http.MethodPost, "/deleted/"+id.String()+"/restore", "", 200)), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *sharedFixture) remove(t *testing.T, sv Service) {
	t.Helper()
	f.call(http.MethodDelete, "/services/"+sv.ID.String(), `{"confirmName":"`+sv.Name+`"}`, 204)
}

// moved records that a service's volume went to a server where it has not run yet.
func (f *sharedFixture) moved(t *testing.T, v Volume, from, to uuid.UUID) {
	t.Helper()
	f.exec(t, `UPDATE volumes SET node_id=$2, moved_from_node=$3, moved_at=now() WHERE id=$1`, v.ID, to, from)
	f.exec(t, `UPDATE service_instances SET node_id=$2 WHERE service_id=$1`, *v.ServiceID, to)
}

// An environment that was copied while a service was deleted knows nothing of it, and does not keep it from
// coming back.
func TestSharingServiceComesBackAfterACopy(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.attach(t, f.worker, "/data")
	f.runs(t, f.worker, f.here)
	f.remove(t, f.worker)
	if _, err := f.store.CreateEnvironment(t.Context(), f.project.ID, "staging", &f.env.ID); err != nil {
		t.Fatal(err)
	}
	if out := f.putBack(t, f.worker.ID); out.Starting != 1 || len(out.Notes) != 0 {
		t.Errorf("%+v", out)
	}
	if got := f.has(t, f.worker); got != "uploads@/data" {
		t.Errorf("it has %q", got)
	}
}

// A stopped service runs on for its overlap: taken away then, its server would start it without the folder.
func TestSharedVolumeStaysUntilTheServiceHasStopped(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.attach(t, f.worker, "/data")
	dep := f.runs(t, f.worker, f.here)
	take := "/services/" + f.worker.ID.String() + "/volumes/" + f.uploads.ID.String()
	refused := func(when string) {
		t.Helper()
		if got := f.call(http.MethodDelete, take, "", 409); !strings.Contains(got, "worker is still stopping: wait until it has stopped") {
			t.Errorf("%s: %s", when, got)
		}
	}
	if err := f.store.SetDeploymentStatus(t.Context(), dep.ID, StatusRemoved, "stopped"); err != nil {
		t.Fatal(err)
	}
	refused("during its overlap")
	f.exec(t, `UPDATE deployments SET finished_at=now() - interval '1 hour' WHERE id=$1`, dep.ID)
	f.s.hub.status[f.here] = protocol.NodeStatus{Workloads: []protocol.WorkloadStatus{{Name: "worker", DeploymentID: dep.ID.String(), State: protocol.StateHealthy}}}
	refused("while its server still has the container")
	f.s.hub.status[f.here] = protocol.NodeStatus{}
	f.call(http.MethodDelete, take, "", 204)
}

// A server that does not send a volume, since something still runs on it, leaves the service where it was.
func TestMoveGoesBackWhenTheVolumeIsInUse(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	ctx := t.Context()
	f.online(t)
	for i, n := range []uuid.UUID{f.here, f.there} {
		if _, err := f.store.SetNodeMesh(ctx, n, strings.Repeat(string(rune('A'+i)), 43)+"=", ""); err != nil {
			t.Fatal(err)
		}
		if n == f.there {
			answeringAgent(t, f.s.hub, n, nil, func(string) (any, error) { return nil, nil })
			continue
		}
		answeringAgent(t, f.s.hub, n, nil, func(kind string) (any, error) {
			if kind == protocol.RequestVolumeSend {
				return nil, errors.New("srv-worker still runs on the volume: wait until it has stopped, then try again")
			}
			return nil, nil
		})
	}
	var move moveServiceResponse
	if err := json.Unmarshal([]byte(f.call(http.MethodPost, "/services/"+f.web.ID.String()+"/move", `{"nodeId":"`+f.there.String()+`"}`, 202)), &move); err != nil || move.DeploymentID == nil {
		t.Fatalf("%+v %v", move, err)
	}
	var d Deployment
	for range 200 {
		var err error
		if d, err = f.store.GetDeployment(ctx, *move.DeploymentID); err != nil {
			t.Fatal(err)
		}
		if d.Status == StatusFailed && f.newest(t, f.web).Trigger == "move-rollback" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if d.Status != StatusFailed || !strings.Contains(d.StatusDetail, "still runs on the volume") {
		t.Errorf("the move is %s: %s", d.Status, d.StatusDetail)
	}
	if back := f.newest(t, f.web); back.Trigger != "move-rollback" {
		t.Errorf("web is not started again: %+v", back)
	}
	if vols, err := f.store.OwnVolumes(ctx, f.web.ID, f.env.ID); err != nil || *vols[0].NodeID != f.here {
		t.Errorf("the volume is on %+v, %v", vols, err)
	}
}

// Until a service has run where it moved, it may go back to its data: a volume of the new server would keep it.
func TestNoVolumeForAServiceThatMayGoBack(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	v, err := f.store.CreateVolume(t.Context(), f.project.ID, f.env.ID, f.worker.ID, "files", "/files")
	if err != nil {
		t.Fatal(err)
	}
	f.moved(t, v, f.there, f.here)
	f.exec(t, `UPDATE deployments SET live_at=now() - interval '1 day' WHERE service_id=$1`, f.worker.ID)
	body := `{"mountPath":"/data","volumeId":"` + f.uploads.ID.String() + `"}`
	if got := f.call(http.MethodPost, "/services/"+f.worker.ID.String()+"/volumes", body, 409); !strings.Contains(got, "worker has moved to another server and has not run there yet") {
		t.Errorf("%s", got)
	}
	f.runs(t, f.worker, f.here)
	f.call(http.MethodPost, "/services/"+f.worker.ID.String()+"/volumes", body, 201)
}

// A volume that waits for a deployment does not hold a service on a server that is lost or emptied, and goes on
// waiting: what runs elsewhere is the version that ran.
func TestAWaitingVolumeHoldsNothing(t *testing.T) {
	t.Parallel()
	for _, on := range []string{"lost, the volume elsewhere", "lost with the volume", "emptied"} {
		t.Run(on, func(t *testing.T) {
			t.Parallel()
			f := newSharedFixture(t)
			ctx := t.Context()
			from, to := f.there, f.here
			if on == "lost with the volume" {
				from, to = f.here, f.there
			}
			f.runs(t, f.worker, from)
			f.attach(t, f.worker, "/data")
			answeringAgent(t, f.s.hub, to, nil, func(string) (any, error) { return nil, nil })
			n, err := f.store.GetNode(ctx, from)
			if err != nil {
				t.Fatal(err)
			}
			if on == "emptied" {
				moved, stateful, err := f.s.moveWithoutData(ctx, n, &to, nil)
				if err != nil || !slices.Equal(moved, []string{"worker"}) || len(stateful) != 0 {
					t.Errorf("moved %v, left %v, %v", moved, stateful, err)
				}
				if todo, err := f.s.withData(ctx, from); err != nil || len(todo) != 0 {
					t.Errorf("still to move: %+v %v", todo, err)
				}
			} else {
				rc := &recovery{tried: map[uuid.UUID]map[[2]uuid.UUID]bool{}, report: map[uuid.UUID]*lostReport{}}
				f.s.recoverNode(ctx, rc, n)
				if r := rc.report[from]; slices.ContainsFunc(r.stuck, func(s string) bool { return strings.Contains(s, "worker") }) || len(r.moved) != 1 {
					t.Errorf("%+v", r)
				}
			}
			d := f.newest(t, f.worker)
			node, err := f.s.placeService(ctx, d.ServiceID, d.EnvironmentID, d.CreatedAt)
			if err != nil || node != to {
				t.Errorf("its %s runs on %s, %v", d.Trigger, node, err)
			}
			d.NodeID = &node
			if vols, err := f.store.ServiceVolumes(ctx, f.worker.ID, f.env.ID); err != nil || len(vols) != 1 || vols[0].mountedBy(d) || !vols[0].waits(d.CreatedAt) {
				t.Errorf("the volume no longer waits: %+v %v", vols, err)
			}
		})
	}
}

// What a service wrote into a new volume before any deployment recorded its server is on the server it ran on.
func TestFilesOfAnUnrecordedVolumeKeepTheirServer(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	api := f.app(t, "api")
	f.runs(t, api, f.there)
	v, err := f.store.CreateVolume(t.Context(), f.project.ID, f.env.ID, api.ID, "written", "/written")
	if err != nil {
		t.Fatal(err)
	}
	f.stops(t, api)
	if got := f.call(http.MethodPost, "/services/"+f.web.ID.String()+"/volumes", `{"mountPath":"/w","volumeId":"`+v.ID.String()+`"}`, 409); !strings.Contains(got, "written is on other-node") {
		t.Errorf("%s", got)
	}
}

func TestTwoVolumesAtOnceAtOnePath(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	other, err := f.store.CreateVolume(t.Context(), f.project.ID, f.env.ID, f.app(t, "api").ID, "other", "/other")
	if err != nil {
		t.Fatal(err)
	}
	for round := range 10 {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, v := range []Volume{f.uploads, other} {
			wg.Go(func() { _, errs[i] = f.store.AttachVolume(t.Context(), v.ID, f.worker.ID, "/data") })
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("round %d: %v, and it has %s", round, errs, f.has(t, f.worker))
		}
		f.exec(t, `DELETE FROM volume_mounts`)
	}
}

// The service a volume belongs to comes back although it did not run where it moved: nobody can deploy it before.
func TestAMovedOwnerComesBack(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.attach(t, f.worker, "/data")
	f.runs(t, f.worker, f.here)
	f.remove(t, f.worker)
	f.exec(t, `UPDATE deployments SET live_at=now() - interval '1 day' WHERE service_id=$1`, f.web.ID)
	f.moved(t, f.uploads, f.here, f.there)
	f.remove(t, f.web)
	f.putBack(t, f.worker.ID)
	out := f.putBack(t, f.web.ID)
	if out.Starting != 1 || len(out.Notes) != 1 || !strings.HasPrefix(out.Notes[0], "worker does not have the volume uploads any more: web has moved") {
		t.Errorf("%+v", out)
	}
	if got := f.has(t, f.web) + "|" + f.has(t, f.worker); got != "uploads@/srv/uploads|" {
		t.Errorf("they have %s", got)
	}
}

// A service that is deployed while what it used waits to be put back does not count as having it.
func TestARestoredVolumeWaitsAfterADeploymentMeanwhile(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	ctx := t.Context()
	f.attach(t, f.worker, "/data")
	f.remove(t, f.worker)
	f.remove(t, f.web)
	f.putBack(t, f.worker.ID)
	hold, err := f.store.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	if _, err := hold.Exec(ctx, `SELECT 1 FROM projects WHERE id=$1 FOR UPDATE`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := f.store.Restore(ctx, f.web.ID); done <- err }()
	waiting := 0
	for range 200 {
		if f.one(t, &waiting, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`); waiting > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if waiting == 0 {
		t.Fatal("the restore does not wait")
	}
	d := f.runs(t, f.worker, f.there)
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if vols, err := f.store.ServiceVolumes(ctx, f.worker.ID, f.env.ID); err != nil || len(vols) != 1 || !vols[0].waits(d.CreatedAt) {
		t.Errorf("not said to wait: %+v %v", vols, err)
	}
}

// Sizes are written in the order in which a deployment holds the volumes, or the two could wait for each other.
func TestVolumeSizesAreWrittenInOrder(t *testing.T) {
	t.Parallel()
	f := newSharedFixture(t)
	f.online(t)
	sizes := map[string]int64{f.uploads.DockerName(): 1}
	for i := range 4 {
		v, err := f.store.CreateVolume(t.Context(), f.project.ID, f.env.ID, f.worker.ID, "v"+itoa(i), "/v"+itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		sizes[v.DockerName()] = 1
	}
	f.exec(t, `UPDATE volumes SET name='again' WHERE id=$1`, f.uploads.ID) // now last in the table
	f.exec(t, `ANALYZE volumes`)                                           // so few are read as they lie there
	f.s.hub.status[f.here] = protocol.NodeStatus{VolumeSize: sizes}
	var batch pgx.Batch
	f.s.sampleVolumes(t.Context(), time.Now(), &batch)
	var ids []string
	for _, q := range batch.QueuedQueries {
		if strings.HasPrefix(q.SQL, "UPDATE volumes") {
			ids = append(ids, q.Arguments[0].(uuid.UUID).String())
		}
	}
	if len(ids) != 5 || !slices.IsSorted(ids) {
		t.Errorf("written in the order %v", ids)
	}
}
