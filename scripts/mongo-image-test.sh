#!/usr/bin/env bash
# MongoDB databases (ADR 0027) end to end against the local dev stack:
#   1. MongoDB 7.0: backup, restore drill and restore work, and accounts come back as they were
#   2. an image that is two steps ahead (9.0) is refused: the database keeps running with its data
#   3. Upgrade to 8.0 in place, after a backup, and back to 7.0 before the upgrade is finished
#   4. once it is finished, 7.0 is refused, a backup from before still restores, and 9.0 is next
#
# Usage: scripts/mongo-image-test.sh
set -euo pipefail

URL=${SERVERA_URL:-http://servera.localhost}
EMAIL=${SERVERA_EMAIL:-admin@example.com}
PASSWORD=${SERVERA_PASSWORD:-correct-horse-battery}
WORK=$(mktemp -d)
JAR=$WORK/cookies
P=""

ok() { printf '\033[32m✔ %s\033[0m\n' "$*"; }
fail() { printf '\033[31m✖ %s\033[0m\n' "$*"; exit 1; }
step() { printf '\n\033[1;36m▸ %s\033[0m\n' "$*"; }
api() { curl -sS --fail-with-body -b "$JAR" -c "$JAR" -X "$1" "$URL/api/v1$2" -H "Content-Type: application/json" -H "Origin: $URL" ${3:+-d "$3"}; }
json() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }
expect() { [ "$2" = "$3" ] && ok "$1" || fail "$1: got '$2', want '$3'"; }
contains() { case "$2" in *"$3"*) ok "$1" ;; *) fail "$1: '$2' does not say '$3'" ;; esac; }
version() { api GET "/services/$1/database/version?environment=$ENV" | json "$2"; }
mongoq() { # JavaScript → what it returns
  api POST "/services/$M/database/query?environment=$ENV" "$(python3 -c 'import sys,json; print(json.dumps({"database": "shop", "query": sys.argv[1], "write": True}))' "$1")" | json 'json.dumps(d["result"])'
}
wait_ready() {
  for _ in $(seq 1 150); do
    [ "$(curl -s -o /dev/null -w '%{http_code}' -b "$JAR" "$URL/api/v1/services/$1/database/version?environment=$ENV")" = 200 ] && return
    sleep 2
  done
  fail "the database did not answer"
}
set_image() {
  local cfg
  cfg=$(api GET "/services/$1/config?environment=$ENV" | python3 -c "import sys,json; d=json.load(sys.stdin); d['source']['image']=sys.argv[1]; print(json.dumps(d))" "$2")
  api PUT "/services/$1/config?environment=$ENV" "$cfg" >/dev/null
}
deploy() { # → "status|detail"
  local id st
  id=$(api POST "/services/$1/deployments?environment=$ENV" | json 'd["id"]')
  for _ in $(seq 1 300); do
    st=$(api GET "/deployments/$id" | json 'd["deployment"]["status"] + "|" + d["deployment"]["statusDetail"]')
    case "$st" in active\|* | failed\|* | crashed\|*) echo "$st"; return ;; esac
    sleep 2
  done
  echo "timeout|$st"
}
backups() { api GET "/services/$1/backups?environment=$ENV" | json "[b['trigger'] for b in d if b['status'] == 'succeeded']"; }
finish() { api POST "/services/$M/database/actions?environment=$ENV" '{"action":"finish-upgrade"}' | json 'd["message"]'; }
running() { version "$M" '(d["version"].rsplit(".", 1)[0], d["compatibility"], d["upgrades"])'; }
rows() { mongoq 'db.orders.countDocuments({})'; }

cleanup() {
  [ -n "$P" ] && api DELETE "/projects/$P" '{"confirmName":"mongo-image-test","skipFinalBackup":true}' >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

step "MongoDB 7.0"
api POST /auth/login "{\"email\":\"$EMAIL\",\"password\":\"$PASSWORD\"}" >/dev/null
RES=$(api POST /projects '{"name":"mongo-image-test"}')
P=$(echo "$RES" | json 'd["project"]["id"]')
ENV=$(echo "$RES" | json 'd["environment"]["id"]')
M=$(api POST "/projects/$P/services" '{"template":"mongo","name":"mongo","version":"7.0","deploy":true}' | json 'd["id"]')
wait_ready "$M"
expect "it runs 7.0 and offers 8.0" "$(running)" "('7.0', '7.0', ['8.0'])"
mongoq 'db.orders.insertMany([{total: 10}, {total: 20}, {total: 30}])' >/dev/null
mongoq '[db.createRole({role: "shop", privileges: [], roles: ["read"]}), db.createUser({user: "app", pwd: "then", roles: ["shop"]})]' >/dev/null
B=$(api POST "/services/$M/backups?environment=$ENV&wait=true")
expect "a backup succeeds" "$(echo "$B" | json 'd["status"]')" "succeeded"
D=$(api POST "/services/$M/backups/drills?environment=$ENV&wait=true")
expect "the restore drill succeeds" "$(echo "$D" | json 'd["status"]')" "succeeded"
mongoq '[db.orders.deleteMany({}), db.updateRole("shop", {roles: []}), db.updateUser("app", {pwd: "now", roles: ["dbOwner"]}), db.createUser({user: "later", pwd: "x", roles: ["read"]})]' >/dev/null
api POST "/backups/$(echo "$B" | json 'd["id"]')/restore" >/dev/null
expect "a restore brings the documents back" "$(rows)" "3"
expect "an account has the roles of the backup" "$(mongoq '[db.getUser("app").roles[0].role, db.getRole("shop").roles[0].role].join()')" '"shop,read"'
expect "and its password" "$(mongoq 'db.auth("app", "then").ok')" "1"
expect "a later account stays" "$(mongoq 'db.getUser("later").user')" '"later"'

step "An image two steps ahead is refused"
set_image "$M" "mongo:9.0"
contains "9.0 on the data of 7.0" "$(deploy "$M")" "Upgrade to 8.0 first"
expect "the database keeps running with its data" "$(rows)" "3"
set_image "$M" "mongo:7.0"

step "Upgraded to 8.0 in place, and back"
api POST "/services/$M/database/update-image?environment=$ENV" '{"version":"8.0"}' >/dev/null
contains "the upgrade goes live" "$(deploy "$M")" "active|"
wait_ready "$M"
expect "8.0 runs on the data as it was" "$(running)" "('8.0', '7.0', [])"
contains "after a backup" "$(backups "$M")" "pre-upgrade"
set_image "$M" "mongo:7.0"
contains "7.0 can still take over" "$(deploy "$M")" "active|"
wait_ready "$M"
expect "with the data" "$(rows)" "3"

step "The upgrade finished"
api POST "/services/$M/database/update-image?environment=$ENV" '{"version":"8.0"}' >/dev/null
contains "8.0 again" "$(deploy "$M")" "active|"
wait_ready "$M"
contains "it is finished" "$(finish)" "is finished"
expect "9.0 and 8.3 are next" "$(running)" "('8.0', '8.0', ['9.0', '8.3'])"
set_image "$M" "mongo:7.0"
contains "it cannot go back to 7.0" "$(deploy "$M")" "cannot open"
set_image "$M" "mongo:8.0"
mongoq 'db.orders.deleteMany({})' >/dev/null
api POST "/backups/$(echo "$B" | json 'd["id"]')/restore" >/dev/null
expect "a backup of 7.0 restores into 8.0" "$(rows)" "3"
api POST "/services/$M/database/update-image?environment=$ENV" '{"version":"9.0"}' >/dev/null
contains "on to 9.0" "$(deploy "$M")" "active|"
wait_ready "$M"
contains "finished too" "$(finish)" "is finished"
expect "nothing newer is offered" "$(running)" "('9.0', '9.0', [])"
expect "with the data" "$(rows)" "3"

printf '\n\033[1;32mMongoDB versions work.\033[0m\n'
