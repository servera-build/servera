//go:build linux

package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/agent"
	"github.com/servera-build/servera/internal/dbengine"
	"github.com/servera-build/servera/internal/protocol"
)

// TestMoveDataDocker runs the real command on a Docker with containers as Dokploy runs them, and puts
// what it sends in place with the agent's own code. SERVERA_TEST_MOVE_DOCKER is the agent's image; it
// needs root and a Docker whose containers may come and go.
func TestMoveDataDocker(t *testing.T) {
	image := os.Getenv("SERVERA_TEST_MOVE_DOCKER")
	if image == "" {
		t.Skip("set SERVERA_TEST_MOVE_DOCKER")
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	cli, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	rt := agent.NewRuntime(cli, slog.New(slog.DiscardHandler), nil)
	const pg = `-U shop -d shop -v ON_ERROR_STOP=1 -XAtc`
	const my = `export MYSQL_PWD="${MYSQL_ROOT_PASSWORD:-$MARIADB_ROOT_PASSWORD}"; $(command -v mysql || command -v mariadb) -u root -N -B -e`
	const asOther = `MYSQL_PWD=r $(command -v mysql || command -v mariadb) -h 127.0.0.1 -N -B`
	const mo = `mongosh --quiet -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin --eval`
	for _, tc := range []struct {
		name, engine       string
		from, to           []string // docker run's arguments
		ready, fill, spoil string
		ask, want          string
	}{
		{"postgres", dbengine.Postgres,
			[]string{"-e", "POSTGRES_USER=shop", "-e", "POSTGRES_PASSWORD=a'b", "-e", "POSTGRES_DB=shop", "postgres:16-alpine"},
			[]string{"-e", "POSTGRES_USER=shop", "-e", "POSTGRES_PASSWORD=new", "-e", "POSTGRES_DB=shop", "postgres:18-alpine"},
			`psql -h 127.0.0.1 ` + pg + ` 'select 1'`,
			`psql ` + pg + ` "create role reader login password 'r'; create table users(id serial primary key, name text); insert into users(name) select 'n' || g from generate_series(1, 5000) g; grant select on users to reader; create schema stats; create table stats.big as select g, repeat(md5(random()::text), 40) as x from generate_series(1, 90000) g"; createdb -U shop another`,
			`psql ` + pg + ` 'create table old(x int); create table users(x int)'`,
			`psql ` + pg + ` "select count(*), max(name), to_regclass('old') is null, has_table_privilege('reader', 'users', 'select'), (select count(*) from stats.big) from users"`, "5000|n999|t|t|90000"},
		{"mysql", dbengine.MySQL,
			[]string{"-e", "MYSQL_ROOT_PASSWORD=a b$c", "-e", "MYSQL_DATABASE=shop", "-e", "MYSQL_USER=shop", "-e", "MYSQL_PASSWORD=s", "mysql:8.0"},
			[]string{"-e", "MYSQL_ROOT_PASSWORD=new", "-e", "MYSQL_DATABASE=app", "-e", "MYSQL_USER=shop", "-e", "MYSQL_PASSWORD=here", "mysql:8.4"},
			my + ` 'select 1' -h 127.0.0.1`,
			my + ` "create table shop.users(id int primary key, name varchar(20)); insert into shop.users values (1, 'ğ'), (2, 'b'); create database other; create table other.t(x blob); insert into other.t values (x'00ff'); create role readers; grant select on shop.* to readers; create user 'it''s me'@'%' identified by 'r'; grant readers to 'it''s me'@'%'; set default role readers to 'it''s me'@'%'; grant process, set_user_id on *.* to 'it''s me'@'%'; create user old@'%' identified with mysql_native_password by 'r'; grant select on other.* to shop@'%'"`,
			my + ` 'create table app.old(x int)'`,
			my + ` "select concat((select count(*) from shop.users), (select hex(x) from other.t), (select count(*) from information_schema.schemata where schema_name = 'app'))"; ` + asOther + ` -u "it's me" -e 'select count(*) from shop.users'; MYSQL_PWD=here mysql -h 127.0.0.1 -u shop -N -B -e 'select count(*) from other.t'`, "200FF0\n2\n1"},
		// Its trigger is written with a mode that MySQL 8 refuses. There is an image for amd64 only.
		{"mysql57", dbengine.MySQL,
			[]string{"-e", "MYSQL_ROOT_PASSWORD=a", "-e", "MYSQL_DATABASE=shop", "mysql:5.7"},
			[]string{"-e", "MYSQL_ROOT_PASSWORD=new", "-e", "MYSQL_DATABASE=app", "mysql:8.4"},
			my + ` 'select 1' -h 127.0.0.1`,
			my + ` "create table shop.users(id int primary key, seen int); create trigger shop.look before insert on shop.users for each row set new.seen = 7; insert into shop.users(id) values (1), (2)"`, `true`,
			my + ` "insert into shop.users(id) values (3); select sum(seen) from shop.users"`, "21"},
		{"mariadb", dbengine.MySQL,
			[]string{"-e", "MARIADB_ROOT_PASSWORD=a", "-e", "MARIADB_DATABASE=shop", "-e", "MARIADB_USER=shop", "-e", "MARIADB_PASSWORD=s", "mariadb:11"},
			[]string{"-e", "MYSQL_ROOT_PASSWORD=new", "-e", "MYSQL_DATABASE=shop", "-e", "MYSQL_USER=shop", "-e", "MYSQL_PASSWORD=here", "mariadb:11"},
			my + ` 'select 1' -h 127.0.0.1`,
			my + ` "create table shop.users(id int primary key); insert into shop.users values (1), (2), (3); create database other; create table other.t(x int); create role readers; grant select on shop.* to readers; create user 'it''s me'@'%' identified by 'r'; grant readers to 'it''s me'@'%'; set default role readers for 'it''s me'@'%'; grant process on *.* to 'it''s me'@'%'; grant select on other.* to shop@'%'"`, `true`,
			my + ` "select count(*) from shop.users"; ` + asOther + ` -u "it's me" -e 'select count(*) from shop.users'; MYSQL_PWD=here mariadb -h 127.0.0.1 -u shop -N -B -e 'select count(*) from other.t'`, "3\n3\n0"},
		{"mongo", dbengine.Mongo,
			[]string{"-e", "MONGO_INITDB_ROOT_USERNAME=u", "-e", "MONGO_INITDB_ROOT_PASSWORD=a'b", "mongo:7"},
			[]string{"-e", "MONGO_INITDB_ROOT_USERNAME=u", "-e", "MONGO_INITDB_ROOT_PASSWORD=new", "mongo:8"},
			mo + ` 'db.getSiblingDB("admin").runCommand({ping: 1}).ok'`,
			mo + ` 'db.getSiblingDB("shop").users.insertMany([{a: 1}, {a: 2}, {a: 3}]); db.getSiblingDB("shop").createUser({user: "app", pwd: "x", roles: []})'`,
			mo + ` 'db.getSiblingDB("shop").users.insertMany([{a: 9}])'`,
			mo + ` 'db.getSiblingDB("shop").users.countDocuments({a: {$lt: 5}}) + "/" + db.getSiblingDB("shop").users.countDocuments() + "/" + db.getSiblingDB("shop").getUser("app").user'`, "3/3/app"},
		// Dokploy gives Redis its password on the command line, and in REDIS_PASSWORD.
		{"redis", dbengine.Redis,
			[]string{"-e", "REDIS_PASSWORD=a b", "redis:8", "sh", "-c", `redis-server --requirepass "$REDIS_PASSWORD"`},
			[]string{"-e", "REDIS_PASSWORD=new", "redis:8", "sh", "-c", `redis-server --requirepass "$REDIS_PASSWORD" --appendonly yes`},
			`REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli ping | grep PONG`,
			`export REDISCLI_AUTH="$REDIS_PASSWORD"; redis-cli set a 1; redis-cli rpush list x y z`,
			`REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli set old 1`,
			`export REDISCLI_AUTH="$REDIS_PASSWORD"; echo $(redis-cli get a) $(redis-cli llen list) $(redis-cli exists old) $(redis-cli role | head -n 1)`, "1 3 0 master"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newKeptFixture(t)
			run := "servera-move-test-" + tc.name
			here, data := run+"-here", run+"-data"
			clean := func() {
				_ = exec.Command("docker", "rm", "-f", "-v", run, here).Run()
				_ = exec.Command("docker", "volume", "rm", "-f", data, f.volume.DockerName()).Run()
			}
			clean()
			defer clean()
			docker(append([]string{"run", "-d", "--name", run, "--label", "com.docker.swarm.service.name=" + run, "-v", data + ":/files/"}, tc.from...)...)
			docker(append([]string{"run", "-d", "--name", here}, tc.to...)...)
			sh := func(container, script string) (string, error) {
				out, err := exec.Command("docker", "exec", container, "sh", "-c", script).CombinedOutput()
				return strings.TrimSpace(string(out)), err
			}
			for _, c := range []string{run, here} {
				for try, good := 0, 0; good < 3; try++ { // the images start their server twice
					if _, err := sh(c, tc.ready); err == nil {
						good++
					} else if good = 0; try > 90 {
						t.Fatalf("%s does not start: %s", c, docker("logs", "--tail", "20", c))
					}
					time.Sleep(time.Second)
				}
			}
			for c, script := range map[string]string{run: tc.fill + ` && mkdir -p "/files/a dir/empty" && head -c 60000000 /dev/urandom >/files/big && md5sum </files/big >/files/sum && echo hi >"/files/a dir/ü.txt" && ln -s "a dir" /files/link && ln "/files/a dir/ü.txt" /files/hard && chown -R 1234:1235 /files && chmod 750 /files`, here: tc.spoil} {
				if out, err := sh(c, script); err != nil {
					t.Fatalf("%s: %v %s", c, err, out)
				}
			}

			f.s.cfg.DataDir = t.TempDir()
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.mux.ServeHTTP(w, r) }))
			defer ts.Close()
			f.s.cfg.PublicURL = ts.URL
			f.exec(t, `UPDATE services SET template=$2 WHERE id=$1`, f.service.ID, map[string]string{dbengine.Postgres: "postgres", dbengine.MySQL: "mysql", dbengine.Mongo: "mongo", dbengine.Redis: "redis"}[tc.engine])
			fakeAgent(t, f.s, *f.deployment.NodeID, func(kind string, payload json.RawMessage) (any, error) {
				switch kind {
				case protocol.RequestImportDB:
					var req protocol.ImportDBRequest
					_ = json.Unmarshal(payload, &req)
					req.Container, req.Engine = here, tc.engine
					return rt.LoadDump(context.Background(), f.s.moveFile(req.Upload.ID), req)
				case protocol.RequestVolumeRestore:
					var req protocol.VolumeRestoreRequest
					_ = json.Unmarshal(payload, &req)
					req.Location, req.SHA256 = req.Upload.ID+".tar.gz", req.Upload.SHA256
					return struct{}{}, rt.VolumeRestore(context.Background(), f.s.moveDir(), image, req)
				}
				return struct{}{}, nil
			})
			f.takesUploads()
			m := &Migration{ProjectID: f.project.ID, Source: sourceDokploy, SourceProjectID: "p", SourceProjectName: "Shop",
				Environments: []MigrationEnv{{SourceID: "e", Name: "production", EnvironmentID: f.env.ID, Copies: []MigrationCopy{}, Services: []MigrationService{
					{SourceID: "s", ServiceID: f.service.ID, Name: "db", Kind: "database", Engine: tc.engine, Container: run, Volumes: []string{"/data"}}}}}}
			// The files are in another folder there than the one of the fixture's volume.
			f.exec(t, `UPDATE volumes SET mount_path='/files' WHERE id=$1`, f.volume.ID)
			m.Environments[0].Services[0].Volumes = []string{"/files"}
			if err := f.store.CreateMigration(t.Context(), m, "key"); err != nil {
				t.Fatal(err)
			}
			docker("volume", "create", f.volume.DockerName())
			mf := &moveFixture{keptFixture: f}
			out, err := exec.Command("bash", "-c", f.moveCommandLine(t)).CombinedOutput()
			t.Logf("%s", out)
			if err != nil {
				t.Errorf("the command: %v", err)
			}
			c := mf.copied(t, "")
			if c.State != "done" || len(c.Counts) == 0 {
				t.Fatalf("the database: %+v", c)
			}
			for _, n := range c.Counts {
				if n.Source != n.Target || n.Source < 0 {
					t.Errorf("counted differently: %+v", n)
				}
			}
			if got, err := sh(here, tc.ask); err != nil || got != tc.want {
				t.Errorf("here: %q %v, want %q", got, err, tc.want)
			}
			if c := mf.copied(t, "/files"); c.State != "done" {
				t.Fatalf("the volume: %+v", c)
			}
			look := `cd /v && stat -c '%u:%g %a' . && cat link/ü.txt hard && stat -c '%u' 'a dir/empty' && readlink link && test "$(md5sum <big)" = "$(cat sum)" && echo whole`
			if got, want := docker("run", "--rm", "-v", f.volume.DockerName()+":/v", "postgres:18-alpine", "sh", "-c", look), "1234:1235 750\nhi\nhi\n1234\na dir\nwhole"; got != want {
				t.Errorf("the volume holds %q, want %q", got, want)
			}
			var log string
			f.one(t, &log, `SELECT coalesce(string_agg(line, E'\n' ORDER BY seq), '') FROM deployment_logs`)
			// MySQL 8.4 has no mysql_native_password, which one account signs in with.
			if tc.name == "mysql" && !strings.Contains(log, "cannot take these accounts over: 'old'@'%'.") {
				t.Error("the account that stays behind is not named")
			}
			t.Logf("%+v\n%s", c.Counts, log)
		})
	}
}
