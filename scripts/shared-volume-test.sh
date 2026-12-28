#!/usr/bin/env bash
# A volume that several services share (ADR 0138) end to end against the local dev stack: two services
# that deploy together see each other's files; a third is given the volume while it runs and has it from
# its next deployment on; a restore stops and starts all of them; nothing deletes the volume under a
# running service; taking it away deletes nothing; a database is refused; a copied environment shares a
# volume of its own; and a Compose file's shared volume arrives as one.
#
# Usage: scripts/shared-volume-test.sh
set -euo pipefail

URL=${SERVERA_URL:-http://servera.localhost}
EMAIL=${SERVERA_EMAIL:-admin@example.com}
PASSWORD=${SERVERA_PASSWORD:-correct-horse-battery}
NAME=shared-volume-test
WORK=$(mktemp -d)
JAR=$WORK/cookies
P=""

ok() { printf '\033[32m✔ %s\033[0m\n' "$*"; }
fail() { printf '\033[31m✖ %s\033[0m\n' "$*"; exit 1; }
step() { printf '\n\033[1;36m▸ %s\033[0m\n' "$*"; }
api() { curl -sS --fail-with-body -b "$JAR" -c "$JAR" -X "$1" "$URL/api/v1$2" -H "Content-Type: application/json" -H "Origin: $URL" ${3:+-d "$3"}; }
status() { curl -s -o "$WORK/body" -w '%{http_code}' -b "$JAR" -X "$1" "$URL/api/v1$2" -H "Content-Type: application/json" -H "Origin: $URL" ${3:+-d "$3"}; }
json() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }
expect() { [ "$2" = "$3" ] && ok "$1" || fail "$1: got '$2', want '$3'"; }
# refused <what> <words it has to say> <method> <path> [body]
refused() {
  local what=$1 words=$2 code
  shift 2
  code=$(status "$@")
  case $code in 409 | 422) ;; *) fail "$what: answered $code: $(cat "$WORK/body")" ;; esac
  grep -q "$words" "$WORK/body" || fail "$what: does not say '$words': $(cat "$WORK/body")"
  ok "$what: $(json 'd["error"]' <"$WORK/body")"
}
ct() { docker ps --filter "label=dev.servera.service=$1" --filter "label=dev.servera.environment=${2:-$ENV}" --format '{{.ID}}' | head -1; }
# in_svc <service-id> <command...>
in_svc() {
  local id
  id=$(ct "$1")
  [ -n "$id" ] || { echo "no running container for service $1" >&2; return 1; }
  shift
  docker exec "$id" "$@"
}
wait_active() {
  local st=""
  for _ in $(seq 1 120); do
    st=$(api GET "/services/$1/deployments?environment=${2:-$ENV}&limit=1" | json 'd[0]["status"] if d else ""')
    [ "$st" = active ] && [ -n "$(ct "$1" "${2:-$ENV}")" ] && return 0
    [ "$st" = failed ] && break
    sleep 1
  done
  fail "deployment of $1 is $st"
}
# app <name> <start command>
app() {
  local id cfg
  id=$(api POST "/projects/$P/services" "{\"name\":\"$1\",\"source\":{\"type\":\"image\",\"image\":\"alpine:3.22\"}}" | json 'd["id"]')
  cfg=$(api GET "/services/$id/config?environment=$ENV")
  api PUT "/services/$id/config?environment=$ENV" "$(echo "$cfg" | python3 -c "import sys,json; d=json.load(sys.stdin); d['deploy']['startCommand']=sys.argv[1]; print(json.dumps(d))" "$2")" >/dev/null
  echo "$id"
}
deploy() { api POST "/services/$1/deployments?environment=$ENV" >/dev/null; }
gone() { for _ in $(seq 1 60); do [ -z "$(ct "$1")" ] && return 0; sleep 1; done; fail "$1 did not stop"; }
stop() { api POST "/deployments/$(api GET "/services/$1/deployments?environment=$ENV&limit=1" | json 'd[0]["id"]')/cancel" >/dev/null; }
# until_true <seconds> <command...>
until_true() { local n=$1; shift; for _ in $(seq 1 "$n"); do "$@" >/dev/null 2>&1 && return 0; sleep 1; done; return 1; }

cleanup() {
  [ -n "$P" ] && api DELETE "/projects/$P" "{\"confirmName\":\"$NAME\",\"skipFinalBackup\":true}" >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

api POST /auth/login "{\"email\":\"$EMAIL\",\"password\":\"$PASSWORD\"}" >/dev/null
RES=$(api POST /projects "{\"name\":\"$NAME\"}")
P=$(echo "$RES" | json 'd["project"]["id"]')
ENV=$(echo "$RES" | json 'd["environment"]["id"]')

step "web takes uploads, worker reads them, and both deploy at once"
WEB=$(app web 'mkdir -p /srv/uploads/in /srv/uploads/out; sleep infinity')
# It answers every file with one of its own.
WORKER=$(app worker 'while :; do for f in /inbox/in/*; do n=/inbox/out/$(basename "$f"); [ -f "$f" ] && [ ! -f "$n" ] && tr a-z A-Z <"$f" >"$n"; done; sleep 0.2; done')
VOL=$(api POST "/services/$WEB/volumes?environment=$ENV" '{"mountPath":"/srv/uploads"}' | json 'd["id"]')
GOT=$(api POST "/services/$WORKER/volumes?environment=$ENV" "{\"mountPath\":\"/inbox\",\"volumeId\":\"$VOL\"}")
expect "worker has web's volume, at a path of its own" "$(echo "$GOT" | json '(d["id"], d["mountPath"], d["serviceId"], len(d["users"]))')" "('$VOL', '/inbox', '$WEB', 2)"
deploy "$WEB" & deploy "$WORKER" & wait
wait_active "$WEB"
wait_active "$WORKER"
in_svc "$WEB" sh -c 'echo hello >/srv/uploads/in/a.txt'
until_true 20 in_svc "$WEB" test -s /srv/uploads/out/a.txt || fail "the worker did not see the file"
expect "a file of web reaches the worker, and its answer comes back" "$(in_svc "$WEB" cat /srv/uploads/out/a.txt)" "HELLO"
expect "it is one volume" "$(api GET "/projects/$P/canvas?environment=$ENV" | json 'len({v["id"] for s in d["services"] for v in s["volumes"]})')" "1"

step "A deployment of one leaves the other running"
BEFORE=$(ct "$WORKER")
deploy "$WEB"
sleep 2
wait_active "$WEB"
expect "the worker kept its container" "$(ct "$WORKER")" "$BEFORE"
in_svc "$WEB" test -f /srv/uploads/in/a.txt && ok "and web its files"

step "A service that runs already"
LATE=$(app late 'sleep infinity')
deploy "$LATE"
wait_active "$LATE"
BEFORE=$(ct "$LATE")
api POST "/services/$LATE/volumes?environment=$ENV" "{\"mountPath\":\"/files\",\"volumeId\":\"$VOL\"}" >/dev/null
deploy "$WORKER" # any other change makes the agent look at everything again
sleep 2
wait_active "$WORKER"
expect "keeps its container until its own deployment" "$(ct "$LATE")" "$BEFORE"
in_svc "$LATE" test ! -e /files/in && ok "and does not see the folder yet"
expect "the change waits, like a setting" "$(api GET "/services/$LATE/changes?environment=$ENV" | json '[f["path"] for f in d["fields"]]')" "['volume']"
deploy "$LATE"
sleep 2
wait_active "$LATE"
expect "it has the files after it" "$(in_svc "$LATE" cat /files/in/a.txt)" "hello"

step "Backup and restore"
B=$(api POST "/services/$WEB/backups?environment=$ENV&wait=true")
expect "web backs the volume up" "$(echo "$B" | json '(d["kind"], d["status"])')" "('volume', 'succeeded')"
refused "not a second time through the worker" "web" POST "/services/$WORKER/backups?environment=$ENV&wait=true"
in_svc "$WORKER" sh -c 'rm -r /inbox/in/a.txt /inbox/out/a.txt; echo later >/inbox/in/b.txt'
OLD="$(ct "$WEB") $(ct "$WORKER") $(ct "$LATE")"
started() { docker inspect -f '{{.State.StartedAt}}' $OLD | sort; }
T0=$(started)
api POST "/backups/$(echo "$B" | json 'd["id"]')/restore?wait=true" >/dev/null
for s in "$WEB" "$WORKER" "$LATE"; do wait_active "$s"; done
expect "the files are back for all" "$(in_svc "$LATE" cat /files/in/a.txt)" "hello"
in_svc "$LATE" test ! -e /files/in/b.txt && ok "without what came later"
[ "$(comm -12 <(echo "$T0") <(started) | wc -l | tr -d ' ')" = 0 ] && ok "every one of them was stopped for it" || fail "a service kept running during the restore"

step "Nothing deletes it under a running service"
refused "the volume stays while others use it" "worker" DELETE "/services/$WEB/volumes/$VOL?environment=$ENV"
refused "and so does the service it belongs to" "worker" DELETE "/services/$WEB" '{"confirmName":"web"}'
refused "a running service keeps it" "stop" DELETE "/services/$LATE/volumes/$VOL?environment=$ENV"
refused "it does not move" "worker" POST "/services/$WEB/move?environment=$ENV" "{\"nodeId\":\"$(api GET /nodes | json 'd[0]["id"]')\"}"
DB=$(api POST "/projects/$P/services" '{"template":"valkey"}' | json 'd["id"]')
refused "a database does not share" "database" POST "/services/$DB/volumes?environment=$ENV" "{\"mountPath\":\"/other\",\"volumeId\":\"$VOL\"}"
DBVOL=$(api GET "/services/$DB/volumes?environment=$ENV" | json 'd[0]["id"]')
refused "and nobody shares a database's" "database" POST "/services/$LATE/volumes?environment=$ENV" "{\"mountPath\":\"/db\",\"volumeId\":\"$DBVOL\"}"

step "A copied environment"
ENV2=$(api POST "/projects/$P/environments" "{\"name\":\"staging\",\"from\":\"$ENV\"}" | json 'd.get("environment", d)["id"]')
COPY=$(api GET "/projects/$P/canvas?environment=$ENV2")
expect "shares a volume of its own" "$(echo "$COPY" | json "len({v['id'] for s in d['services'] if s['service']['id'] in ('$WEB','$WORKER') for v in s['volumes']})")" "1"
[ "$(echo "$COPY" | json "any(v['id']=='$VOL' for s in d['services'] for v in s['volumes'])")" = False ] && ok "and not production's" || fail "staging uses production's volume"

step "Taking it away"
stop "$LATE"
refused "not while its container is still stopping" "stop" DELETE "/services/$LATE/volumes/$VOL?environment=$ENV"
gone "$LATE"
api DELETE "/services/$LATE/volumes/$VOL?environment=$ENV" >/dev/null
deploy "$LATE"
sleep 2
wait_active "$LATE"
in_svc "$LATE" test ! -e /files/in && ok "the service runs without it"
expect "and web has its files" "$(in_svc "$WEB" cat /srv/uploads/in/a.txt)" "hello"
api DELETE "/services/$WORKER" '{"confirmName":"worker"}' >/dev/null
api POST "/deleted/$WORKER/restore" >/dev/null
deploy "$WORKER"
sleep 2
wait_active "$WORKER"
expect "a deleted worker that is put back has it again" "$(in_svc "$WORKER" cat /inbox/in/a.txt)" "hello"

step "A Compose file"
cat >"$WORK/compose.yml" <<'EOF'
services:
  site:
    image: alpine:3.22
    command: ["sh", "-c", "echo shared > /srv/files/note; sleep infinity"]
    volumes: ["files:/srv/files"]
  reader:
    image: alpine:3.22
    command: ["sleep", "infinity"]
    volumes: ["files:/files:ro"]
  db:
    image: postgres:18
    environment: { POSTGRES_PASSWORD: secret-for-the-test }
    volumes: ["pg:/var/lib/postgresql"]
volumes: { files: {}, pg: {} }
EOF
BODY=$(python3 -c 'import json,sys; print(json.dumps({"content": open(sys.argv[1]).read(), "values": {}, "choices": {}}))' "$WORK/compose.yml")
api POST /compose/preview "$BODY" | json '[(s["name"], [n["what"] for n in s.get("notCarried") or []]) for s in d["plan"]["services"]]'
api POST "/projects/$P/compose" "$BODY" >/dev/null
CANVAS=$(api GET "/projects/$P/canvas?environment=$ENV")
sid() { echo "$CANVAS" | json "next(s['service']['id'] for s in d['services'] if s['service']['slug']=='$1')"; }
SITE=$(sid site)
READER=$(sid reader)
wait_active "$SITE"
wait_active "$READER"
until_true 20 in_svc "$READER" test -s /files/note || fail "the two services of the file do not share its volume"
expect "its two services share one volume" "$(in_svc "$READER" cat /files/note)" "shared"
expect "the one that writes owns it" "$(api GET "/services/$READER/volumes?environment=$ENV" | json '[v["serviceId"] for v in d]')" "['$SITE']"

printf '\n\033[1;32mShared volume test passed.\033[0m\n'
