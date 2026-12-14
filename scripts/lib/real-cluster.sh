#!/usr/bin/env bash
# Helpers for the tests that run against a real installation of three servers over the internet
# (scripts/takeover-real-test.sh, scripts/takeover-soak-test.sh). Sourced, not run. They read PANEL,
# TOKEN_FILE (an API token) or OWNER_EMAIL and OWNER_PASSWORD_FILE, HOSTS, WORK, JAR, ENV and
# WRITER, and DATA_NODES (the servers that run the database, its standby and the writer; default
# "$PRIMARY $STANDBY").

host() { # node name -> address, from HOSTS (no associative arrays: macOS ships bash 3)
  local kv
  for kv in $HOSTS; do [ "${kv%%=*}" = "$1" ] && { echo "${kv#*=}"; return; }; done
  fail "no host for node $1"
}
on() { local n=$1; shift; ssh -o BatchMode=yes -o ConnectTimeout=10 "root@$(host "$n")" "$@"; }
api() {
  local method=$1 path=$2 body=${3:-}
  local out
  local auth=()
  [ -n "${TOKEN_FILE:-}" ] && auth=(-H "Authorization: Bearer $(cat "$TOKEN_FILE")")
  local rc try
  # The machine that runs a multi-day test has its own bad minutes: a name that does not resolve,
  # a refused connection, a failed TLS handshake. Those requests never reached the server, so they
  # are tried again for up to a minute; a timeout or a cut answer is not, as it may have arrived.
  for try in 1 2 3 4 5 6 7; do
    rc=0
    out=$(curl -sS --fail-with-body -m 120 -b "$JAR" -c "$JAR" ${auth[@]+"${auth[@]}"} -X "$method" "$PANEL/api/v1$path" \
      -H "Content-Type: application/json" -H "Origin: $PANEL" ${body:+-d "$body"} 2>&1) || rc=$?
    case $rc in 6 | 7 | 35) [ "$try" -lt 7 ] && { sleep 10; continue; } ;; esac
    break
  done
  if [ "$rc" -ne 0 ]; then
    printf '\033[31m✖ %s %s: %s\033[0m\n' "$method" "$path" "$out" >&2
    return 1
  fi
  printf '%s' "$out"
}
json() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }
step() { printf '\n\033[1;36m▸ %s\033[0m\n' "$*"; }
ok() { printf '\033[32m✔ %s\033[0m\n' "$*"; }
fail() { printf '\033[31m✖ %s\033[0m\n' "$*" >&2; exit 1; }
login() {
  [ -n "${TOKEN_FILE:-}" ] && return 0 # a token needs no session
  python3 -c "import json,sys; print(json.dumps({'email':sys.argv[1],'password':open(sys.argv[2]).read()}))" "$OWNER_EMAIL" "$OWNER_PASSWORD_FILE" |
    curl -sS --fail-with-body -o /dev/null -c "$JAR" -X POST "$PANEL/api/v1/auth/login" -H "Content-Type: application/json" -H "Origin: $PANEL" --data @-
}
# cut NODE: the server keeps running, but reaches none of the others and none reach it (SSH from
# this machine stays open, to heal it).
cut() {
  local n=$1 others="" o
  for o in $HOSTS; do [ "${o%%=*}" != "$n" ] && others="$others ${o#*=}"; done
  CUT+=("$n") # first: a cut that fails halfway is healed too
  on "$n" "iptables -N SERVERA-TEST-CUT 2>/dev/null || iptables -F SERVERA-TEST-CUT
    for ip in $others; do iptables -A SERVERA-TEST-CUT -s \$ip -j DROP; iptables -A SERVERA-TEST-CUT -d \$ip -j DROP; done
    iptables -A SERVERA-TEST-CUT -d 10.127.0.0/16 -j DROP; iptables -A SERVERA-TEST-CUT -s 10.127.0.0/16 -j DROP
    iptables -C INPUT -j SERVERA-TEST-CUT 2>/dev/null || iptables -I INPUT 1 -j SERVERA-TEST-CUT
    iptables -C OUTPUT -j SERVERA-TEST-CUT 2>/dev/null || iptables -I OUTPUT 1 -j SERVERA-TEST-CUT
    iptables -C FORWARD -j SERVERA-TEST-CUT 2>/dev/null || iptables -I FORWARD 1 -j SERVERA-TEST-CUT
    conntrack -F >/dev/null 2>&1 || true"
}
heal() {
  on "$1" 'for c in INPUT OUTPUT FORWARD; do iptables -D $c -j SERVERA-TEST-CUT 2>/dev/null || true; done; iptables -F SERVERA-TEST-CUT 2>/dev/null; iptables -X SERVERA-TEST-CUT 2>/dev/null; true'
}
# reboot NODE: at once, without syncing or unmounting: as close to pulling the power as a VM allows.
hard_reboot() { on "$1" 'echo 1 > /proc/sys/kernel/sysrq; (sleep 1; echo b > /proc/sysrq-trigger) >/dev/null 2>&1 &' || true; }
# power_cut NODE SECONDS: a hard reboot, after which the server stays out of reach of the others for
# SECONDS, as after a power cut that lasts. A cloud VM is back in about 20 s, sooner than a takeover
# is decided: a plain reboot tests a blip, not a lost server. scripts/lib/power-cut.sh holds the cut,
# run once at boot, before Docker.
power_cut() {
  local n=$1 secs=$2 others="" o
  for o in $HOSTS; do [ "${o%%=*}" != "$n" ] && others="$others ${o#*=}"; done
  scp -q -o BatchMode=yes scripts/lib/power-cut.sh "root@$(host "$n"):/usr/local/sbin/servera-test-down"
  on "$n" "chmod 755 /usr/local/sbin/servera-test-down && printf '%s\n' '[Unit]' 'Description=Servera test: out of reach after boot' \
    'DefaultDependencies=no' 'After=local-fs.target' 'Before=network-pre.target docker.service' 'Wants=network-pre.target' \
    '[Service]' 'Type=simple' 'ExecStart=/usr/local/sbin/servera-test-down $secs$others' '[Install]' 'WantedBy=sysinit.target' \
    > /etc/systemd/system/servera-test-down.service && systemctl daemon-reload && systemctl enable servera-test-down.service >/dev/null 2>&1 &&
    sync /usr/local/sbin/servera-test-down /etc/systemd/system/servera-test-down.service \
      /etc/systemd/system/sysinit.target.wants /etc/systemd/system/sysinit.target.wants/servera-test-down.service"
  hard_reboot "$n"
}
wait_ssh() { for _ in $(seq 1 120); do on "$1" true 2>/dev/null && return 0; sleep 5; done; fail "$1 did not come back"; }
nodes() { api GET /nodes; }
node_id() { nodes | json "[n['id'] for n in d if n['name']=='$1'][0]"; }
online() { nodes | json "[n['online'] for n in d if n['name']=='$1'][0]"; }
latest() { api GET "/services/$1/deployments?environment=$ENV&limit=1"; }
node_of() { latest "$1" | json 'd[0]["nodeId"]'; }
wait_active() { # service [not-this-deployment]
  local status="" id=""
  for _ in $(seq 1 300); do
    id=$(latest "$1" | json 'd[0]["id"] if d else ""' 2>/dev/null || true)
    status=$(latest "$1" | json 'd[0]["status"] if d else "none"' 2>/dev/null || true)
    if [ -n "$id" ] && [ "$id" != "${2:-}" ]; then
      case $status in
        active) echo "$id"; return 0 ;;
        failed|crashed|cancelled) fail "deployment $status: $(latest "$1" | json 'd[0]["statusDetail"]')" ;;
      esac
    fi
    sleep 2
  done
  fail "deployment did not become active ($status)"
}
standby() { api GET "/services/$1/standby?environment=$ENV"; }
tk() { standby "$1" | json "d['takeover']$2"; }
wait_mode() { # service mode [seconds]: the register, as read after this call, is in mode
  # The dashboard shows the register as the control plane last read it. Cut off, it reads nothing,
  # and the last reading stays: "sync" from before a cut while the database went alone during it.
  local m="" since
  since=$(date -u +%s)
  for _ in $(seq 1 $(( ${3:-120} / 3 ))); do
    m=$(standby "$1" | python3 -c "
import sys, json, datetime, re
t = json.load(sys.stdin)['takeover']
raw = re.sub(r'\\.[0-9]+', '', t.get('readAt') or '1970-01-01T00:00:00Z').replace('Z', '+00:00')
at = datetime.datetime.fromisoformat(raw).timestamp()
print(t.get('mode', '') if at >= $since else 'stale')" 2>/dev/null || true)
    [ "$m" = "$2" ] && return 0
    sleep 3
  done
  fail "the register of $1 is ${m:-unknown}, want $2"
}
q() { api POST "/services/$1/database/query?environment=$ENV" "$(python3 -c 'import json,sys; print(json.dumps({"query": sys.argv[1]}))' "$2")" |
  json 'list(d["rows"][0].values())[0] if isinstance(d["rows"][0], dict) else d["rows"][0][0]'; }
qw() { api POST "/services/$1/database/query?environment=$ENV" "$(python3 -c 'import json,sys; print(json.dumps({"query": sys.argv[1], "write": True}))' "$2")" >/dev/null; }
# The writer: a service with a replica on each of two servers, writing a row every 100 ms through the
# database's private name and printing every commit it was told succeeded.
writer_logs() { # every replica's output, from every server that has one
  local n
  for n in ${DATA_NODES:-$PRIMARY $STANDBY}; do
    on "$n" "for c in \$(docker ps -aq --filter label=dev.servera.service=$WRITER); do docker logs \$c 2>&1; done" 2>/dev/null || true
  done
}
acked() { writer_logs | sed -n 's/^ok //p' | sort -u; }
check_acked() { # service: every acknowledged commit is there
  local ids n have list
  # One reading of the writers' logs: they keep writing, and a second reading counts commits the
  # first one never asked about.
  list=$(acked)
  ids=$(echo "$list" | sed "s/.*/'&'/" | paste -sd, -)
  n=$(echo "$list" | grep -c .)
  for _ in $(seq 1 60); do q "$1" "select 1" >/dev/null 2>&1 && break; sleep 2; done
  have=$(q "$1" "select count(*) from acks where id in ($ids)")
  if [ "$have" != "$n" ]; then
    echo "$list" > "$WORK/acked.txt"
    fail "$((n - have)) of $n acknowledged commits are missing (ids kept in ${TMPDIR:-/tmp}/takeover-real-acked-$$.txt)"
  fi
  echo "$n"
}
writes_again() { # within $1 seconds
  local before
  before=$(acked | grep -c .)
  for _ in $(seq 1 $(( $1 / 3 ))); do [ "$(acked | grep -c .)" -gt "$before" ] && return 0; sleep 3; done
  fail "the writer did not write again within $1 s"
}
