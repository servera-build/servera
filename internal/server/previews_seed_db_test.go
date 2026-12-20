package server

import (
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
)

// seedFixture is a project with a Postgres database and an app in production, a second
// environment, and helpers to make backups of them.
type seedFixture struct {
	s       *Server
	project Project
	base    Environment
	other   Environment
	db      Service
	app     Service
}

func newSeedFixture(t *testing.T) seedFixture {
	t.Helper()
	store := newTestStore(t)
	ctx := t.Context()
	_, workspace, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatalf("create owner and workspace: %v", err)
	}
	project, base, err := store.CreateProject(ctx, workspace.ID, "Seed Project", "")
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	db, err := store.CreateService(ctx, NewService{ProjectID: project.ID, Name: "Postgres", Kind: "database", Template: "postgres"})
	if err != nil {
		t.Fatalf("create database: %v", err)
	}
	app, err := store.CreateService(ctx, NewService{ProjectID: project.ID, Name: "web", Kind: "app"})
	if err != nil {
		t.Fatalf("create app: %v", err)
	}
	other, err := store.CreateEnvironment(ctx, project.ID, "staging", &base.ID)
	if err != nil {
		t.Fatalf("create environment: %v", err)
	}
	return seedFixture{s: &Server{store: store, log: slog.New(slog.DiscardHandler)}, project: project, base: base, other: other, db: db, app: app}
}

// backup makes a finished backup of a service in an environment.
func (f seedFixture) backup(t *testing.T, sv Service, env Environment, kind, trigger, status string) Backup {
	t.Helper()
	b, err := f.s.store.CreateBackup(t.Context(), sv.ID, env.ID, kind, trigger)
	if err != nil {
		t.Fatalf("create backup: %v", err)
	}
	if err := f.s.store.FinishBackup(t.Context(), b.ID, status, "", "/backups/x", "abc", 10); err != nil {
		t.Fatalf("finish backup: %v", err)
	}
	b, err = f.s.store.GetBackup(t.Context(), b.ID)
	if err != nil {
		t.Fatalf("get backup: %v", err)
	}
	return b
}

func TestCheckSeedsRefusesOtherBackups(t *testing.T) {
	t.Parallel()
	f := newSeedFixture(t)
	ctx := t.Context()
	good := f.backup(t, f.db, f.base, "logical", "manual", "succeeded")
	valkey, err := f.s.store.CreateService(ctx, NewService{ProjectID: f.project.ID, Name: "Valkey", Kind: "database", Template: "valkey"})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]PreviewSeed{
		"another service's backup":          {{ServiceID: f.db.ID, BackupID: f.backup(t, f.app, f.base, "volume", "manual", "succeeded").ID}},
		"another environment's backup":      {{ServiceID: f.db.ID, BackupID: f.backup(t, f.db, f.other, "logical", "manual", "succeeded").ID}},
		"a base backup":                     {{ServiceID: f.db.ID, BackupID: f.backup(t, f.db, f.base, "base", "manual", "succeeded").ID}},
		"a failed backup":                   {{ServiceID: f.db.ID, BackupID: f.backup(t, f.db, f.base, "logical", "manual", "failed").ID}},
		"a backup that does not exist":      {{ServiceID: f.db.ID, BackupID: uuid.New()}},
		"an app":                            {{ServiceID: f.app.ID, BackupID: good.ID}},
		"two seeds for one database":        {{ServiceID: f.db.ID, BackupID: good.ID}, {ServiceID: f.db.ID, BackupID: good.ID}},
		"a database Servera cannot restore": {{ServiceID: valkey.ID, BackupID: f.backup(t, valkey, f.base, "logical", "manual", "succeeded").ID}},
	}
	for name, seeds := range cases {
		if err := f.s.checkSeeds(ctx, f.project.ID, f.base.ID, seeds); err == nil {
			t.Errorf("%s: accepted, want an error", name)
		}
	}
	if err := f.s.checkSeeds(ctx, f.project.ID, f.base.ID, []PreviewSeed{{ServiceID: f.db.ID, BackupID: good.ID}}); err != nil {
		t.Errorf("a succeeded logical backup of the base's database: %v", err)
	}
	if err := f.s.checkSeeds(ctx, f.project.ID, f.base.ID, nil); err != nil {
		t.Errorf("no seeds: %v", err)
	}
}

func TestExpiredBackupsKeepsChosenSeed(t *testing.T) {
	t.Parallel()
	f := newSeedFixture(t)
	ctx := t.Context()
	old := f.backup(t, f.db, f.base, "logical", "schedule", "succeeded")
	if _, err := f.s.store.db.Exec(ctx, `UPDATE backups SET created_at = now() - interval '30 days' WHERE id=$1`, old.ID); err != nil {
		t.Fatal(err)
	}
	// A newer one, so the old one is not the newest successful backup, which always stays.
	f.backup(t, f.db, f.base, "logical", "schedule", "succeeded")
	expired := func() bool {
		bs, err := f.s.store.ExpiredBackups(ctx)
		if err != nil {
			t.Fatalf("expired backups: %v", err)
		}
		for _, b := range bs {
			if b.ID == old.ID {
				return true
			}
		}
		return false
	}
	if !expired() {
		t.Fatal("a 30-day-old scheduled backup is not expired")
	}
	ps := PreviewSettings{Enabled: true, Seeds: []PreviewSeed{{ServiceID: f.db.ID, BackupID: old.ID}}}
	if err := f.s.store.setPreviewSettings(ctx, f.project.ID, ps); err != nil {
		t.Fatal(err)
	}
	if expired() {
		t.Error("the backup chosen as a preview seed is pruned")
	}
}

func TestSeedRunStore(t *testing.T) {
	t.Parallel()
	f := newSeedFixture(t)
	ctx := t.Context()
	env := f.other
	run := SeedRun{EnvironmentID: env.ID, ProjectID: f.project.ID, Apps: []uuid.UUID{f.app.ID}, Databases: []SeedState{
		{ServiceID: f.db.ID, ServiceName: "Postgres", BackupID: uuid.New(), State: "pending"},
	}}
	if err := f.s.store.createSeedRun(ctx, run); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := f.s.store.seedRun(ctx, env.ID)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(got.Databases) != 1 || got.Databases[0].State != "pending" || len(got.Apps) != 1 || got.Apps[0] != f.app.ID || got.AppsQueued {
		t.Fatalf("read back %+v, want what was written", got)
	}
	unfinished := func() bool {
		ids, err := f.s.store.unfinishedSeedRuns(ctx)
		if err != nil {
			t.Fatalf("unfinished: %v", err)
		}
		for _, id := range ids {
			if id == env.ID {
				return true
			}
		}
		return false
	}
	if !unfinished() {
		t.Error("a new run is not listed as unfinished")
	}
	if _, err := f.s.store.updateSeedRun(ctx, env.ID, func(r *SeedRun) error {
		r.Databases[0].State, r.Databases[0].Detail = "done", ""
		return nil
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if got, _ := f.s.store.seedRun(ctx, env.ID); got.Databases[0].State != "done" {
		t.Errorf("state after update = %q, want done", got.Databases[0].State)
	}
	now := time.Now()
	if _, err := f.s.store.updateSeedRun(ctx, env.ID, func(r *SeedRun) error { r.AppsQueued, r.FinishedAt = true, &now; return nil }); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if unfinished() {
		t.Error("a finished run is listed as unfinished")
	}
	if err := f.s.store.RemoveEnvironment(ctx, env.ID); err != nil {
		t.Fatalf("remove environment: %v", err)
	}
	if _, err := f.s.store.seedRun(ctx, env.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a deleted environment's run: err = %v, want ErrNotFound", err)
	}
}

// Each seed's result is in the project's workspace audit log, as the system's doing.
func TestFinishSeedsAuditsInTheWorkspace(t *testing.T) {
	t.Parallel()
	f := newSeedFixture(t)
	ctx := t.Context()
	f.s.hub = newHub(f.s)
	run := SeedRun{EnvironmentID: f.other.ID, ProjectID: f.project.ID, Databases: []SeedState{
		{ServiceID: f.db.ID, ServiceName: "Postgres", BackupID: uuid.New(), State: "done"},
	}}
	if err := f.s.store.createSeedRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	f.s.finishSeeds(ctx, f.other.ID)
	var ws, actor *uuid.UUID
	if err := f.s.store.db.QueryRow(ctx, `SELECT workspace_id, actor_id FROM audit_log WHERE action='preview.seed'`).Scan(&ws, &actor); err != nil {
		t.Fatalf("no preview.seed entry: %v", err)
	}
	if want := f.project.WorkspaceID; ws == nil || *ws != want {
		t.Errorf("workspace = %v, want the project's %v", ws, want)
	}
	if actor != nil {
		t.Errorf("actor = %v, want none (the system)", actor)
	}
	if r, _ := f.s.store.seedRun(ctx, f.other.ID); r == nil || r.FinishedAt == nil || !r.AppsQueued {
		t.Errorf("run after finishing: %+v", r)
	}
}

// While a preview's seeds restore, a push to the pull request must not deploy its apps: their
// auto-deploy is held and given back when the seeds are done (ADR 0087).
func TestSeedsHoldAutoDeployUntilDone(t *testing.T) {
	t.Parallel()
	f := newSeedFixture(t)
	ctx := t.Context()
	f.s.hub = newHub(f.s)
	inst, err := f.s.store.GetInstance(ctx, f.app.ID, f.other.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg := inst.Config
	cfg.Source.AutoDeploy = true
	if err := f.s.store.UpdateInstanceConfig(ctx, f.app.ID, f.other.ID, cfg); err != nil {
		t.Fatal(err)
	}
	autoDeploy := func() bool {
		inst, err := f.s.store.GetInstance(ctx, f.app.ID, f.other.ID)
		if err != nil {
			t.Fatal(err)
		}
		return inst.Config.Source.AutoDeploy
	}
	held := f.s.holdAutoDeploy(ctx, f.other.ID, []Service{f.app, f.db})
	if len(held) != 1 || held[0] != f.app.ID || autoDeploy() {
		t.Fatalf("held %v, autoDeploy %v; want the app held and off", held, autoDeploy())
	}
	run := SeedRun{EnvironmentID: f.other.ID, ProjectID: f.project.ID, Apps: []uuid.UUID{f.app.ID}, HeldAutoDeploy: held}
	if err := f.s.store.createSeedRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	f.s.finishSeeds(ctx, f.other.ID)
	if !autoDeploy() {
		t.Error("auto-deploy is still off after the seeds finished")
	}
}

// An unfinished run without a runner in this process (a restart, or a runner stopped by a
// database error) is picked up again; one whose runner is busy is left alone.
func TestResumeSeeds(t *testing.T) {
	t.Parallel()
	f := newSeedFixture(t)
	ctx := t.Context()
	f.s.hub = newHub(f.s)
	run := SeedRun{EnvironmentID: f.other.ID, ProjectID: f.project.ID, Databases: []SeedState{
		{ServiceID: f.db.ID, ServiceName: "Postgres", BackupID: uuid.New(), State: "restoring"},
	}}
	if err := f.s.store.createSeedRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	seeding.Store(f.other.ID, true)
	f.s.resumeSeeds(ctx)
	if r, _ := f.s.store.seedRun(ctx, f.other.ID); r.Databases[0].State != "restoring" {
		t.Errorf("a run with a busy runner was changed: %+v", r.Databases[0])
	}
	seeding.Delete(f.other.ID)
	f.s.resumeSeeds(ctx)
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, _ := f.s.store.seedRun(ctx, f.other.ID)
		if r.FinishedAt != nil {
			if r.Databases[0].State != "failed" || !r.AppsQueued {
				t.Errorf("resumed run: %+v", r)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the run was not resumed: %+v", r)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// seedNodes gives the fixture's server a hub and three servers: a and b take work, h is behind a
// router. It returns a function that sets which of them are online.
func (f *seedFixture) seedNodes(t *testing.T) (a, b, h Node, online func(ids ...uuid.UUID)) {
	t.Helper()
	ctx := t.Context()
	mk := func(name string, public bool) Node {
		n, err := f.s.store.CreateNode(ctx, name, hashToken(name), public)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.s.store.SetNodeSchedulable(ctx, n.ID, true); err != nil {
			t.Fatal(err)
		}
		n, _ = f.s.store.GetNode(ctx, n.ID)
		return n
	}
	f.s.hub = newHub(f.s)
	a, b, h = mk("node-a", true), mk("node-b", true), mk("node-h", false)
	online = func(ids ...uuid.UUID) {
		f.s.hub.mu.Lock()
		defer f.s.hub.mu.Unlock()
		clear(f.s.hub.agents)
		for _, id := range ids {
			f.s.hub.agents[id] = &agentConn{nodeID: id, connected: time.Now(), pending: map[string]*pendingRequest{}}
		}
	}
	return a, b, h, online
}

// backupOn makes a finished logical backup of the fixture's database taken on a server.
func (f seedFixture) backupOn(t *testing.T, node Node) Backup {
	t.Helper()
	b := f.backup(t, f.db, f.base, "logical", "manual", "succeeded")
	if err := f.s.store.SetBackupRunning(t.Context(), b.ID, node.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.store.FinishBackup(t.Context(), b.ID, "succeeded", "", "/backups/x", "abc", 10); err != nil {
		t.Fatal(err)
	}
	b, _ = f.s.store.GetBackup(t.Context(), b.ID)
	return b
}

func TestPlaceSeedsOnTheBackupsServer(t *testing.T) {
	t.Parallel()
	f := newSeedFixture(t)
	ctx := t.Context()
	a, b, h, online := f.seedNodes(t)
	cases := []struct {
		name   string
		on     Node
		online []uuid.UUID
		want   *uuid.UUID
	}{
		{"its server is online and takes work", b, []uuid.UUID{a.ID, b.ID}, &b.ID},
		{"its server is offline", b, []uuid.UUID{a.ID}, nil},
		{"its server is behind a router", h, []uuid.UUID{a.ID, h.ID}, nil},
	}
	for _, c := range cases {
		env, err := f.s.store.CreateEnvironment(ctx, f.project.ID, "pr-"+c.on.Name+fmt.Sprint(len(c.online)), &f.base.ID)
		if err != nil {
			t.Fatal(err)
		}
		online(c.online...)
		bk := f.backupOn(t, c.on)
		f.s.placeSeeds(ctx, env.ID, []SeedState{{ServiceID: f.db.ID, BackupID: bk.ID, State: "pending"}})
		inst, err := f.s.store.GetInstance(ctx, f.db.ID, env.ID)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case c.want == nil && inst.NodeID != nil:
			t.Errorf("%s: placed on %s, want left to the scheduler", c.name, *inst.NodeID)
		case c.want != nil && (inst.NodeID == nil || *inst.NodeID != *c.want):
			t.Errorf("%s: placed on %v, want %s", c.name, inst.NodeID, *c.want)
		}
	}
}

func TestUnreachableSeedSaysWhy(t *testing.T) {
	t.Parallel()
	f := newSeedFixture(t)
	ctx := t.Context()
	a, b, h, online := f.seedNodes(t)
	onB, onH := f.backupOn(t, b), f.backupOn(t, h)

	online(a.ID, b.ID)
	if err := f.s.unreachableSeed(ctx, onB, b.ID); err != nil {
		t.Errorf("restoring on the backup's own server: %v", err)
	}
	if err := f.s.unreachableSeed(ctx, onB, a.ID); err == nil || err.Error() != "its backup is on node-b, and the database started on another server; there is no off-site copy" {
		t.Errorf("database on another server: %v", err)
	}
	online(a.ID)
	if err := f.s.unreachableSeed(ctx, onB, a.ID); err == nil || err.Error() != "its backup is on node-b, which is offline, and there is no off-site copy" {
		t.Errorf("backup's server offline: %v", err)
	}
	online(a.ID, h.ID)
	if err := f.s.unreachableSeed(ctx, onH, a.ID); err == nil || err.Error() != "its backup is on node-h, which takes no new services, and there is no off-site copy" {
		t.Errorf("backup's server behind a router: %v", err)
	}
}
