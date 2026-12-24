#!/usr/bin/env bash
# The Dokploy importer end to end against the local dev stack, with a fake Dokploy API
# (scripts/testdata/fake-dokploy.py): a project with two environments, applications from GitHub, GitLab
# and an image, five databases and a Compose file.
#   1. a wrong key is refused, and the plan lists both environments, production first
#   2. the import makes both; a service exists only in its own environment
#   3. variables hold their values, and what calls a database by its old name reaches it
#   4. the key is not kept
#
# Nothing is deployed (the fake repositories do not exist). Usage: scripts/import-dokploy-test.sh
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
URL=${SERVERA_URL:-http://servera.localhost}
EMAIL=${SERVERA_EMAIL:-admin@example.com}
PASSWORD=${SERVERA_PASSWORD:-correct-horse-battery}
WORK=$(mktemp -d)
JAR=$WORK/cookies
CREATED=()

ok() { printf '\033[32m✔ %s\033[0m\n' "$*"; }
fail() { printf '\033[31m✖ %s\033[0m\n' "$*"; exit 1; }
step() { printf '\n\033[1;36m▸ %s\033[0m\n' "$*"; }
api() { curl -sS --fail-with-body -b "$JAR" -c "$JAR" -X "$1" "$URL/api/v1$2" -H "Content-Type: application/json" -H "Origin: $URL" ${3:+-d "$3"}; }
json() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }
expect() { [ "$2" = "$3" ] && ok "$1" || fail "$1: got '$2', want '$3'"; }

cleanup() {
  for p in "${CREATED[@]:-}"; do
    [ -n "$p" ] || continue
    name=$(api GET "/projects/$p" 2>/dev/null | json 'd["project"]["name"]' 2>/dev/null || true)
    [ -n "$name" ] && api DELETE "/projects/$p" "{\"confirmName\":\"$name\"}" >/dev/null 2>&1 || true
  done
  docker rm -f servera-test-dokploy >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

step "Fake Dokploy"
docker rm -f servera-test-dokploy >/dev/null 2>&1 || true
docker run -d --name servera-test-dokploy --network servera-system -v "$ROOT/scripts/testdata:/t:ro" \
  python:3.13-alpine python -u /t/fake-dokploy.py 8080 >/dev/null
api POST /auth/login "{\"email\":\"$EMAIL\",\"password\":\"$PASSWORD\"}" >/dev/null
AT='"url":"http://servera-test-dokploy:8080","key":"fake"'
for _ in $(seq 1 30); do api POST /import/dokploy/projects "{$AT}" >/dev/null 2>&1 && break; sleep 1; done
ok "ready"

step "Plan: every environment, production first"
expect "a wrong key is refused" "$(api POST /import/dokploy/projects '{"url":"http://servera-test-dokploy:8080","key":"wrong"}' 2>/dev/null | json '"does not accept" in str(d)')" "True"
expect "projects" "$(api POST /import/dokploy/projects "{$AT}" | json '",".join(p["name"] for p in d)')" "Shop"
PLAN=$(api POST /import/dokploy/plan "{$AT,\"projectId\":\"proj-shop\"}")
expect "environments" "$(echo "$PLAN" | json '",".join(e["name"] for e in d["environments"])')" "production,staging"
expect "no secret in the plan" "$(echo "$PLAN" | json '"-secret" in str(d)')" "False"

step "Import"
RES=$(api POST /import/dokploy "{$AT,\"projectId\":\"proj-shop\",\"deploy\":false}")
P=$(echo "$RES" | json 'd["project"]["id"]')
CREATED+=("$P")
PROD=$(echo "$RES" | json 'd["environments"][0]["id"]')
STAGING=$(echo "$RES" | json 'd["environments"][1]["id"]')
canvas() { api GET "/projects/$P/canvas?environment=$1"; }
names() { canvas "$1" | json '",".join(sorted(s["service"]["name"] for s in d["services"]))'; }
sid() { canvas "$1" | json "[s['service']['id'] for s in d['services'] if s['service']['name']=='$2'][0]"; }
var() { api GET "/services/$1/variables?environment=$2" | json "[v['value'] for v in d['variables'] if v['key']=='$3'][0]"; }
expect "production holds only its services" "$(names "$PROD")" "admin,api,cache,docs,events,landing,mailer,orders,outside,postgres,postgres-production,queue,umami,web"
expect "staging holds only its services" "$(names "$STAGING")" "web-staging"

step "Variables and private names"
WEB=$(sid "$PROD" web)
PG=$(sid "$PROD" postgres)
expect "an environment's variable is filled in" "$(var "$WEB" "$PROD" LOG_LEVEL)" "info"
expect "staging has its own" "$(var "$(sid "$STAGING" web-staging)" "$STAGING" LOG_LEVEL)" "debug"
expect "DATABASE_URL stays" "$(var "$WEB" "$PROD" DATABASE_URL)" "postgresql://shop:pg-secret@shop-postgres-a1b2c3:5432/shop"
expect "the database answers to its old name" "$(api GET "/services/$PG/config?environment=$PROD" | json 'd["networking"]["aliases"][0]')" "shop-postgres-a1b2c3"
expect "the database keeps its password" "$(var "$PG" "$PROD" POSTGRES_PASSWORD)" "pg-secret"

step "The move"
expect "the key is not kept" "$(api GET "/projects/$P/migration" | json 'd["source"], d["hasToken"]')" "dokploy False"
expect "it can be finished" "$(api POST "/projects/$P/migration/finish" | json 'd["finishedAt"] is not None')" "True"

printf '\n\033[1;32mDokploy import test passed\033[0m\n'
