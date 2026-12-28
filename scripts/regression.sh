#!/usr/bin/env bash
# The regression before a release, against the local dev stack with node 2 and node 3
# (scripts/dev-node.sh up; NODE_NAME=node3 scripts/dev-node.sh up). Every end-to-end test the
# release needs, each in the conditions it was written for, with one summary at the end:
#
#   - tests written for two servers (local and node 2) run with node 3 out of placement, and node 3
#     is put back for the ones that need three (takeover) even if a test fails on the way;
#   - tests that sign in many times wait for the sign-in limit (10 a minute) to reset first;
#   - the images tests run themselves (valkey-cli, psql clients) are pulled before, so a pull's
#     progress never ends up in a test's output.
#
# The templates are left to CI (.github/workflows/templates.yml), which runs them on x86-64; the
# upgrade path needs a VM: scripts/upgrade-path-test.sh --from <last release>.
#
# Usage: scripts/regression.sh [TEST...]      (default: all, in this order)
#        LOGS=dir scripts/regression.sh       (logs, one per test; default: a new temporary folder)
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1

LOGS=${LOGS:-$(mktemp -d)}
mkdir -p "$LOGS"
DB=(docker exec servera-db psql -U servera -d servera -tAqc)
node3() { "${DB[@]}" "UPDATE nodes SET schedulable=$1 WHERE name='node3'" >/dev/null; }
trap 'node3 true' EXIT

# name:condition — one: node 3 out of placement; three: all three in it; signin: wait for the limit.
ALL=(
  smoke-test cli-test security-test two-step-test import-test db-browser-test compose-import-test
  redis-image-test volume-gc-test shared-volume-test address-taken-test put-back-test previews-test git-providers-test tcp-tls-test
  cron-test cron-request-test
  workspaces-test:signin invitations-test:signin roles-test:signin
  multinode-test:one replica-spread-test:one node-loss-test:one image-copy-test:one build-server-test:one
  standby-test:one
  takeover-test:three client-matrix-test
)
want=("$@")
docker pull -q valkey/valkey:9 >/dev/null 2>&1 || true
docker pull -q postgres:18 >/dev/null 2>&1 || true

results=()
failed=0
for entry in "${ALL[@]}"; do
  name=${entry%%:*}
  cond=${entry#"$name"}
  cond=${cond#:}
  if [ ${#want[@]} -gt 0 ] && [[ " ${want[*]} " != *" $name "* ]]; then continue; fi
  case "$cond" in
    one) node3 false ;;
    *) node3 true ;;
  esac
  [ "$cond" = signin ] && sleep 61
  printf '\033[1;36m▸ %s\033[0m\n' "$name"
  start=$(date +%s)
  scripts/$name.sh >"$LOGS/$name.log" 2>&1
  rc=$?
  took=$(($(date +%s) - start))
  if [ $rc -eq 0 ]; then
    results+=("$(printf '\033[32m✔ %-22s %4ss\033[0m' "$name" "$took")")
  else
    failed=1
    results+=("$(printf '\033[31m✖ %-22s %4ss  %s\033[0m' "$name" "$took" "$(grep -m1 -E '✖|curl: \(|Error' "$LOGS/$name.log" | cut -c1-120)")")
  fi
done
node3 true

printf '\n\033[1mRegression\033[0m (logs in %s)\n' "$LOGS"
printf '%s\n' "${results[@]}"
exit $failed
