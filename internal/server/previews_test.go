package server

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPreviewRules(t *testing.T) {
	for _, c := range []struct {
		branch, base, def string
		want              bool
	}{{"main", "main", "main", true}, {"", "main", "main", true}, {"", "dev", "main", false}, {"dev", "main", "main", false}} {
		if got := sameBranch(c.branch, c.base, c.def); got != c.want {
			t.Errorf("sameBranch(%q, %q, %q) = %v", c.branch, c.base, c.def, got)
		}
	}
	if (PreviewSettings{}).limit() != 5 || (PreviewSettings{Limit: 50}).limit() != 20 || (PreviewSettings{Limit: 2}).limit() != 2 {
		t.Error("limits")
	}
}

// A preview names its repository as GitHub's owner/name, or by its clone URL elsewhere (ADR 0045),
// and every way a service may write the same repository is the same one.
func TestRepoKey(t *testing.T) {
	for in, want := range map[string]string{
		"acme/app":                           "acme/app",
		"https://github.com/Acme/App.git":    "Acme/App",
		"https://gitlab.com/g/sub/app.git":   "https://gitlab.com/g/sub/app",
		"https://gitlab.com/g/sub/app":       "https://gitlab.com/g/sub/app",
		"http://gitea.lan:3000/ayse/app.git": "http://gitea.lan:3000/ayse/app",
	} {
		if got, ok := repoKey(in); !ok || got != want {
			t.Errorf("repoKey(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	if _, ok := repoKey("http://example.com/a/b"); ok {
		t.Error("a public plain-http address is not a repository")
	}
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"acme/app", "https://github.com/ACME/app.git", true},
		{"https://gitlab.com/g/app.git", "https://GitLab.com/g/app", true},
		{"https://gitlab.com/g/app", "https://gitlab.com/g/other", false},
		{"acme/app", "https://gitlab.com/acme/app", false},
	} {
		if got := sameRepo(c.a, c.b); got != c.want {
			t.Errorf("sameRepo(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

// With seeds, the databases (and buckets and unseeded databases) deploy first; apps and functions
// wait for the seeds (ADR 0085).
func TestSplitForSeeds(t *testing.T) {
	pg := Service{ID: uuid.New(), Name: "Postgres", Kind: "database"}
	redis := Service{ID: uuid.New(), Name: "Redis", Kind: "database"}
	bucket := Service{ID: uuid.New(), Name: "files", Kind: "bucket"}
	app := Service{ID: uuid.New(), Name: "web", Kind: "app"}
	fn := Service{ID: uuid.New(), Name: "hook", Kind: "function"}
	all := []Service{app, pg, fn, bucket, redis}
	names := func(svcs []Service) []string {
		var out []string
		for _, sv := range svcs {
			out = append(out, sv.Name)
		}
		return out
	}
	now, later := splitForSeeds(all, nil)
	if len(now) != 5 || len(later) != 0 {
		t.Errorf("no seeds: now %v, later %v; want everything now", names(now), names(later))
	}
	now, later = splitForSeeds(all, map[uuid.UUID]bool{pg.ID: true})
	if got := names(now); len(got) != 3 || got[0] != "Postgres" || got[1] != "files" || got[2] != "Redis" {
		t.Errorf("now = %v, want [Postgres files Redis]", got)
	}
	if got := names(later); len(got) != 2 || got[0] != "web" || got[1] != "hook" {
		t.Errorf("later = %v, want [web hook]", got)
	}
}

// A restart interrupts a restore: that database is reported failed, the ones not started stay
// pending, and the run goes on.
func TestMarkInterrupted(t *testing.T) {
	r := &SeedRun{Databases: []SeedState{{ServiceName: "Postgres", State: "restoring"}, {ServiceName: "MySQL", State: "pending"}, {ServiceName: "Mongo", State: "done"}}}
	markInterrupted(r)
	if d := r.Databases[0]; d.State != "failed" || d.Detail != "Interrupted by a restart of Servera; the database may hold part of the backup." {
		t.Errorf("restoring database after restart: %+v", d)
	}
	if r.Databases[1].State != "pending" || r.Databases[2].State != "done" {
		t.Errorf("other databases changed: %+v", r.Databases[1:])
	}
}

// The pull request's comment says where each seeded database's data came from, or why it is empty.
func TestSeedLines(t *testing.T) {
	if got := seedLines(nil, "production"); got != "" {
		t.Errorf("no seeds: %q, want nothing", got)
	}
	at := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		st   SeedState
		want string
	}{
		{SeedState{ServiceName: "Postgres", State: "done", BackupCreatedAt: at}, "Postgres started from a backup of production taken 2026-12-19 14:00 UTC"},
		{SeedState{ServiceName: "Postgres", State: "failed", Detail: "the database did not start in time"}, "Postgres started empty: the database did not start in time"},
		{SeedState{ServiceName: "Postgres", State: "pending"}, "Postgres: restoring its backup"},
		{SeedState{ServiceName: "Postgres", State: "restoring"}, "Postgres: restoring its backup"},
	} {
		if got := seedLines([]SeedState{c.st}, "production"); !strings.Contains(got, c.want) {
			t.Errorf("%s seed: %q, want it to contain %q", c.st.State, got, c.want)
		}
	}
}

// Only seeds that are new or changed are checked when the base stays: a seed whose backup or
// database went away must not lock the rest of the settings (ADR 0085).
func TestSeedsToCheck(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	before := []PreviewSeed{{ServiceID: a, BackupID: b}}
	if got := seedsToCheck(before, before, false); len(got) != 0 {
		t.Errorf("unchanged seeds, same base: %v, want none checked", got)
	}
	changed := []PreviewSeed{{ServiceID: a, BackupID: c}}
	if got := seedsToCheck(before, changed, false); len(got) != 1 || got[0].BackupID != c {
		t.Errorf("a changed seed: %v, want it checked", got)
	}
	if got := seedsToCheck(before, before, true); len(got) != 1 {
		t.Errorf("a new base: %v, want every seed checked", got)
	}
}
