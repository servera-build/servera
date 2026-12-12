#!/usr/bin/env bash
# End-to-end durability test against the local dev stack:
#   1. configures an off-site SFTP target (a throwaway SFTP container on the system network)
#   2. creates Postgres, takes a base backup, writes row A, notes the time, writes row B
#   3. waits until the WAL is shipped off-site
#   4. point-in-time restores to between A and B into a new service: A present, B absent
#   5. deletes the local copy of a logical backup and restores it from the off-site copy
#   6. runs a restore drill, which must use the off-site copy
#   7. simulates losing the database and the node's backup files, then restores to the same
#      point in time from off-site storage only
#
# Usage: SERVERA_URL=http://servera.localhost scripts/durability-test.sh
set -euo pipefail

URL=${SERVERA_URL:-http://servera.localhost}
EMAIL=${SERVERA_EMAIL:-admin@example.com}
PASSWORD=${SERVERA_PASSWORD:-correct-horse-battery}
JAR=$(mktemp)
# Projects this test creates are deleted at the end; SERVERA_KEEP_TEST_PROJECTS=1 keeps them to
# look at after a failure.
CREATED=() # "id|name"
delete_created() {
  [ "${SERVERA_KEEP_TEST_PROJECTS:-0}" = 1 ] && return
  local p
  for p in "${CREATED[@]:-}"; do
    [ -n "$p" ] || continue
    curl -sS -o /dev/null -b "$JAR" -X DELETE "$URL/api/v1/projects/${p%%|*}" -H "Content-Type: application/json" \
      -H "Origin: $URL" -d "{\"confirmName\":\"${p#*|}\"}" || true
  done
}
cleanup() { delete_created; rm -f "$JAR"; docker rm -f servera-test-sftp >/dev/null 2>&1 || true; }
trap cleanup EXIT

api() {
  local method=$1 path=$2 body=${3:-}
  curl -sS --fail-with-body -b "$JAR" -c "$JAR" -X "$method" "$URL/api/v1$path" \
    -H "Content-Type: application/json" -H "Origin: $URL" ${body:+-d "$body"}
}
json() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }
dev_nodes() { docker ps --format '{{.Names}}' -f name='^servera-node[0-9]+$'; }
# svc_exec <service-id> <cmd...>: runs a command in the service's container on whichever
# node runs it (the host, or a simulated node from scripts/dev-node.sh).
svc_exec() {
  local sid=$1 ct
  shift
  ct=$(docker ps --filter "label=dev.servera.service=$sid" --format '{{.Names}}' | head -1)
  if [ -n "$ct" ]; then docker exec "$ct" "$@"; return; fi
  local node
  for node in $(dev_nodes); do
    ct=$(docker exec "$node" docker ps --filter "label=dev.servera.service=$sid" --format '{{.Names}}' | head -1)
    if [ -n "$ct" ]; then docker exec "$node" docker exec "$ct" "$@"; return; fi
  done
  echo "no running container for service $sid" >&2
  return 1
}
# on_agents <cmd...>: runs a shell command in every node's agent container.
on_agents() {
  local node
  docker exec servera-agent sh -c "$1"
  for node in $(dev_nodes); do docker exec "$node" docker exec servera-agent sh -c "$1"; done
}
step() { printf '\n\033[1;36m▸ %s\033[0m\n' "$*"; }
ok() { printf '\033[32m✔ %s\033[0m\n' "$*"; }
fail() { printf '\033[31m✖ %s\033[0m\n' "$*"; exit 1; }

wait_active() {
  local sid=$1 env=$2 status=""
  for _ in $(seq 1 120); do
    status=$(api GET "/services/$sid/deployments?environment=$env&limit=1" | json 'd[0]["status"] if d else "none"')
    case $status in active) return 0 ;; failed|crashed|cancelled) fail "deployment $status";; esac
    sleep 2
  done
  fail "deployment did not become active ($status)"
}
psql_in() { # service-id sql
  svc_exec "$1" sh -c "PGPASSWORD=\$POSTGRES_PASSWORD psql -h 127.0.0.1 -U postgres -d app -tAc \"$2\""
}

api POST /auth/login "{\"email\":\"$EMAIL\",\"password\":\"$PASSWORD\"}" >/dev/null

step "Off-site target (SFTP)"
docker rm -f servera-test-sftp >/dev/null 2>&1 || true
# An SSH server built for every architecture: one run emulated fails its own sandbox.
docker run -d --name servera-test-sftp --network servera-system -e PUID=1000 -e PGID=1000 -e PASSWORD_ACCESS=true \
  -e USER_NAME=servera -e USER_PASSWORD=servera lscr.io/linuxserver/openssh-server:latest >/dev/null
# By address: every node (including a simulated one) can reach it, like an internet host.
# The server takes a while to start: retry until it accepts the target.
SAVED=""
for _ in $(seq 1 30); do
  SFTP_IP=$(docker inspect servera-test-sftp -f '{{(index .NetworkSettings.Networks "servera-system").IPAddress}}' 2>/dev/null || true)
  if [ -n "$SFTP_IP" ] && api PUT /settings/backup-target "{\"type\":\"sftp\",\"prefix\":\"backups/servera\",\"sftp\":{\"host\":\"$SFTP_IP\",\"port\":2222,\"user\":\"servera\",\"password\":\"servera\",\"insecureIgnoreHostKey\":true}}" >/dev/null 2>&1; then
    SAVED=1
    break
  fi
  sleep 2
done
[ -n "$SAVED" ] || fail "could not save the SFTP target"
ok "target saved after a write/read/delete test"
[ "$(api GET /settings/recovery-key | json 'd["identity"][:16]')" = "AGE-SECRET-KEY-1" ] && ok "recovery key available" || fail "recovery key available"

step "Postgres with WAL archiving"
NAME="durability $(date +%H%M%S)"
P=$(api POST /projects "{\"name\":\"$NAME\"}")
PID=$(echo "$P" | json 'd["project"]["id"]'); ENV=$(echo "$P" | json 'd["environment"]["id"]')
CREATED+=("$PID|$NAME")
DB=$(api POST "/projects/$PID/services" '{"template":"postgres","name":"Postgres"}' | json 'd["id"]')
wait_active "$DB" "$ENV"
for _ in $(seq 1 30); do psql_in "$DB" "select 1" >/dev/null 2>&1 && break; sleep 1; done
[ "$(psql_in "$DB" 'show archive_mode')" = "on" ] && ok "archive_mode=on" || fail "archive_mode=on"

step "Base backup, then writes A and B"
B=$(api POST "/services/$DB/base-backups?environment=$ENV&wait=true")
[ "$(echo "$B" | json 'd["status"]')" = "succeeded" ] || fail "base backup: $B"
ok "base backup $(echo "$B" | json 'd["sizeBytes"]') bytes, off-site: $(echo "$B" | json 'd["offsiteStatus"]')"
psql_in "$DB" "create table events(name text, at timestamptz default now()); insert into events(name) values ('A')" >/dev/null
sleep 2
TARGET=$(date -u +%Y-%m-%dT%H:%M:%SZ)
sleep 2
psql_in "$DB" "insert into events(name) values ('B')" >/dev/null
psql_in "$DB" "select pg_switch_wal()" >/dev/null
ok "A written, target time $TARGET, B written, WAL segment switched"

step "Wait for WAL shipping"
for _ in $(seq 1 50); do
  LAST=$(api GET "/services/$DB/recovery?environment=$ENV" | json '(d.get("walShipping") or {}).get("lastShipped","")')
  [ -n "$LAST" ] && break
  sleep 3
done
[ -n "$LAST" ] && ok "WAL shipped off-site (last segment $LAST)" || fail "WAL was not shipped"

step "Point-in-time restore to $TARGET"
NEW=$(api POST "/services/$DB/pitr?environment=$ENV" "{\"targetTime\":\"$TARGET\"}" | json 'd["id"]')
wait_active "$NEW" "$ENV"
for _ in $(seq 1 30); do psql_in "$NEW" "select 1" >/dev/null 2>&1 && break; sleep 1; done
ROWS=$(psql_in "$NEW" "select string_agg(name, ',' order by name) from events")
[ "$ROWS" = "A" ] && ok "restored database has A and not B" || fail "restored rows: '$ROWS' (want A)"
[ "$(psql_in "$NEW" 'select pg_is_in_recovery()')" = "f" ] && ok "restored database is promoted and writable" || fail "restored database is promoted and writable"
[ "$(psql_in "$DB" "select string_agg(name, ',' order by name) from events")" = "A,B" ] && ok "source database untouched (A,B)" || fail "source database untouched (A,B)"

step "Point-in-time restore to 'now' (no writes after the target)"
psql_in "$DB" "insert into events(name) values ('C')" >/dev/null
sleep 1
NOW=$(date -u +%Y-%m-%dT%H:%M:%SZ)
NEW3=$(api POST "/services/$DB/pitr?environment=$ENV" "{\"targetTime\":\"$NOW\"}" | json 'd["id"]')
wait_active "$NEW3" "$ENV"
for _ in $(seq 1 30); do psql_in "$NEW3" "select 1" >/dev/null 2>&1 && break; sleep 1; done
ROWS=$(psql_in "$NEW3" "select string_agg(name, ',' order by name) from events")
[ "$ROWS" = "A,B,C" ] && ok "restored to the latest second: A,B,C" || fail "rows: '$ROWS' (want A,B,C)"

step "Restore a logical backup from the off-site copy only"
L=$(api POST "/services/$DB/backups?environment=$ENV&wait=true")
LOC=$(echo "$L" | json 'd["location"]'); LID=$(echo "$L" | json 'd["id"]')
[ "$(echo "$L" | json 'd["offsiteStatus"]')" = "uploaded" ] && ok "logical backup uploaded off-site" || fail "logical backup uploaded off-site"
on_agents "rm -f /var/lib/servera/backups/$LOC"
psql_in "$DB" "delete from events" >/dev/null
api POST "/backups/$LID/restore" >/dev/null
[ "$(psql_in "$DB" "select string_agg(name, ',' order by name) from events")" = "A,B,C" ] && ok "restored from off-site after the local file was deleted" || fail "restored from off-site after the local file was deleted"

step "Restore drill from the off-site copy"
D=$(api POST "/services/$DB/backups/drills?environment=$ENV&wait=true")
[ "$(echo "$D" | json 'd["status"]')" = "succeeded" ] || fail "drill failed: $(echo "$D" | json 'd["detail"]')"
[ "$(echo "$D" | json 'd["source"]')" = "off-site" ] && ok "drill restored the off-site copy: $(echo "$D" | json 'd["detail"]')" || fail "drill did not use the off-site copy"
[ "$(echo "$D" | json 'd["tables"]')" -ge 1 ] && ok "drill found the restored tables" || fail "drill found the restored tables"

step "Disaster: database and local backup files lost, recover from off-site only"
SRC_DEP=$(api GET "/services/$DB/deployments?environment=$ENV&limit=1" | json 'd[0]["id"]')
api POST "/deployments/$SRC_DEP/cancel" >/dev/null
for _ in $(seq 1 30); do svc_exec "$DB" true >/dev/null 2>&1 || break; sleep 1; done
on_agents "rm -rf /var/lib/servera/backups/$ENV/$DB"
ok "source database stopped and its local backups deleted"
NEW2=$(api POST "/services/$DB/pitr?environment=$ENV" "{\"targetTime\":\"$TARGET\"}" | json 'd["id"]')
wait_active "$NEW2" "$ENV"
for _ in $(seq 1 30); do psql_in "$NEW2" "select 1" >/dev/null 2>&1 && break; sleep 1; done
ROWS=$(psql_in "$NEW2" "select string_agg(name, ',' order by name) from events")
[ "$ROWS" = "A" ] && ok "recovered from off-site storage only: A and not B" || fail "recovered rows: '$ROWS' (want A)"

api DELETE /settings/backup-target >/dev/null
printf '\n\033[1;32mDurability test passed.\033[0m\n'
