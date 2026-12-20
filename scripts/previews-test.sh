#!/usr/bin/env bash
# Pull request previews (ADR 0041) end to end against the local dev stack. GitHub's API is a fake
# (a static file of open pull requests the test rewrites), served beside the control plane, which
# is restarted pointed at it and restarted as before at the end; the code is a public repository
# (railwayapp/railpack, whose tags stand in for branches):
#
#   1. turning previews on gives a same-repository pull request an environment, pr-<n>, whose app
#      follows the pull request's branch, with its own domain, an empty database under a new
#      password, and the app answers there
#   2. a pull request from a fork gets none, nor one aimed at a branch the project does not build
#   2b. approved at its head commit, a fork's pull request gets a preview that builds exactly that
#      commit; a newer commit waits for approval, and Deploy still builds the approved one
#   3. over the limit, a pull request waits; when one closes, its preview goes and the waiting one
#      gets a preview
#   4. a preview deleted by hand is not made again while its pull request stays open
#   5. turning previews off deletes them
#   6. with a backup chosen for Postgres and MySQL (ADR 0087), a new same-repository preview's
#      databases hold production's rows and its app deploys only after them; a fork's approved
#      preview starts empty; choosing the seeds is in the audit log
set -euo pipefail

URL=${SERVERA_URL:-http://servera.localhost}
EMAIL=${SERVERA_EMAIL:-admin@example.com}
PASSWORD=${SERVERA_PASSWORD:-correct-horse-battery}
COMPOSE=(docker compose -f deploy/dev/compose.yaml --env-file deploy/dev/.env)
cd "$(dirname "$0")/.."
WORK=$(mktemp -d)
JAR=$WORK/cookies
FAKE=servera-fake-github
P=""
NAME="previews-test"
REPO=railwayapp/railpack

ok() { printf '\033[32m✔ %s\033[0m\n' "$*"; }
fail() { printf '\033[31m✖ %s\033[0m\n' "$*"; exit 1; }
step() { printf '\n\033[1;36m▸ %s\033[0m\n' "$*"; }
api() { curl -sS --fail-with-body -b "$JAR" -c "$JAR" -X "$1" "$URL/api/v1$2" -H "Content-Type: application/json" -H "Origin: $URL" ${3:+-d "$3"}; }
json() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }
expect() { [ "$2" = "$3" ] && ok "$1" || fail "$1: got '$2', want '$3'"; }
login() { api POST /auth/login "{\"email\":\"$EMAIL\",\"password\":\"$PASSWORD\"}" >/dev/null; }
up() { # the control plane, with the given environment
  env "$@" "${COMPOSE[@]}" up -d servera-server >/dev/null
  for _ in $(seq 1 60); do curl -sf "$URL/api/v1/setup" >/dev/null 2>&1 && break; sleep 1; done
}

cleanup() {
  [ -n "$P" ] && api DELETE "/projects/$P" "{\"confirmName\":\"$NAME\",\"skipFinalBackup\":true}" >/dev/null 2>&1 || true
  docker rm -f "$FAKE" >/dev/null 2>&1 || true
  up SERVERA_GITHUB_API_URL= || true
  rm -rf "$WORK"
}
trap cleanup EXIT

# The fake API: GET /repos/railwayapp/railpack/pulls answers the file the test writes.
mkdir -p "$WORK/gh/repos/$REPO"
pr() { # number head-ref head-sha base-ref head-repo
  printf '{"number":%s,"title":"Change %s","html_url":"https://github.com/%s/pull/%s","user":{"login":"someone"},"head":{"ref":"%s","sha":"%s","repo":{"full_name":"%s"}},"base":{"ref":"%s","repo":{"full_name":"%s","default_branch":"main"}}}' \
    "$1" "$1" "$REPO" "$1" "$2" "$3" "$5" "$4" "$REPO"
}
# Written aside and renamed into place: the fake API reads the file through a bind mount, and one
# rewritten in place could be read empty for a moment (a pull request "closed" for one poll).
pulls() { local IFS=,; echo "[$*]" >"$WORK/gh/repos/$REPO/.pulls.next" && mv "$WORK/gh/repos/$REPO/.pulls.next" "$WORK/gh/repos/$REPO/pulls"; }
pulls
docker rm -f "$FAKE" >/dev/null 2>&1 || true
docker run -d --name "$FAKE" --network servera-system -v "$WORK/gh:/srv:ro" python:3.13-alpine \
  python -m http.server 8000 -d /srv >/dev/null
up SERVERA_GITHUB_API_URL="http://$FAKE:8000"
login
# The commit a tag names: an annotated tag's ^{} line, else the tag itself.
tag_commit() { git ls-remote "https://github.com/$REPO" "refs/tags/$1*" | awk -v t="refs/tags/$1" '$2 == t "^{}" { d = $1 } $2 == t { p = $1 } END { print (d != "" ? d : p) }'; }
SHA44=$(tag_commit v0.44.0)
SHA43=$(tag_commit v0.43.0)
[ -n "$SHA44" ] && [ -n "$SHA43" ] || fail "cannot read $REPO's tags"

step "A project: a Flask app from $REPO@v0.45.0 with its Postgres and a MySQL, on a domain"
RES=$(api POST /projects "{\"name\":\"$NAME\"}")
P=$(echo "$RES" | json 'd["project"]["id"]')
PROD=$(echo "$RES" | json 'd["environment"]["id"]')
DB=$(api POST "/projects/$P/services" '{"template":"postgres","deploy":true}' | json 'd["id"]')
MY=$(api POST "/projects/$P/services" '{"template":"mysql","deploy":true}' | json 'd["id"]')
WEB=$(api POST "/projects/$P/services" "{\"name\":\"web\",\"source\":{\"type\":\"repo\",\"repo\":\"$REPO\",\"branch\":\"v0.45.0\",\"rootDir\":\"examples/python-flask\"},\"variables\":{\"DATABASE_URL\":\"\${{Postgres.DATABASE_URL}}\"}}" | json 'd["id"]')
api POST "/services/$WEB/domains?environment=$PROD" '{}' >/dev/null
api POST "/services/$WEB/deployments?environment=$PROD" >/dev/null
state() { api GET "/services/$1/deployments?environment=$2&limit=1" | json 'd[0]["status"] if d else "none"'; }
wait_active() { # service env
  local st=""
  for _ in $(seq 1 200); do
    st=$(state "$1" "$2")
    case $st in active) return 0 ;; failed | crashed) fail "deployment is $st: $(api GET "/services/$1/deployments?environment=$2&limit=1" | json 'd[0]["statusDetail"]')" ;; esac
    sleep 3
  done
  fail "deployment is $st"
}
wait_active "$WEB" "$PROD"
wait_active "$DB" "$PROD"
wait_active "$MY" "$PROD"
ok "the app runs in production"

step "1. Previews on: a pull request gets its environment"
pulls "$(pr 7 v0.44.0 "$SHA44" v0.45.0 "$REPO")" "$(pr 8 feature 0000000000000000000000000000000000000008 v0.45.0 someone/railpack)" \
  "$(pr 9 other 0000000000000000000000000000000000000009 main "$REPO")"
OUT=$(api PUT "/projects/$P/previews" '{"enabled":true,"limit":1}')
expect "the project builds $REPO" "$(echo "$OUT" | json '",".join(d["repos"])')" "$REPO"
expect "#7 is previewed" "$(echo "$OUT" | json '[p["state"] for p in d["previews"] if p["number"]==7][0]')" "active"
ENVS=$(api GET "/projects/$P")
PR7=$(echo "$ENVS" | json '[e["id"] for e in d["environments"] if (e.get("preview") or {}).get("number")==7][0]')
expect "its environment is pr-7, with the pull request's title" "$(echo "$ENVS" | json "[(e['name'], e['preview']['title']) for e in d['environments'] if e['id']=='$PR7'][0]")" "('pr-7', 'Change 7')"
CFG=$(api GET "/services/$WEB/config?environment=$PR7")
expect "the app follows the pull request's branch" "$(echo "$CFG" | json '(d["source"]["branch"], d["source"]["autoDeploy"])')" "('v0.44.0', True)"
PWPROD=$(api GET "/services/$DB/variables?environment=$PROD" | json '[v["value"] for v in d["variables"] if v["key"]=="POSTGRES_PASSWORD"][0]')
PWPR=$(api GET "/services/$DB/variables?environment=$PR7" | json '[v["value"] for v in d["variables"] if v["key"]=="POSTGRES_PASSWORD"][0]')
[ -n "$PWPR" ] && [ "$PWPR" != "$PWPROD" ] && ok "its database has a new password" || fail "the preview's database password is production's"
HOST=$(api GET "/services/$WEB/domains?environment=$PR7" | json 'd[0]["hostname"]')
[[ "$HOST" == web-*-pr-7.* ]] && ok "the app has its own domain: $HOST" || fail "preview domain: $HOST"
wait_active "$DB" "$PR7"
wait_active "$WEB" "$PR7"
COMMIT=$(api GET "/services/$WEB/deployments?environment=$PR7&limit=1" | json 'd[0]["source"]["commit"]')
expect "the preview runs the pull request's commit" "$COMMIT" "$SHA44"
code=000
for _ in $(seq 1 40); do
  code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "http://$HOST/" || true)
  [ "$code" = 200 ] && break
  sleep 3
done
expect "the preview answers on its domain" "$code" "200"

step "2. Forks and other branches get no preview"
expect "#8, from a fork, is listed as such" "$(echo "$OUT" | json '[p["state"] for p in d["previews"] if p["number"]==8][0]')" "fork"
expect "#9, aimed at another branch, is not listed" "$(echo "$OUT" | json 'len([p for p in d["previews"] if p["number"]==9])')" "0"
expect "only pr-7 was made" "$(api GET "/projects/$P" | json 'len([e for e in d["environments"] if e.get("preview")])')" "1"

step "2b. Approving a pull request from a fork"
pulls "$(pr 7 v0.44.0 "$SHA44" v0.45.0 "$REPO")" "$(pr 8 feature "$SHA43" v0.45.0 someone/railpack)"
OUT=$(api PUT "/projects/$P/previews" '{"enabled":true,"limit":2}')
PV8=$(echo "$OUT" | json '[p["id"] for p in d["previews"] if p["number"]==8][0]')
expect "#8 waits for approval" "$(echo "$OUT" | json '[p["state"] for p in d["previews"] if p["number"]==8][0]')" "fork"
code=$(curl -s -o /dev/null -w '%{http_code}' -b "$JAR" -X POST "$URL/api/v1/projects/$P/previews/$PV8/approve" -H "Content-Type: application/json" -H "Origin: $URL" -d "{\"sha\":\"$SHA44\"}")
expect "a commit other than its head is refused" "$code" "409"
OUT=$(api POST "/projects/$P/previews/$PV8/approve" "{\"sha\":\"$SHA43\"}")
expect "approved, #8 is previewed" "$(echo "$OUT" | json '[p["state"] for p in d["previews"] if p["number"]==8][0]')" "active"
PR8=$(api GET "/projects/$P" | json '[e["id"] for e in d["environments"] if (e.get("preview") or {}).get("number")==8][0]')
CFG=$(api GET "/services/$WEB/config?environment=$PR8")
expect "its app builds the pull request's ref, without following it" "$(echo "$CFG" | json '(d["source"]["branch"], d["source"].get("autoDeploy", False))')" "('refs/pull/8/head', False)"
wait_active "$WEB" "$PR8"
expect "the preview runs the approved commit" "$(api GET "/services/$WEB/deployments?environment=$PR8&limit=1" | json 'd[0]["source"]["commit"]')" "$SHA43"
pulls "$(pr 7 v0.44.0 "$SHA44" v0.45.0 "$REPO")" "$(pr 8 feature "$SHA44" v0.45.0 someone/railpack)"
OUT=$(api POST "/projects/$P/previews/sync")
expect "a new commit waits for approval" "$(echo "$OUT" | json '[p["state"] for p in d["previews"] if p["number"]==8][0]')" "approval"
api POST "/services/$WEB/deployments?environment=$PR8" >/dev/null
expect "Deploy still builds the approved commit" "$(api GET "/services/$WEB/deployments?environment=$PR8&limit=1" | json 'd[0]["source"]["commit"]')" "$SHA43"
pulls "$(pr 7 v0.44.0 "$SHA44" v0.45.0 "$REPO")"
OUT=$(api PUT "/projects/$P/previews" '{"enabled":true,"limit":1}')
expect "#8 closed: its preview is gone" "$(api GET "/projects/$P" | json "len([e for e in d['environments'] if e['id']=='$PR8'])")" "0"

step "3. The limit, and a pull request closing"
pulls "$(pr 7 v0.44.0 "$SHA44" v0.45.0 "$REPO")" "$(pr 10 v0.43.0 "$SHA43" v0.45.0 "$REPO")"
OUT=$(api POST "/projects/$P/previews/sync")
expect "#10 waits for a slot (limit 1)" "$(echo "$OUT" | json '[p["state"] for p in d["previews"] if p["number"]==10][0]')" "waiting"
expect "#8, gone from the list, is forgotten" "$(echo "$OUT" | json 'len([p for p in d["previews"] if p["number"]==8])')" "0"
pulls "$(pr 10 v0.43.0 "$SHA43" v0.45.0 "$REPO")"
OUT=$(api POST "/projects/$P/previews/sync")
expect "#7 closed: its preview is gone" "$(api GET "/projects/$P" | json "len([e for e in d['environments'] if e['id']=='$PR7'])")" "0"
expect "and #10 has its preview" "$(echo "$OUT" | json '[p["state"] for p in d["previews"] if p["number"]==10][0]')" "active"
code=200
for _ in $(seq 1 20); do
  code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "http://$HOST/" || true)
  [ "$code" != 200 ] && break
  sleep 2
done
[ "$code" != 200 ] && ok "pr-7's domain no longer answers ($code)" || fail "pr-7's domain still answers"

step "4. A preview deleted by hand stays deleted"
PR10=$(api GET "/projects/$P" | json '[e["id"] for e in d["environments"] if (e.get("preview") or {}).get("number")==10][0]')
api DELETE "/projects/$P/environments/$PR10" '{"confirmName":"pr-10"}' >/dev/null
OUT=$(api POST "/projects/$P/previews/sync")
expect "#10 is dismissed" "$(echo "$OUT" | json '[p["state"] for p in d["previews"] if p["number"]==10][0]')" "dismissed"
expect "and has no environment" "$(api GET "/projects/$P" | json 'len([e for e in d["environments"] if e.get("preview")])')" "0"

step "5. Previews off"
pulls "$(pr 10 v0.43.0 "$SHA43" v0.45.0 "$REPO")" "$(pr 11 v0.44.0 "$SHA44" v0.45.0 "$REPO")"
OUT=$(api POST "/projects/$P/previews/sync")
expect "#11 gets a preview" "$(echo "$OUT" | json '[p["state"] for p in d["previews"] if p["number"]==11][0]')" "active"
OUT=$(api PUT "/projects/$P/previews" '{"enabled":false}')
expect "turning previews off deletes them" "$(echo "$OUT" | json 'len(d["previews"])'),$(api GET "/projects/$P" | json 'len([e for e in d["environments"] if e.get("preview")])')" "0,0"
expect "production is untouched" "$(state "$WEB" "$PROD")" "active"

step "6. Previews started from chosen backups"
in_ctr() { # service env command…: runs it in the service's container, on this machine's Docker or
  # inside a second server's (scripts/dev-node.sh), wherever the database was placed
  local svc=$1 env=$2 id n
  shift 2
  local filters=(--filter "label=dev.servera.service=$svc" --filter "label=dev.servera.environment=$env")
  id=$(docker ps -q "${filters[@]}" | head -n 1)
  if [ -n "$id" ]; then docker exec "$id" "$@"; return; fi
  for n in $(docker ps --format '{{.Names}}' --filter name=^servera-node); do
    id=$(docker exec "$n" docker ps -q "${filters[@]}" | head -n 1)
    if [ -n "$id" ]; then docker exec "$n" docker exec "$id" "$@"; return; fi
  done
  echo "no container for $svc in $env" >&2
  return 1
}
pg_in() { # service env sql
  in_ctr "$1" "$2" sh -c "PGPASSWORD=\$POSTGRES_PASSWORD psql -h 127.0.0.1 -U postgres -d app -tAc \"$3\""
}
my_in() { # service env sql
  in_ctr "$1" "$2" sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" "$(command -v mysql || command -v mariadb)" -h 127.0.0.1 -u root "$MYSQL_DATABASE" -N -B -e "$1"' sh "$3"
}
backup() { # service: a manual backup of production, once it succeeded
  api POST "/services/$1/backups?environment=$PROD" >/dev/null
  local id=""
  for _ in $(seq 1 100); do
    id=$(api GET "/services/$1/backups?environment=$PROD" | json '[b["id"] for b in d if b["status"]=="succeeded" and b["kind"]=="logical"][0] if any(b["status"]=="succeeded" and b["kind"]=="logical" for b in d) else ""')
    [ -n "$id" ] && break
    sleep 3
  done
  [ -n "$id" ] || fail "the backup of $1 did not succeed"
  echo "$id"
}
seeds_of() { api GET "/projects/$P/previews" | json "','.join(sorted(s['state'] for p in d['previews'] if p['number']==$1 for s in (p.get('seeds') or [])))"; }
pg_in "$DB" "$PROD" "create table seeds(name text); insert into seeds values ('from-production')" >/dev/null
my_in "$MY" "$PROD" "create table seeds(name text); insert into seeds values ('from-production')" >/dev/null
BPG=$(backup "$DB")
BMY=$(backup "$MY")
ok "production's Postgres and MySQL are backed up with a row each"
pulls
OUT=$(api PUT "/projects/$P/previews" "{\"enabled\":true,\"limit\":3,\"seeds\":[{\"serviceId\":\"$DB\",\"backupId\":\"$BPG\"},{\"serviceId\":\"$MY\",\"backupId\":\"$BMY\"}]}")
expect "the settings show both chosen backups" "$(echo "$OUT" | json "','.join(sorted((x.get('seed') or {}).get('backupId','') for x in d['databases']))")" "$(printf '%s\n' "$BPG" "$BMY" | sort | paste -sd, -)"
WS=$(api GET "/projects/$P" | json 'd["project"]["workspaceId"] if "project" in d else d["workspaceId"]')
expect "choosing them is in the audit log" "$(api GET "/workspaces/$WS/audit-log?category=previews" | json "len([e for e in d['entries'] if e['action']=='previews.seed' and e.get('projectId')=='$P'])")" "2"
pulls "$(pr 12 v0.44.0 "$SHA44" v0.45.0 "$REPO")" "$(pr 13 feature "$SHA43" v0.45.0 someone/railpack)"
OUT=$(api POST "/projects/$P/previews/sync")
PR12=$(api GET "/projects/$P" | json '[e["id"] for e in d["environments"] if (e.get("preview") or {}).get("number")==12][0]')
expect "#12's app waits for the seeds" "$(state "$WEB" "$PR12")" "none"
for _ in $(seq 1 200); do
  case $(seeds_of 12) in *pending* | *restoring* | "") sleep 3 ;; *) break ;; esac
done
expect "#12's two seeds are restored" "$(seeds_of 12)" "done,done"
expect "#12's Postgres holds production's row" "$(pg_in "$DB" "$PR12" "select name from seeds")" "from-production"
expect "#12's MySQL holds production's row" "$(my_in "$MY" "$PR12" "select name from seeds")" "from-production"
expect "and each seed's result is in the audit log" "$(api GET "/workspaces/$WS/audit-log?category=preview" | json "len([e for e in d['entries'] if e['action']=='preview.seed' and e.get('projectId')=='$P'])")" "2"
wait_active "$WEB" "$PR12"
ok "#12's app deployed after its seeds"
PV13=$(echo "$OUT" | json '[p["id"] for p in d["previews"] if p["number"]==13][0]')
api POST "/projects/$P/previews/$PV13/approve" "{\"sha\":\"$SHA43\"}" >/dev/null
PR13=$(api GET "/projects/$P" | json '[e["id"] for e in d["environments"] if (e.get("preview") or {}).get("number")==13][0]')
wait_active "$DB" "$PR13"
expect "#13, from a fork, has no seeds" "$(seeds_of 13)" ""
expect "and its Postgres starts empty" "$(pg_in "$DB" "$PR13" "select count(*) from pg_tables where tablename='seeds'")" "0"
api PUT "/projects/$P/previews" '{"enabled":false}' >/dev/null

printf '\n\033[1;32mPreviews test passed.\033[0m\n'
