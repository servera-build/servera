package agent

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/servera-build/servera/internal/dbengine"
)

// What the facts promise, the agent can do.
func TestImportCommandPerEngine(t *testing.T) {
	for _, engine := range []string{dbengine.Postgres, dbengine.MySQL, dbengine.Redis, dbengine.Mongo} {
		if _, err := importCommand(engine); (err == nil) != dbengine.Of(engine).ImportFromURL {
			t.Errorf("%s: import error %v, facts %+v", engine, err, dbengine.Of(engine))
		}
	}
}

// The source's roles arrive whatever its superuser is called: PostgreSQL 16 and later write down who
// granted a membership, and take only a grantor that may grant it. So do those of a dump (ADR 0123).
func TestPostgresImportRoles(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	for name, script := range map[string]string{
		"pg_dumpall": `cat <<'SQL'
-- Roles
CREATE ROLE postgres;
ALTER ROLE postgres WITH SUPERUSER;
CREATE ROLE "a b";
CREATE ROLE servera_reader;
ALTER ROLE servera_reader WITH LOGIN BYPASSRLS PASSWORD 'SCRAM-SHA-256$x';
GRANT pg_read_all_data TO servera_reader WITH INHERIT TRUE GRANTED BY postgres;
GRANT "a b" TO servera_reader WITH ADMIN OPTION, INHERIT TRUE GRANTED BY "the ""boss""";
GRANT pg_monitor TO "a b";
SQL`,
		"pg_dump": `echo "SELECT 1;"`,
		"psql":    `case "$*" in *-At*) ;; *) cat >"$LOADED" ;; esac`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	loaded := filepath.Join(dir, "loaded.sql")
	run := func(script string) []byte {
		cmd := exec.Command(bash, "-c", script)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "LOADED="+loaded, "SOURCE_URL=postgres://x/app",
			"POSTGRES_USER=umami", "POSTGRES_PASSWORD=x", "POSTGRES_DB=umami")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return out
	}
	check := func(what, sql, end string) {
		var got []string
		for _, l := range strings.Split(sql, "\n") {
			if strings.HasPrefix(l, "GRANT") {
				got = append(got, l)
			}
		}
		want := []string{"GRANT pg_read_all_data TO servera_reader WITH INHERIT TRUE;", `GRANT "a b" TO servera_reader WITH ADMIN OPTION, INHERIT TRUE;`, `GRANT pg_monitor TO "a b";`}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: got\n%s", what, strings.Join(got, "\n"))
		}
		if !strings.Contains(sql, "CREATE ROLE servera_reader; EXCEPTION") || !strings.Contains(sql, end) {
			t.Errorf("%s:\n%s", what, sql)
		}
	}
	run(postgresImportScript)
	b, err := os.ReadFile(loaded)
	if err != nil {
		t.Fatal(err)
	}
	check("the import", string(b), "COMMIT;")

	_, dump, err := dbengine.Dump(dbengine.Postgres)
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(run(dump)))
	if err != nil {
		t.Fatal(err)
	}
	b, err = io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	check("the dump", string(b), "SELECT 1;")
}
