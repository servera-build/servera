package server

import (
	"strings"
	"testing"
	"time"

	"github.com/servera-build/servera/internal/catalog"

	"github.com/servera-build/servera/internal/protocol"
)

func TestMySQLImageProblem(t *testing.T) {
	p := func(flavor, version, dataFlavor, dataVersion string) protocol.MySQLProbeResult {
		return protocol.MySQLProbeResult{Flavor: flavor, Version: version, DataFlavor: dataFlavor, DataVersion: dataVersion}
	}
	for _, c := range []struct {
		name    string
		probe   protocol.MySQLProbeResult
		want    string // a part of the error, "" for none
		upgrade bool
	}{
		{"a new volume", p("mysql", "9.7.4", "", ""), "", false},
		{"the same release", p("mysql", "9.7.4", "mysql", "9.7.2"), "", false},
		{"a patch release back", p("mysql", "8.4.11", "mysql", "8.4.13"), "", false},
		{"the next LTS", p("mysql", "9.7.4", "mysql", "8.4.13"), "", true},
		{"two LTS releases at once", p("mysql", "9.7.4", "mysql", "8.0.40"), "Upgrade to 8.4 first", false},
		{"an innovation release to its LTS", p("mysql", "9.7.4", "mysql", "9.3.0"), "", true},
		{"back to an older release", p("mysql", "8.4.13", "mysql", "9.7.4"), "cannot go back", false},
		{"MySQL data, MariaDB image", p("mariadb", "12.3.4", "mysql", "8.4.13"), "neither can open", false},
		{"MariaDB data, MySQL image", p("mysql", "9.7.4", "mariadb", "11.8.10"), "neither can open", false},
		{"MariaDB up several releases", p("mariadb", "12.3.4", "mariadb", "10.11.20"), "", true},
		{"MariaDB back", p("mariadb", "11.8.10", "mariadb", "12.3.4"), "cannot go back", false},
		{"MySQL without a recorded version", p("mysql", "9.7.4", "mysql", ""), "", false},
	} {
		err := mysqlImageProblem("example:1", c.probe)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: unexpected %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: got %v, want …%s…", c.name, err, c.want)
		}
		if c.want == "" && mysqlUpgrade(c.probe) != c.upgrade {
			t.Errorf("%s: upgrade = %v", c.name, !c.upgrade)
		}
	}
}

func TestMySQLVersionOf(t *testing.T) {
	for raw, want := range map[string]string{"8.4.13": "8.4.13", "12.3.4-MariaDB-ubu2404": "12.3.4", "9.7.4-commercial": "9.7.4"} {
		if got := mysqlVersionOf(raw); got != want {
			t.Errorf("%q: %q", raw, got)
		}
	}
	if mysqlUpgradeLimit("8.4") != "9.7" || mysqlUpgradeLimit("8.0") != "8.4" || mysqlUpgradeLimit("9.7") != "" || mysqlUpgradeLimit("9.3") != "9.7" {
		t.Fatal("LTS steps")
	}
}

func TestImportSeries(t *testing.T) {
	my, _ := templateByKey("mysql")
	ma, _ := templateByKey("mariadb")
	rd, _ := templateByKey("redis")
	mo, _ := templateByKey("mongo")
	pg, _ := templateByKey("postgres")
	for _, c := range []struct {
		t     Template
		image string
		want  string
	}{
		{my, "mysql:8", "8.4"}, {my, "mysql:8.0.36", "8.4"}, {my, "mysql:9.1", "9.7"}, {my, "mysql", "9.7"},
		{my, "mysql:latest", "9.7"}, {my, "mysql:5.7", "8.4"}, {my, "docker.io/library/mysql:8@sha256:abc", "8.4"},
		{my, "registry:5000/mysql", "9.7"}, {ma, "mariadb:10.6", "10.11"}, {ma, "mariadb:11", "11.8"},
		{ma, "mariadb:lts", "12.3"}, {ma, "mariadb:13", "12.3"},
		// Railway's redis:8.2 stays 8.2; a newer series is never moved to an older one.
		{rd, "redis:8.2", "8.2"}, {rd, "redis:8.12.1-alpine", "8.12"}, {rd, "redis:8", "8.12"}, {rd, "redis:7.2", "8.2"},
		{rd, "redis", "8.2"},
		{mo, "mongo:8", "8.3"}, {mo, "mongo:8.0.12", "8.0"}, {mo, "mongo:7", "7.0"}, {mo, "mongo:8.2", "8.3"}, {mo, "mongo:4.4", "7.0"}, {mo, "mongo", "9.0"},
		{mo, "mongo:7-jammy", "7.0"}, {mo, "mongo:8-noble", "8.3"}, {mo, "mongo:latest", "9.0"}, {my, "mysql:8-debian", "8.4"},
		{pg, "postgres:17-alpine", "17"}, {pg, "postgis/postgis:16-3.4", "16"}, {pg, "pgvector/pgvector:pg16", "16"},
		{pg, "pgvector/pgvector:0.8.0-pg17", "17"}, {pg, "timescale/timescaledb:2.17.2-pg17", "17"}, {pg, "timescale/timescaledb-ha:pg16", "16"},
	} {
		if got := importSeries(c.t, c.image); got != c.want {
			t.Errorf("%s: %s, want %s", c.image, got, c.want)
		}
	}
}

// The defaults in code are the catalog's first offered series (ADR 0029).
func TestCatalogDefaults(t *testing.T) {
	for engine, want := range map[string]string{"postgres": pgLatest, "mysql": mysqlLatest, "mariadb": mariadbLatest, "valkey": valkeyLatest, "redis": redisLatest, "mongo": mongoLatest} {
		if got := catalog.Offered(engine); len(got) == 0 || got[0] != want {
			t.Errorf("%s: catalog offers %v first, the code's default is %s", engine, got, want)
		}
	}
	for _, e := range []string{"postgres", "mysql", "mariadb", "valkey", "redis", "mongo"} {
		for _, v := range catalog.Offered(e) {
			if _, ok := catalog.SupportOf(e, v, time.Now()); !ok {
				t.Errorf("%s %s is offered but has no cycle in the catalog", e, v)
			}
		}
	}
}
