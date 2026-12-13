package server

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/tayfunerbilen/servera/internal/compose"
)

func TestDatabaseVariables(t *testing.T) {
	pg, _ := templateByKey("postgres")
	base := pg.variables("db")
	got := databaseVariables("postgres", "db", base, map[string]string{
		"POSTGRES_USER": "app", "POSTGRES_PASSWORD": "s3cretpw", "PGDATA": "/elsewhere", "POSTGRES_HOST_AUTH_METHOD": "trust", "TZ": "UTC",
	})
	if got["POSTGRES_USER"] != "app" || got["POSTGRES_DB"] != "app" || got["PGUSER"] != "app" || got["PGDATABASE"] != "app" {
		t.Errorf("the database is named after its user, and the derived names follow: %v", got)
	}
	if got["POSTGRES_PASSWORD"] != "s3cretpw" || got["TZ"] != "UTC" || got["PGDATA"] == "/elsewhere" || got["POSTGRES_HOST_AUTH_METHOD"] != "" {
		t.Errorf("the file's password and settings, Servera's data directory, never trust: %v", got)
	}
	if got["DATABASE_URL"] != "postgresql://app:${{db.POSTGRES_PASSWORD}}@${{db.SERVERA_PRIVATE_DOMAIN}}:5432/app" {
		t.Errorf("DATABASE_URL: %s", got["DATABASE_URL"])
	}
	// No credentials in the file: the generated password stays, and the official defaults apply.
	got = databaseVariables("postgres", "db", pg.variables("db"), map[string]string{"POSTGRES_PASSWORD": ""})
	if got["POSTGRES_PASSWORD"] == "" || got["POSTGRES_USER"] != "postgres" || got["POSTGRES_DB"] != "postgres" {
		t.Errorf("defaults: %v", got)
	}

	my, _ := templateByKey("mariadb")
	got = databaseVariables("mariadb", "maria", my.variables("maria"), map[string]string{
		"MARIADB_ROOT_PASSWORD": "rootpw123", "MARIADB_DATABASE": "wp", "MARIADB_ALLOW_EMPTY_ROOT_PASSWORD": "yes",
	})
	if got["MYSQL_ROOT_PASSWORD"] != "rootpw123" || got["MYSQL_DATABASE"] != "wp" || got["MYSQLDATABASE"] != "wp" ||
		got["MARIADB_ALLOW_EMPTY_ROOT_PASSWORD"] != "" || got["MARIADB_ROOT_PASSWORD"] != "" {
		t.Errorf("MariaDB's names become the template's: %v", got)
	}
}

func TestExposedPort(t *testing.T) {
	if p := exposedPort(map[string]struct{}{"8080/tcp": {}, "53/udp": {}, "9000/tcp": {}}); p != 8080 {
		t.Errorf("lowest TCP port: %d", p)
	}
	if p := exposedPort(nil); p != 0 {
		t.Errorf("none: %d", p)
	}
}

// A Compose service with an x-servera name keeps its Compose name as its slug: the name other
// services reach it by on the private network (#89).
func TestComposeServiceKeepsComposeNameAsSlug(t *testing.T) {
	plan, err := compose.Parse(context.Background(), []byte(`
services:
  web:
    image: example/web:1
    x-servera: {name: "My Web"}
    ports: ["8080:8080"]
  worker:
    image: example/worker:1
    command: wget http://web:8080/
`), nil, compose.Options{Offered: offeredVersions})
	if err != nil {
		t.Fatal(err)
	}
	for _, cs := range plan.Services {
		if cs.Name != "web" {
			continue
		}
		ns, err := (&Server{}).composeService(uuid.New(), cs)
		if err != nil {
			t.Fatal(err)
		}
		if ns.Name != "My Web" || ns.Slug != "web" {
			t.Errorf("the card is named after its title, the slug after its Compose name: name %q, slug %q", ns.Name, ns.Slug)
		}
		return
	}
	t.Fatal("no web service in the plan")
}
