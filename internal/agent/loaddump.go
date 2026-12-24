package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/dbengine"
	"github.com/servera-build/servera/internal/protocol"
)

// loadCommand puts a dump made elsewhere (dbengine.Dump), gzipped on stdin, in place of what a database
// holds, and then counts it: the far half of the import scripts, for a source that cannot be reached.
func loadCommand(engine string) ([]string, error) {
	switch engine {
	case dbengine.Postgres:
		return []string{"sh", "-c", postgresLoadScript}, nil
	case dbengine.MySQL:
		return []string{"bash", "-c", mysqlLoadScript}, nil
	case dbengine.Mongo:
		return []string{"bash", "-c", mongoLoadScript}, nil
	case dbengine.Redis:
		return []string{"sh", "-c", redisLoadScript}, nil
	}
	return nil, fmt.Errorf("a dump of %q cannot be loaded", engine)
}

// As postgresImportScript: all in one transaction, so a failure leaves the database as it was.
const postgresLoadScript = `set -e -o pipefail
export PGPASSWORD="$POSTGRES_PASSWORD"
t() { PGOPTIONS='-c client_min_messages=warning' psql -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -v ON_ERROR_STOP=1 -q "$@"; }
drops=$(t -Atc "select coalesce(string_agg(format('DROP SCHEMA %I CASCADE;', nspname), ' '), '') from pg_namespace where nspname !~ '^pg_' and nspname <> 'information_schema'")
public="CREATE SCHEMA public AUTHORIZATION pg_database_owner; GRANT USAGE ON SCHEMA public TO PUBLIC; COMMENT ON SCHEMA public IS 'standard public schema';"
{ echo "BEGIN;"; echo "$drops $public"; gunzip && echo "COMMIT;"; } | t >/dev/null
q="` + dbengine.PostgresCounts + `"
t -X -At -F "$(printf '\t-1\t')" -c "$q" 2>/dev/null | sed 's/^/count\t/' || true
`

// As mysqlImportScript: "loading" says that the database is touched, here and in those below, and the load
// stays out of the binary log. The accounts go in after the data, each on its own (dbengine.MySQLAccounts).
const mysqlLoadScript = `set -e -o pipefail
` + mysqlTools + `
tgt() { MYSQL_PWD="$MYSQL_ROOT_PASSWORD" "$MYSQL" --protocol=TCP -h 127.0.0.1 -u root "$@"; }
system="'mysql','sys','information_schema','performance_schema'"
drops=$(tgt -N -B -r -e "SELECT CONCAT('DROP DATABASE ', CHAR(96), REPLACE(schema_name, CHAR(96), CONCAT(CHAR(96), CHAR(96))), CHAR(96), ';') FROM information_schema.schemata WHERE schema_name NOT IN ($system)")
acc=$(mktemp); trap 'rm -f "$acc"' EXIT
echo loading
{ echo "SET SESSION sql_log_bin = 0;"; printf '%s\n' "$drops"; gunzip | LC_ALL=C sed -e '/^` + dbengine.MySQLAccounts + `$/,$ {' -e "w $acc" -e 'd' -e '}'; } | tgt --max-allowed-packet=1G
refused=$(tgt --force <"$acc" 2>&1 >/dev/null | grep -c '^ERROR' || true); missing=""
while IFS= read -r a; do tgt -e "SHOW GRANTS FOR $a" </dev/null >/dev/null 2>&1 || missing="$missing, $a"; done < <(sed -n 's/^-- account //p' "$acc")
if [ -n "$missing" ]; then printf 'warn\tThis version cannot take these accounts over: %s. Create them on this database if an app signs in with them.\n' "${missing#, }"
elif [ "$refused" -gt 0 ]; then printf 'warn\tSome rights of the accounts that came along do not exist in this version. Look at them with SHOW GRANTS.\n'; fi
q="` + dbengine.MySQLCounts + `"
uq=$(tgt -N -B -r -e "$q" 2>/dev/null || true)
if [ -n "$uq" ] && [ "$uq" != NULL ]; then tgt -N -B -r -e "$uq" 2>/dev/null | sed -E 's/^(.*)\t/count\t\1\t-1\t/' || true; fi
`

// The accounts come along but for its own, as in mongoImportScript. An image before 5.0 has no mongosh to
// take them over with: there they stay out, and dbengine.Dump names them.
const mongoLoadScript = `set -e -o pipefail
echo loading
command -v mongosh >/dev/null || exec mongorestore --archive --gzip --drop --nsExclude 'admin.*' ` + mongoRoot + `
code=0
mongorestore --archive --gzip ` + mongoSetAccountsAside + mongoTakeAccounts + `js='` + dbengine.MongoCounts + `'
mongosh --quiet ` + mongoRoot + ` --eval "$js" 2>/dev/null | sed -E 's/^(.*)\t/count\t\1\t-1\t/' || true
`

// A running server cannot take a dump in. A second one reads it, open to this container only, and the
// database copies from that by replication, as redisImportScript does from another server.
const redisLoadScript = `set -e
d=$(mktemp -d); pid=""
trap 'if [ -n "$pid" ]; then kill "$pid" 2>/dev/null || true; fi; rm -rf "$d"' EXIT
gunzip >"$d/dump.rdb"
server=$(command -v valkey-server || command -v redis-server); cli=` + dbengine.RedisClient + `
start() { "$server" --port 6399 --bind 127.0.0.1 --protected-mode yes --dir "$d" --dbfilename dump.rdb --appendonly no --save '' --daemonize no "$@" >"$d/log" 2>&1 & pid=$!; sleep 1; kill -0 "$pid" 2>/dev/null; }
start --rdb-version-check relaxed || start || { grep -v -i 'warning' "$d/log" | tail -n 2 >&2; exit 1; }
until [ "$("$cli" -h 127.0.0.1 -p 6399 ping 2>/dev/null)" = PONG ]; do
  kill -0 "$pid" 2>/dev/null || { tail -n 2 "$d/log" >&2; exit 1; }
  sleep 1
done
echo loading
( ` + redisImportScript + `)
`

// LoadDump replaces what a database holds with the dump in file.
func (r *Runtime) LoadDump(ctx context.Context, file string, req protocol.ImportDBRequest) (*protocol.ImportDBResult, error) {
	cmd, err := loadCommand(req.Engine)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	untouched := func(err error) error { return errors.New(protocol.ImportUntouched + err.Error()) }
	room, err := r.roomFor(ctx, req.Container, dataDirs[req.Engine], fileSize(f))
	if err != nil {
		return nil, untouched(err)
	}
	room.parts = req.Engine != dbengine.Postgres
	var env []string
	if req.Engine == dbengine.Redis {
		env = []string{"SOURCE_HOST=127.0.0.1", "SOURCE_PORT=6399", "SOURCE_USER=", "SOURCE_PASSWORD="}
	}
	var stdout, stderr strings.Builder
	code, err := r.execWith(ctx, req.Container, client.ExecCreateOptions{Cmd: cmd, Env: env}, room.reader(f), &stdout, &stderr)
	if err == nil && code != 0 {
		err = errors.New(tail(importError(toolError(stderr.String())), 2000))
		if err.Error() == "" {
			err = fmt.Errorf("loading the data failed (exit %d)", code)
		}
	}
	if err != nil {
		if err = room.or(err); !strings.Contains(stdout.String(), "loading\n") {
			err = untouched(err)
		}
		return nil, err
	}
	return &protocol.ImportDBResult{Counts: parseImportCounts(stdout.String()), Warnings: parseImportWarnings(stdout.String())}, nil
}

// fetchMoved downloads what a move brings, if the disk has room for it; the caller removes it. A failure
// leaves what is here as it was.
func (a *Agent) fetchMoved(ctx context.Context, up *protocol.Upload) (string, error) {
	file, err := a.builder.fetchUpload(ctx, up.ID, up.SHA256, a.cfg.DataDir+"/backups", true)
	if err != nil {
		return "", errors.New(protocol.ImportUntouched + err.Error())
	}
	return file, nil
}

// dropMoved removes what an agent that was stopped had downloaded for a move: whole databases, that nobody
// asks for again.
func dropMoved(dataDir string) {
	left, _ := filepath.Glob(filepath.Join(dataDir, "backups", "upload-*.tar.gz"))
	for _, file := range left {
		_ = os.Remove(file)
	}
}

var copyWords = strings.NewReplacer("the backup", "the copy", "the restore", "the copy", "restore again", "copy again")

// ofACopy words an error of a restore for a move, which does the same with a copy from elsewhere.
func ofACopy(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(copyWords.Replace(err.Error()))
}

func tail(s string, n int) string { return s[max(0, len(s)-n):] }
