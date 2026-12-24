package server

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/protocol"
)

// The log line says what a copy verified, and says so plainly when the two sides differ.
func TestCountsSummary(t *testing.T) {
	same := countsSummary("postgres", "Railway", []protocol.ImportCount{{Name: "public.users", Source: 3, Target: 3}, {Name: "public.orders", Source: 10, Target: 10}})
	if same != "✔ Verified 2 tables, 13 rows: the same as on Railway" {
		t.Errorf("same: %q", same)
	}
	differ := countsSummary("mongo", "Railway", []protocol.ImportCount{{Name: "shop.orders", Source: 5, Target: 4}})
	if !strings.HasPrefix(differ, "✖ Verified 1 collection, 4 documents: 1 differ from Railway: shop.orders (5 on Railway, 4 here)") {
		t.Errorf("differ: %q", differ)
	}
	unknown := countsSummary("redis", "Railway", []protocol.ImportCount{{Name: "keys", Source: -1, Target: 7}})
	if unknown != "Verified 1 database, 7 keys: 1 could not be counted on both sides." {
		t.Errorf("unknown: %q", unknown)
	}
	if countsSummary("postgres", "Railway", nil) != "" {
		t.Error("an older agent's copy (no counts) says nothing")
	}
}

// The move records each environment's services, and which databases can be copied again.
func TestNewMigration(t *testing.T) {
	prod, dev := Environment{ID: uuid.New(), Name: "production"}, Environment{ID: uuid.New(), Name: "development"}
	web, pg, mysql := Service{ID: uuid.New(), Name: "web"}, Service{ID: uuid.New(), Name: "Postgres"}, Service{ID: uuid.New(), Name: "MySQL"}
	plan := &ImportPlan{ProjectName: "Shop", Environments: []*ImportEnvPlan{
		{SourceID: "rw-prod", Name: "production", Services: []ImportServicePlan{
			{SourceID: "rw-web", Kind: "app"}, {SourceID: "rw-pg", Kind: "database", Template: "postgres", DataCopy: true}, {SourceID: "rw-mysql", Kind: "database", Template: "mysql", DataCopy: true},
		}},
		{SourceID: "rw-dev", Name: "development", Services: []ImportServicePlan{{SourceID: "rw-web", Kind: "app"}}},
	}}
	res := &ImportResult{Project: Project{ID: uuid.New()}, Environments: []Environment{prod, dev},
		services: map[string]Service{"rw-web": web, "rw-pg": pg, "rw-mysql": mysql}}
	m := &Migration{Source: sourceRailway, SourceProjectID: "rw-project"}
	m.record(plan, res, uuid.New())
	if m.SourceProjectName != "Shop" || len(m.Environments) != 2 {
		t.Fatalf("migration: %+v", m)
	}
	p := m.Environments[0]
	if p.EnvironmentID != prod.ID || p.SourceID != "rw-prod" || len(p.Services) != 3 {
		t.Fatalf("production: %+v", p)
	}
	engines := []string{}
	for _, s := range p.Services {
		engines = append(engines, s.Name+":"+s.Engine)
	}
	if got := strings.Join(engines, ","); got != "web:,Postgres:postgres,MySQL:mysql" {
		t.Errorf("engines: %s", got)
	}
	if d := m.Environments[1]; d.EnvironmentID != dev.ID || len(d.Services) != 1 || d.Services[0].ServiceID != web.ID {
		t.Errorf("development: %+v", d)
	}
}

// Copying again is refused while traffic moves or has moved here.
func TestMigrationSwitching(t *testing.T) {
	for state, want := range map[string]bool{"running": true, "switched": true, "moving-back": true, "failed": false, "moved-back": false} {
		e := MigrationEnv{Cutover: &Cutover{State: state}}
		if e.switching() != want {
			t.Errorf("%s: switching = %v", state, !want)
		}
	}
	if (&MigrationEnv{}).switching() {
		t.Error("no cutover yet")
	}
}

// A switch does its steps in order, and takes over what an earlier one could not put back.
func TestNewCutover(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	plan := &CutoverPlan{Apps: []string{"web"}, Databases: []string{"db"}, Domains: []CutoverPlanDomain{
		{DomainID: a, Hostname: "a.example.test", Mode: "here"},
		{DomainID: b, Hostname: "b.example.test", Mode: "cloudflare", Plan: &CloudflarePlan{Hash: "h"}},
		{DomainID: c, Hostname: "c.example.test", Mode: "manual"},
	}}
	in := cutoverRequest{Pause: true, Hashes: map[string]string{b.String(): "h"}}
	did := func(co *Cutover) string {
		var out []string
		for _, st := range co.Steps {
			out = append(out, st.ID)
		}
		for _, d := range co.Domains {
			out = append(out, d.Hostname)
		}
		return strings.Join(append(out, co.Stopped...), " ")
	}

	co, err := newCutover(plan, nil, in)
	if err != nil || did(co) != "pause copy dns certificate b.example.test c.example.test" {
		t.Errorf("%v %v", did(co), err)
	}
	failed := &Cutover{State: "failed", Stopped: []string{"deployment"}, Domains: []CutoverDomain{{DomainID: a, Hostname: "a.example.test", Mode: "cloudflare", Proxy: true, Switched: true}}}
	if co, err = newCutover(plan, failed, in); err != nil || did(co) != "pause copy dns certificate proxy a.example.test b.example.test c.example.test deployment" {
		t.Errorf("after a failure: %v %v", did(co), err)
	}
	failed.State = "moved-back"
	if co, err = newCutover(plan, failed, in); err != nil || len(co.Stopped) != 0 || len(co.Domains) != 2 {
		t.Errorf("after a Move Back: %v %v", did(co), err)
	}
	in.Hashes = nil
	if _, err = newCutover(plan, nil, in); err == nil {
		t.Error("switched to records nobody reviewed")
	}
}
