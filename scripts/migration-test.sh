#!/usr/bin/env bash
# The move from Railway (ADR 0025) end to end against the local dev stack, a fake Railway
# (scripts/testdata/fake-railway.py, project "Shop"), a fake Cloudflare
# (scripts/testdata/fake-cloudflare.py) and a real Postgres, over TLS, standing in for Railway's:
#   1. the import preview says where each custom domain points and that Cloudflare can switch it
#   2. the import keeps the move, copies the data through a temporary TCP proxy (opened, then
#      closed) and verifies it: the same rows on both sides
#   3. the cutover plan lists the app to pause, the database to copy and the DNS change
#   4. the cutover pauses the app on Railway, copies the rows written since, points the domain here
#      in Cloudflare and turns the proxy back on
#   5. once switched, copying again and a second cutover are refused
#   6. Move Back restores the proxied record and starts the app on Railway again
#   7. a cutover whose last copy fails puts everything back: the app runs on Railway again, DNS untouched
#   8. a stale plan is refused; finishing drops the token
#
# Usage: scripts/migration-test.sh
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
URL=${SERVERA_URL:-http://servera.localhost}
EMAIL=${SERVERA_EMAIL:-admin@example.com}
PASSWORD=${SERVERA_PASSWORD:-correct-horse-battery}
WORK=$(mktemp -d)
JAR=$WORK/cookies
COMPOSE=(docker compose -f "$ROOT/deploy/dev/compose.yaml" --env-file "$ROOT/deploy/dev/.env")
P=""

ok() { printf '\033[32m✔ %s\033[0m\n' "$*"; }
fail() { printf '\033[31m✖ %s\033[0m\n' "$*"; exit 1; }
step() { printf '\n\033[1;36m▸ %s\033[0m\n' "$*"; }
api() { curl -sS --fail-with-body -b "$JAR" -c "$JAR" -X "$1" "$URL/api/v1$2" -H "Content-Type: application/json" -H "Origin: $URL" ${3:+-d "$3"}; }
status() { curl -s -o "$WORK/body" -w '%{http_code}' -b "$JAR" -X "$1" "$URL/api/v1$2" -H "Content-Type: application/json" -H "Origin: $URL" ${3:+-d "$3"}; }
json() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }
expect() { [ "$2" = "$3" ] && ok "$1" || fail "$1: got '$2', want '$3'"; }
railway() { docker exec servera-test-railway wget -qO- http://127.0.0.1:8080/_state; }
records() { # NAME → "TYPE content proxied" lines, sorted
  docker exec servera-test-cloudflare wget -qO- http://127.0.0.1:8080/_state |
    python3 -c "import sys,json; print('|'.join(sorted('%s %s %s' % (r['type'], r['content'], 'proxied' if r['proxied'] else 'dns-only') for r in json.load(sys.stdin)['result'] if r['name']=='$1')))"
}
source_sql() { docker exec servera-test-railway-pg psql -U postgres -d railway -qAtc "$1"; }
migration() { api GET "/projects/$P/migration"; }
wait_for() { # description, python expression on the migration, timeout seconds
  for _ in $(seq 1 "$3"); do
    [ "$(migration | json "$2")" = True ] && return
    sleep 1
  done
  migration >"$WORK/last"
  fail "$1 (migration: $(cat "$WORK/last"))"
}
wait_server() {
  for _ in $(seq 1 60); do curl -sf "$URL/healthz" >/dev/null && return; sleep 2; done
  fail "server did not come back"
}

cleanup() {
  if [ -n "$P" ]; then
    api DELETE "/projects/$P" '{"confirmName":"Shop","skipFinalBackup":true}' >/dev/null 2>&1 || true
  fi
  api DELETE /settings/cloudflare >/dev/null 2>&1 || true
  docker rm -f servera-test-railway servera-test-cloudflare servera-test-railway-pg >/dev/null 2>&1 || true
  "${COMPOSE[@]}" up -d servera-server >/dev/null 2>&1 || true # back to the real APIs
  rm -rf "$WORK"
}
trap cleanup EXIT

step "Railway's Postgres (TLS), fakes, and a server pointed at them"
docker rm -f servera-test-railway servera-test-cloudflare servera-test-railway-pg >/dev/null 2>&1 || true
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=railway-pg" -keyout "$WORK/server.key" -out "$WORK/server.crt" 2>/dev/null
docker run -d --name servera-test-railway-pg -p 55432:5432 -e POSTGRES_PASSWORD=shop-secret -e POSTGRES_DB=railway \
  -v "$WORK:/certs:ro" --entrypoint sh postgres:18-alpine -c \
  'cp /certs/server.* /tmp/ && chown postgres /tmp/server.* && chmod 600 /tmp/server.key &&
   exec docker-entrypoint.sh postgres -c ssl=on -c ssl_cert_file=/tmp/server.crt -c ssl_key_file=/tmp/server.key' >/dev/null
# The way from a container to a port of this machine: only Docker Desktop has a name for it. Not the gateway
# of the default bridge, which the database finds on its own server when it lands on a dev node.
HOST=host.docker.internal
[ "$(uname)" = Linux ] && HOST=$(docker network inspect servera-system -f '{{(index .IPAM.Config 0).Gateway}}')
docker run -d --name servera-test-railway --network servera-system -e SHOP_PG="$HOST:55432" \
  -v "$ROOT/scripts/testdata:/t:ro" python:3.13-alpine python -u /t/fake-railway.py 8080 >/dev/null
docker run -d --name servera-test-cloudflare --network servera-system -v "$ROOT/scripts/testdata:/t:ro" \
  python:3.13-alpine python -u /t/fake-cloudflare.py 8080 >/dev/null
SERVERA_RAILWAY_API_URL=http://servera-test-railway:8080 SERVERA_CLOUDFLARE_API=http://servera-test-cloudflare:8080 \
  SERVERA_PUBLIC_IPS=203.0.113.10 "${COMPOSE[@]}" up -d servera-server >/dev/null
for _ in $(seq 1 30); do docker exec servera-test-railway-pg pg_isready -U postgres >/dev/null 2>&1 && break; sleep 1; done
sleep 2
source_sql "CREATE TABLE orders(id int primary key, total int); INSERT INTO orders SELECT g, g * 10 FROM generate_series(1, 1234) g;"
wait_server
# Only the stand-in for Cloudflare knows the domain, and the cutover waits until the name leads here.
docker exec -u 0 servera-server sh -c 'echo "203.0.113.10 api.example.com" >> /etc/hosts'
api POST /auth/login "{\"email\":\"$EMAIL\",\"password\":\"$PASSWORD\"}" >/dev/null
api PUT /settings/cloudflare '{"token":"good-token"}' >/dev/null
ok "ready"

step "Preview: the domains"
PLAN=$(api POST /import/railway/plan '{"token":"fake","projectId":"proj-shop"}')
expect "the custom domain is listed" "$(echo "$PLAN" | json '",".join(x["hostname"]+"@"+x["service"] for x in d["domains"])')" "api.example.com@shop"
expect "Cloudflare can switch it" "$(echo "$PLAN" | json 'd["domains"][0]["cloudflare"]')" "True"

step "Import, copy and verify"
RES=$(api POST /import/railway '{"token":"fake","projectId":"proj-shop","copyData":true}')
P=$(echo "$RES" | json 'd["project"]["id"]')
ENV=$(echo "$RES" | json 'd["environment"]["id"]')
expect "the move is kept, with the token" "$(migration | json 'd["hasToken"] and d["railwayProjectName"]')" "Shop"
wait_for "the copy did not finish" '[c["state"] for e in d["environments"] for c in e["copies"]] == ["done"]' 300
expect "verified: the same rows on both sides" "$(migration | json '[(c["name"],c["source"],c["target"]) for c in d["environments"][0]["copies"][0]["counts"]]')" "[('public.orders', 1234, 1234)]"
expect "the temporary TCP proxy was opened and closed" "$(railway | json '(d["patches"], d["proxy"])')" "(2, False)"

step "Cutover plan"
CP=$(api GET "/projects/$P/migration/cutover?environment=$ENV")
expect "the app to pause, the database to copy" "$(echo "$CP" | json '(d["apps"], d["databases"])')" "(['shop'], ['Postgres'])"
expect "the domain switches through Cloudflare, proxy back on after" "$(echo "$CP" | json '(d["domains"][0]["mode"], d["domains"][0]["proxy"])')" "('cloudflare', True)"
DOM=$(echo "$CP" | json 'd["domains"][0]["domainId"]')
HASH=$(echo "$CP" | json 'd["domains"][0]["plan"]["hash"]')
expect "a stale plan is refused" "$(status POST "/projects/$P/migration/cutover?environment=$ENV" "{\"pause\":true,\"hashes\":{\"$DOM\":\"stale\"}}")" "409"
expect "and nothing was paused" "$(railway | json 'd["stopped"]')" "[]"

step "Cutover"
source_sql "INSERT INTO orders SELECT g, g * 10 FROM generate_series(1235, 1300) g;" # written on Railway since the first copy
api POST "/projects/$P/migration/cutover?environment=$ENV" "{\"pause\":true,\"hashes\":{\"$DOM\":\"$HASH\"}}" >/dev/null
wait_for "the cutover did not finish" 'd["environments"][0]["cutover"]["state"] in ("switched", "failed")' 300
expect "switched" "$(migration | json 'd["environments"][0]["cutover"]["state"]')" "switched"
expect "every step done" "$(migration | json '",".join(s["id"]+":"+s["state"] for s in d["environments"][0]["cutover"]["steps"])')" "pause:done,copy:done,dns:done,certificate:done,proxy:done"
expect "the app was paused on Railway" "$(railway | json 'd["stopped"]')" "['dep-web']"
expect "the rows written since came along" "$(migration | json 'd["environments"][0]["copies"][0]["counts"][0]["target"]')" "1300"
expect "DNS points here, proxied again, TXT kept" "$(records api.example.com)" "A 203.0.113.10 proxied|TXT railway-verify=abc123 dns-only"

step "Once switched"
expect "copying again is refused" "$(status POST "/projects/$P/migration/copy?environment=$ENV" '{}')" "409"
expect "a second cutover is refused" "$(api GET "/projects/$P/migration/cutover?environment=$ENV" | json 'bool(d.get("blocker"))')" "True"

step "Move Back"
api POST "/projects/$P/migration/move-back?environment=$ENV" '{}' >/dev/null
wait_for "Move Back did not finish" 'd["environments"][0]["cutover"]["state"] in ("moved-back", "failed")' 120
expect "moved back" "$(migration | json 'd["environments"][0]["cutover"]["state"]')" "moved-back"
expect "the proxied CNAME to Railway is back" "$(records api.example.com)" "CNAME abc123.up.railway.app proxied|TXT railway-verify=abc123 dns-only"
expect "the app runs on Railway again" "$(railway | json '(d["stopped"], d["redeployed"])')" "([], ['dep-web'])"
expect "copying is allowed again" "$(api GET "/projects/$P/migration/cutover?environment=$ENV" | json 'd.get("blocker", "")')" ""

step "A cutover that fails"
source_sql "ALTER USER postgres PASSWORD 'changed-on-railway'" # the last copy cannot log in
HASH=$(api GET "/projects/$P/migration/cutover?environment=$ENV" | json 'd["domains"][0]["plan"]["hash"]')
api POST "/projects/$P/migration/cutover?environment=$ENV" "{\"pause\":true,\"hashes\":{\"$DOM\":\"$HASH\"}}" >/dev/null
wait_for "the cutover did not end" 'd["environments"][0]["cutover"]["state"] in ("switched", "failed")' 300
expect "failed at the copy, later steps skipped" "$(migration | json '",".join(s["id"]+":"+s["state"] for s in d["environments"][0]["cutover"]["steps"])')" "pause:done,copy:failed,dns:skipped,certificate:skipped,proxy:skipped"
expect "it says everything was put back" "$(migration | json 'd["environments"][0]["cutover"]["error"].startswith("Everything was put back")')" "True"
expect "the app runs on Railway again" "$(railway | json '(d["stopped"], d["redeployed"])')" "([], ['dep-web', 'dep-web'])"
expect "DNS was not touched" "$(records api.example.com)" "CNAME abc123.up.railway.app proxied|TXT railway-verify=abc123 dns-only"

step "Finish"
api POST "/projects/$P/migration/finish" >/dev/null
expect "the token is dropped" "$(migration | json 'd["hasToken"]')" "False"
expect "the move is finished" "$(status POST "/projects/$P/migration/copy?environment=$ENV" '{}')" "409"

printf '\n\033[1;32mMigration test passed.\033[0m\n'
