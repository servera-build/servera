package server

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// sharing is a project with web, whose volume uploads others can use, and worker.
type sharing struct {
	store       *Store
	project     Project
	env         Environment
	web, worker Service
	uploads     Volume
}

func newSharing(t *testing.T) sharing {
	t.Helper()
	s := newTestStore(t)
	f := sharing{store: s}
	ctx := t.Context()
	_, ws, err := s.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	if f.project, f.env, err = s.CreateProject(ctx, ws.ID, "Shop", ""); err != nil {
		t.Fatal(err)
	}
	for name, sv := range map[string]*Service{"web": &f.web, "worker": &f.worker} {
		if *sv, err = s.CreateService(ctx, NewService{ProjectID: f.project.ID, Kind: "app", Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if f.uploads, err = s.CreateVolume(ctx, f.project.ID, f.env.ID, f.web.ID, "uploads", "/srv/uploads"); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestSharedVolumeIsListedForEveryServiceThatUsesIt(t *testing.T) {
	f := newSharing(t)
	s, ctx := f.store, t.Context()
	own, err := s.CreateVolume(ctx, f.project.ID, f.env.ID, f.worker.ID, "cache", "/cache")
	if err != nil {
		t.Fatal(err)
	}
	if f.uploads.Users != nil {
		t.Fatalf("a volume of one service names no users: %+v", f.uploads.Users)
	}
	got, err := s.AttachVolume(ctx, f.uploads.ID, f.worker.ID, "/data")
	if err != nil {
		t.Fatal(err)
	}
	if got.MountPath != "/data" || !got.ownedBy(f.web.ID) || got.since.IsZero() {
		t.Fatalf("listed for the worker, at its path, and still web's: %+v", got)
	}

	paths := func(vols []Volume, err error) (out []string) {
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range vols {
			out = append(out, v.ID.String()+v.MountPath)
		}
		return out
	}
	// Its own come first, although the shared one is older: what it mounts today keeps its order.
	want := []string{own.ID.String() + "/cache", f.uploads.ID.String() + "/data"}
	if got := paths(s.ServiceVolumes(ctx, f.worker.ID, f.env.ID)); !slices.Equal(got, want) {
		t.Fatalf("the worker mounts %v, want %v", got, want)
	}
	if got := paths(s.OwnVolumes(ctx, f.worker.ID, f.env.ID)); !slices.Equal(got, want[:1]) {
		t.Fatalf("the worker owns %v", got)
	}
	web, err := s.ServiceVolumes(ctx, f.web.ID, f.env.ID)
	if err != nil || len(web) != 1 || web[0].MountPath != "/srv/uploads" {
		t.Fatalf("web keeps its volume at its path: %+v, %v", web, err)
	}
	if u := web[0].Users; len(u) != 2 || u[0].ServiceID != f.web.ID || u[1].ServiceID != f.worker.ID || u[1].MountPath != "/data" {
		t.Fatalf("both users, the owner first: %+v", u)
	}
	all, err := s.ListVolumes(ctx, f.env.ID)
	if err != nil || len(all) != 2 {
		t.Fatalf("a shared volume is one volume: %+v, %v", all, err)
	}

	if _, err := s.AttachVolume(ctx, f.uploads.ID, f.worker.ID, "/again"); !errors.Is(err, ErrConflict) {
		t.Fatalf("once is enough: %v", err)
	}
	if _, err := s.AttachVolume(ctx, f.uploads.ID, f.web.ID, "/again"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("not with its own service: %v", err)
	}
	if err := s.DetachVolume(ctx, f.uploads.ID, f.worker.ID); err != nil {
		t.Fatal(err)
	}
	if got := paths(s.ServiceVolumes(ctx, f.worker.ID, f.env.ID)); !slices.Equal(got, want[:1]) {
		t.Fatalf("taken away again: %v", got)
	}
	if err := s.DetachVolume(ctx, f.uploads.ID, f.web.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a service's own volume is not taken away like that: %v", err)
	}
}

func TestACopiedEnvironmentSharesItsOwnVolumes(t *testing.T) {
	f := newSharing(t)
	s, ctx := f.store, t.Context()
	if _, err := s.AttachVolume(ctx, f.uploads.ID, f.worker.ID, "/data"); err != nil {
		t.Fatal(err)
	}
	staging, err := s.CreateEnvironment(ctx, f.project.ID, "staging", &f.env.ID)
	if err != nil {
		t.Fatal(err)
	}
	mounted, err := s.EnvironmentsVolumes(ctx, []uuid.UUID{staging.ID})
	if err != nil {
		t.Fatal(err)
	}
	web, worker := mounted[[2]uuid.UUID{f.web.ID, staging.ID}], mounted[[2]uuid.UUID{f.worker.ID, staging.ID}]
	if len(web) != 1 || len(worker) != 1 || web[0].ID != worker[0].ID || worker[0].MountPath != "/data" {
		t.Fatalf("both use one volume in the copy: %+v and %+v", web, worker)
	}
	if web[0].ID == f.uploads.ID {
		t.Fatal("the copy writes into production's volume")
	}
}

func TestADeletedServiceIsNoUserOfAVolume(t *testing.T) {
	f := newSharing(t)
	s, ctx := f.store, t.Context()
	if _, err := s.AttachVolume(ctx, f.uploads.ID, f.worker.ID, "/data"); err != nil {
		t.Fatal(err)
	}
	if err := s.SoftDeleteService(ctx, f.worker.ID, nil); err != nil {
		t.Fatal(err)
	}
	web, err := s.ServiceVolumes(ctx, f.web.ID, f.env.ID)
	if err != nil || len(web) != 1 || web[0].Users != nil {
		t.Fatalf("web has its volume to itself again: %+v, %v", web, err)
	}
}
