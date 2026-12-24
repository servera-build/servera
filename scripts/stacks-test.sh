#!/usr/bin/env bash
# Templates (ADR 0030, 0040) end to end against the local dev stack: each is created in a project of
# its own, every service must go live, the app must answer on its generated domain, no other service may get one, and its icon
# must be served.
#
# Usage: scripts/stacks-test.sh [KEY...]      (default: every stack)
set -euo pipefail

URL=${SERVERA_URL:-http://servera.localhost}
EMAIL=${SERVERA_EMAIL:-admin@example.com}
PASSWORD=${SERVERA_PASSWORD:-correct-horse-battery}
WORK=$(mktemp -d)
JAR=$WORK/cookies
PROJECTS=()

ok() { printf '\033[32m✔ %s\033[0m\n' "$*"; }
fail() { printf '\033[31m✖ %s\033[0m\n' "$*"; FAILED=1; }
step() { printf '\n\033[1;36m▸ %s\033[0m\n' "$*"; }
api() { curl -sS --fail-with-body -b "$JAR" -c "$JAR" -X "$1" "$URL/api/v1$2" -H "Content-Type: application/json" -H "Origin: $URL" ${3:+-d "$3"}; }
json() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }

cleanup() {
  for p in ${PROJECTS[@]+"${PROJECTS[@]}"}; do
    name=$(api GET "/projects/$p" 2>/dev/null | json 'd["project"]["name"]' 2>/dev/null || true)
    [ -n "$name" ] && api DELETE "/projects/$p" "{\"confirmName\":\"$name\",\"skipFinalBackup\":true}" >/dev/null 2>&1 || true
  done
  rm -rf "$WORK"
}
trap cleanup EXIT

api POST /auth/login "{\"email\":\"$EMAIL\",\"password\":\"$PASSWORD\"}" >/dev/null
KEYS=("$@")
if [ $# -eq 0 ]; then
  KEYS=()
  while IFS= read -r k; do KEYS+=("$k"); done < <(api GET /stacks | json '"\n".join(s["key"] for s in d)')
fi
FAILED=0
for key in "${KEYS[@]}"; do
  step "$key"
  RES=$(api POST /projects "{\"name\":\"stack-$key\"}")
  P=$(echo "$RES" | json 'd["project"]["id"]')
  ENV=$(echo "$RES" | json 'd["environment"]["id"]')
  PROJECTS+=("$P")
  SVCS=$(api POST "/projects/$P/stacks/$key")
  APP=$(echo "$SVCS" | json 'd[0]["id"]')
  n=$(echo "$SVCS" | json 'len(d)')
  open() { api GET "/projects/$P/canvas?environment=$ENV" | json '" ".join(sorted(x["hostname"] for s in d["services"] for x in s["domains"]))'; }
  asked=$(open)
  live=""
  for _ in $(seq 1 240); do
    states=$(api GET "/projects/$P/canvas?environment=$ENV" | json '" ".join(sorted((s.get("deployment") or {}).get("status","none") for s in d["services"]))')
    case "$states" in *failed* | *crashed*) break ;; esac
    if [ "$(tr ' ' '\n' <<<"$states" | grep -c '^active$')" = "$n" ]; then live=1; break; fi
    sleep 5
  done
  if [ -z "$live" ]; then
    fail "$key: not every service went live ($states)"
    api GET "/projects/$P/canvas?environment=$ENV" | json '"\n".join(s["service"]["name"]+": "+(s.get("deployment") or {}).get("statusDetail","") for s in d["services"])' || true
    continue
  fi
  ok "$key: $n service(s) live"
  HOST=$(api GET "/services/$APP/domains?environment=$ENV" | json 'd[0]["hostname"]')
  code=000
  for _ in $(seq 1 60); do
    code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "http://$HOST/" || true)
    case "$code" in 2* | 3*) break ;; esac
    sleep 5
  done
  case "$code" in 2* | 3*) ok "$key answers on $HOST ($code)" ;; *) fail "$key: $HOST answered $code" ;; esac
  # What the template does not publish stays inside, although it answers (a browser, a model server).
  sleep 10
  [ "$(open)" = "$asked" ] && ok "$key: only what it publishes has an address" || fail "$key: opened by itself: $(open), asked for: $asked"
  icon=$(curl -s -o /dev/null -w '%{http_code} %{content_type}' "$URL/api/v1/stacks/$key/icon.svg")
  [ "$icon" = "200 image/svg+xml" ] && ok "$key: its icon is served" || fail "$key: icon.svg answered $icon"
done
[ "$FAILED" -eq 0 ] && printf '\n\033[1;32mEvery stack runs.\033[0m\n' || { printf '\n\033[1;31mSome stacks failed.\033[0m\n'; exit 1; }
