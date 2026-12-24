#!/usr/bin/env bash
# Tests the Postgres data import script the agent runs (internal/agent/ops.go, postgresImportScript)
# against real PostgreSQL containers, without a Servera install:
#   - a source with its own login role, grants and a partitioned table;
#   - a target that is not empty: the same partitioned table (as an app's migrations leave it) and a
#     leftover table.
# After the import the target must hold the source's rows, the role must log in with its own
# password and read through its grant, the leftover must be gone, and the public schema must be
# PostgreSQL's default one. The script's verification must count the same rows on both sides. A
# broken source must leave the target untouched.
#
# Usage: scripts/pg-import-test.sh   (needs Docker)
set -euo pipefail
cd "$(dirname "$0")/.."

IMAGE=${PG_IMAGE:-postgres:18-alpine}
NET=servera-pgimport-test
# The script is put together from constants of internal/dbengine.
SCRIPT=$(python3 - <<'PY'
import re
parts = open('internal/dbengine/send.go').read()
const = lambda name: re.search(name + r' = `(.*?)`', parts, re.S).group(1)
s = open('internal/agent/ops.go').read()
s = re.search(r'const postgresImportScript = `(.*?)`\n\n', s, re.S).group(1)
print(re.sub(r'` \+ dbengine\.(\w+) \+ `', lambda m: const(m.group(1)), s))
PY
)
ok() { echo "✔ $*"; }
fail() { echo "✖ $*" >&2; exit 1; }
cleanup() { [ "${KEEP:-0}" = 1 ] && return; docker rm -f pgimport-src pgimport-dst >/dev/null 2>&1 || true; docker network rm "$NET" >/dev/null 2>&1 || true; }
trap cleanup EXIT  # set KEEP=1 to keep the containers
cleanup
docker network create "$NET" >/dev/null
for c in pgimport-src pgimport-dst; do
  docker run -d --name "$c" --network "$NET" -e POSTGRES_PASSWORD=pw "$IMAGE" >/dev/null
done
for c in pgimport-src pgimport-dst; do
  until docker exec "$c" pg_isready -U postgres >/dev/null 2>&1; do sleep 1; done
done
sleep 2
src() { docker exec pgimport-src psql -U postgres -v ON_ERROR_STOP=1 -qAtc "$1"; }
dst() { docker exec pgimport-dst psql -U postgres -v ON_ERROR_STOP=1 -qAtc "$1"; }
run_import() { # source-url
  docker exec -e SOURCE_URL="$1" -e POSTGRES_USER=postgres -e POSTGRES_DB=postgres -e POSTGRES_PASSWORD=pw \
    pgimport-dst sh -c "$SCRIPT" >"$OUT" 2>/dev/null
}
OUT=$(mktemp)

src "CREATE ROLE auth_app LOGIN PASSWORD 'app-secret';
     CREATE SCHEMA auth; GRANT USAGE ON SCHEMA auth TO auth_app;
     CREATE TABLE auth.keys(id int primary key, k text); GRANT SELECT, INSERT ON auth.keys TO auth_app;
     INSERT INTO auth.keys SELECT g, 'k' || g FROM generate_series(1, 1000) g;
     CREATE SCHEMA integration;
     CREATE TABLE integration.daily(day date not null, n int, primary key (day)) PARTITION BY RANGE (day);
     CREATE TABLE integration.daily_2027_03 PARTITION OF integration.daily FOR VALUES FROM ('2027-03-01') TO ('2027-04-01');
     INSERT INTO integration.daily VALUES ('2027-03-05', 7);"
dst "CREATE SCHEMA integration;
     CREATE TABLE integration.daily(day date not null, n int, primary key (day)) PARTITION BY RANGE (day);
     CREATE TABLE integration.daily_2027_03 PARTITION OF integration.daily FOR VALUES FROM ('2027-03-01') TO ('2027-04-01');
     CREATE TABLE public.leftover(x int); INSERT INTO public.leftover VALUES (1);"

# A source that cannot be reached leaves the target as it was.
run_import "postgresql://postgres:pw@pgimport-src:5999/postgres" && fail "an import from an unreachable source succeeded"
[ "$(dst "select count(*) from public.leftover")" = 1 ] || fail "a failed import changed the target"
ok "a failed import leaves the target untouched"

run_import "postgresql://postgres:pw@pgimport-src:5432/postgres" || fail "the import failed"
[ "$(dst "select count(*) from auth.keys")" = 1000 ] || fail "auth.keys was not copied"
[ "$(dst "select count(*) from integration.daily")" = 1 ] || fail "the partitioned table was not copied over the existing one"
[ "$(dst "select to_regclass('public.leftover') is null")" = t ] || fail "the target's own table survived"
ok "rows copied over a target that already had the schema; the target's own tables are gone"

got=$(docker exec -e PGPASSWORD=app-secret pgimport-dst psql -h 127.0.0.1 -U auth_app -d postgres -qAtc "select count(*) from auth.keys")
[ "$got" = 1000 ] || fail "the app role cannot read through its grant"
ok "the app's role logs in with its own password and reads through its grant"

[ "$(dst "select pg_get_userbyid(nspowner) || ' ' || has_schema_privilege('auth_app', 'public', 'USAGE') from pg_namespace where nspname = 'public'")" = "pg_database_owner true" ] \
  || fail "the public schema is not PostgreSQL's default"
ok "the public schema is PostgreSQL's default one"

# The verification lines the agent turns into counts: tables (not partitioned parents), both sides.
counts=$(grep '^count' "$OUT" | tr '\t' ' ' | sort | tr '\n' '|')
[ "$counts" = "count auth.keys 1000 1000|count integration.daily_2027_03 1 1|" ] || fail "verification counts: $counts"
ok "the copy verifies the same rows on both sides"
echo "postgres import test passed"
