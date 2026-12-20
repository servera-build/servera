package server

import (
	"log/slog"
	"testing"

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
	cases := map[string][]PreviewSeed{
		"another service's backup":     {{ServiceID: f.db.ID, BackupID: f.backup(t, f.app, f.base, "volume", "manual", "succeeded").ID}},
		"another environment's backup": {{ServiceID: f.db.ID, BackupID: f.backup(t, f.db, f.other, "logical", "manual", "succeeded").ID}},
		"a base backup":                {{ServiceID: f.db.ID, BackupID: f.backup(t, f.db, f.base, "base", "manual", "succeeded").ID}},
		"a failed backup":              {{ServiceID: f.db.ID, BackupID: f.backup(t, f.db, f.base, "logical", "manual", "failed").ID}},
		"a backup that does not exist": {{ServiceID: f.db.ID, BackupID: uuid.New()}},
		"an app":                       {{ServiceID: f.app.ID, BackupID: good.ID}},
		"two seeds for one database":   {{ServiceID: f.db.ID, BackupID: good.ID}, {ServiceID: f.db.ID, BackupID: good.ID}},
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
