#!/usr/bin/env bash
# Installs Servera on a fresh Ubuntu 26.04 virtual machine (Lima, macOS) exactly as on a real
# server, then checks it end to end:
#   1. builds release-like images (servera-{server,agent}:VERSION) and saves them as an offline
#      bundle, the way `install.sh --images` expects
#   2. creates a clean VM (no shared folders), copies install.sh and the bundle into it
#   3. runs the installer (firewall, Docker with its containers in a slice of our own, secrets,
#      internal TLS because the VM is not reachable from the internet)
#   4. creates the owner, deploys an app with a generated domain and fetches it over HTTPS
#   5. checks host hardening: SSH keys only, the hourly SMART check, and that a degraded RAID 1
#      array (two loop devices, one failed) is reported and raises an alert
#   6. runs the installer again (idempotent: an upgrade to the same version)
#   7. upgrades to a second version with /opt/servera/upgrade.sh
#   8. reboots the VM and checks that Servera and the app come back on their own
# After 3, 6, 7 and 8 the containers must still be in that slice.
#
# Needs Lima (brew install lima). Usage: scripts/vm-install-test.sh [--keep]
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
VM=servera-vm
KEEP=0
[ "${1:-}" = "--keep" ] && KEEP=1
REG=ghcr.io/servera-build/servera
V1=v0.0.0-vmtest.1
V2=v0.0.0-vmtest.2
WORK=$(mktemp -d)
ARCH=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')

step() { printf '\n\033[1;36m▸ %s\033[0m\n' "$*"; }
ok() { printf '\033[32m✔ %s\033[0m\n' "$*"; }
fail() { printf '\033[31m✖ %s\033[0m\n' "$*"; exit 1; }
vm() { limactl shell --workdir / "$VM" "$@"; }
vmsh() { vm sudo bash -c "$1"; }
# check DESC NEEDLE SHELL-COMMAND: fails the test unless the command's output contains NEEDLE.
check() {
  local out
  out=$(vmsh "$3" 2>&1 || true)
  if grep -qF -- "$2" <<<"$out"; then ok "$1"; else fail "$1: expected '$2' in: $(tail -c 400 <<<"$out")"; fi
}
# in_slice WHEN: Docker's settings still name the slice, and the control plane runs in it.
in_slice() {
  check "daemon.json names servera.slice $1" '"cgroup-parent": "servera.slice"' "cat /etc/docker/daemon.json"
  check "the control plane runs in servera.slice $1" "/servera.slice/docker-" \
    "cat /proc/\$(docker inspect -f '{{.State.Pid}}' servera-server)/cgroup"
}

cleanup() {
  if [ "$KEEP" -eq 0 ]; then
    limactl delete -f "$VM" >/dev/null 2>&1 || true
  else
    echo "VM kept: limactl shell $VM"
  fi
  rm -f "$WORK"/*.tar
}
trap cleanup EXIT

command -v limactl >/dev/null || fail "install Lima first: brew install lima"

step "Build $V1 and $V2 images (linux/$ARCH) as offline bundles"
for v in "$V1" "$V2"; do
  for t in server agent; do
    docker build -q -f "$ROOT/deploy/docker/Dockerfile" --target "$t" --platform "linux/$ARCH" \
      --build-arg VERSION="$v" -t "$REG-$t:$v" "$ROOT" >/dev/null
  done
  docker save -o "$WORK/servera-$v.tar" "$REG-server:$v" "$REG-agent:$v"
done
ok "bundles: $(du -sh "$WORK"/*.tar | awk '{print $1}' | paste -sd' ' -)"

step "Fresh Ubuntu 26.04 VM"
limactl delete -f "$VM" >/dev/null 2>&1 || true
limactl create --name "$VM" --cpus 4 --memory 6 --disk 40 --mount-none --tty=false template://ubuntu-26.04 >/dev/null 2>&1
limactl start "$VM" >/dev/null 2>&1
vm grep PRETTY_NAME /etc/os-release
limactl copy "$ROOT/scripts/install.sh" "$VM:/tmp/install.sh"
limactl copy "$WORK/servera-$V1.tar" "$VM:/tmp/servera-$V1.tar"
limactl copy "$WORK/servera-$V2.tar" "$VM:/tmp/servera-$V2.tar"
ok "VM up, files copied"

step "The installer's questions through curl | sudo bash"
# As a person runs it, on a terminal: every question gets its answer, and "no" changes nothing.
limactl copy "$ROOT/scripts/get.sh" "$VM:/tmp/get.sh"
cat > "$WORK/ask.py" <<'PY'
import os, pty, select, sys, time
pid, fd = pty.fork()
if pid == 0:
    os.execvp("bash", ["bash", "--norc", "--noprofile", "-ic", "cat /tmp/get.sh | sudo bash"])
buf = b""
for question, answer in ((b"Dashboard hostname", b"\r"), (b"Email", b"\r"), (b"Continue?", b"n\r")):
    end = time.time() + 90
    while question not in buf:
        if time.time() > end:
            sys.exit("no question " + question.decode() + "; last: " + buf[-300:].decode(errors="replace"))
        if select.select([fd], [], [], 0.5)[0]:
            try:
                buf += os.read(fd, 4096)
            except OSError:
                sys.exit("ended before " + question.decode() + ": " + buf[-300:].decode(errors="replace"))
    buf = buf.split(question, 1)[1]
    os.write(fd, answer)
print("answered")
PY
limactl copy "$WORK/ask.py" "$VM:/tmp/ask.py"
grep -q answered <<<"$(vm python3 /tmp/ask.py 2>&1 | tee /dev/stderr)" || fail "the installer stopped at a question"
vmsh "test ! -e /opt/servera/.env" || fail "answering no installed something"
ok "all questions answered, and no is no"

step "A name that is no slice"
for name in 'a": 1, "b.slice' servera .slice a/b.slice a--b.slice -a.slice a-.slice; do
  check "refused: $name" "--cgroup-parent takes the name of a systemd slice" "bash /tmp/install.sh --cgroup-parent '$name' --yes"
done
vmsh "test ! -e /etc/docker" || fail "a refused name changed something"

step "Install $V1"
vmsh "bash /tmp/install.sh --version $V1 --images /tmp/servera-$V1.tar --panel-domain servera.test --apps-domain apps.servera.test --tls internal --cgroup-parent servera.slice --yes" 2>&1 | tail -15
check "control plane healthy on $V1" "\"$V1\"" "curl -fsS http://127.0.0.1:8080/healthz"
check "firewall active" "Status: active" "ufw status"
check "secrets file is private (600)" "600" "stat -c %a /opt/servera/.env"
# The mesh takes its key even with one server; the host's AppArmor profiles apply in the helper too.
for _ in $(seq 1 20); do grep -q '=$' <<<"$(vmsh "docker exec servera-mesh wg show servera0 public-key" 2>/dev/null)" && break; sleep 3; done
check "server mesh has its key" "=" "docker exec servera-mesh wg show servera0 public-key"
check "Docker live-restore on" '"live-restore": true' "cat /etc/docker/daemon.json"
in_slice "after installing"

step "Owner, a deployed app, HTTPS through the edge"
# Through the edge over HTTPS: the session cookie is Secure.
API="curl -fsSk --resolve servera.test:443:127.0.0.1 -c /tmp/jar -b /tmp/jar -H Content-Type:application/json -H Origin:https://servera.test https://servera.test/api/v1"
OWNER='"email":"owner@example.com","name":"Owner","password":"vm-test-password-123"'
# curl -f prints only the status: 403 is the missing-token refusal.
check "setup refused without the setup token" "403" "$API/setup -d '{$OWNER}'"
SETUP_TOKEN=$(vmsh "sed -n 's/^SERVERA_SETUP_TOKEN=//p' /opt/servera/.env")
[ -n "$SETUP_TOKEN" ] || fail "installer wrote no SERVERA_SETUP_TOKEN"
vmsh "$API/setup -d '{$OWNER,\"setupToken\":\"$SETUP_TOKEN\"}' >/dev/null" || fail "setup with the token"
ok "owner created with the setup token"
PROJECT=$(vmsh "$API/projects -d '{\"name\":\"vmtest\"}'" | python3 -c 'import sys,json; print(json.load(sys.stdin)["project"]["id"])')
SVC=$(vmsh "$API/projects/$PROJECT/services -d '{\"name\":\"hello\",\"source\":{\"type\":\"image\",\"image\":\"traefik/whoami:v1.10\"},\"deploy\":true}'" | python3 -c 'import sys,json; print(json.load(sys.stdin)["id"])')
ENV=$(vmsh "$API/projects/$PROJECT" | python3 -c 'import sys,json; print(json.load(sys.stdin)["environments"][0]["id"])')
HOST=$(vmsh "$API/services/$SVC/domains?environment=$ENV -d '{}'" | python3 -c 'import sys,json; print(json.load(sys.stdin)["hostname"])')
fetch() { vmsh "curl -fsSk --max-time 10 --resolve $HOST:443:127.0.0.1 https://$HOST/" 2>/dev/null; }
for _ in $(seq 1 60); do grep -q Hostname <<<"$(fetch)" && break; sleep 3; done
check "app answers on https://$HOST (internal CA)" "Hostname" "curl -fsSk --max-time 10 --resolve $HOST:443:127.0.0.1 https://$HOST/"
check "dashboard served by the edge over HTTPS" "needsSetup" "curl -fsSk --resolve servera.test:443:127.0.0.1 https://servera.test/api/v1/setup"
check "object storage running" "servera-storage" "docker ps --format '{{.Names}}'"
check "S3 endpoint served by the edge over HTTPS" "AccessDenied" "curl -sSk --resolve s3.apps.servera.test:443:127.0.0.1 https://s3.apps.servera.test/any-bucket/key"

step "Host hardening and disk health"
check "SSH accepts keys only" "passwordauthentication no" "sshd -T | grep -i '^passwordauthentication'"
check "hourly SMART check scheduled" "servera-disk-health.timer" "systemctl list-timers --all servera-disk-health.timer"
# A software RAID 1 of two loop devices, then one of them fails: the dashboard must say so.
vmsh "apt-get install -y -qq mdadm >/dev/null 2>&1; truncate -s 64M /var/tmp/raid-a /var/tmp/raid-b
  A=\$(losetup -f --show /var/tmp/raid-a); B=\$(losetup -f --show /var/tmp/raid-b)
  yes | mdadm --create /dev/md9 --level=1 --raid-devices=2 --run \$A \$B >/dev/null 2>&1; echo \$A > /var/tmp/raid-a.dev" || fail "create a test RAID array"
nodes_json() { vmsh "$API/nodes"; }
for _ in $(seq 1 20); do grep -q '"md9"' <<<"$(nodes_json)" && break; sleep 3; done
md9() { nodes_json | python3 -c 'import sys,json; a=[x for n in json.load(sys.stdin) for x in ((n.get("capacity") or {}).get("storage") or {}).get("arrays",[]) if x["name"]=="md9"]; print("%s %d/%d" % (a[0]["level"], a[0]["active"], a[0]["devices"]) if a else "missing")'; }
[ "$(md9)" = "raid1 2/2" ] && ok "the agent reports the healthy RAID 1 array" || fail "md9 reported as: $(md9)"
vmsh "mdadm /dev/md9 --fail \$(cat /var/tmp/raid-a.dev) >/dev/null 2>&1"
for _ in $(seq 1 40); do grep -q "raid:md9" <<<"$(vmsh "$API/settings/notifications")" && break; sleep 3; done
check "a degraded array raises a platform alert" "RAID array md9" "$API/settings/notifications"
vmsh "mdadm --stop /dev/md9 >/dev/null 2>&1; losetup -D; rm -f /var/tmp/raid-*"

step "Run the installer again (idempotent)"
# With another slice, which daemon.json does not get: it is there already, and the installer says so.
AGAIN=$(vmsh "bash /tmp/install.sh --version $V1 --images /tmp/servera-$V1.tar --cgroup-parent other.slice --yes" 2>&1) ||
  fail "the second run: $(tail -c 400 <<<"$AGAIN")"
tail -3 <<<"$AGAIN"
grep -qF "for Docker's containers to go in other.slice it needs" <<<"$AGAIN" || fail "no word about the other slice: $AGAIN"
ok "another slice is warned about"
in_slice "after re-running the installer"
check "app still answers after re-running the installer" "Hostname" "curl -fsSk --max-time 10 --resolve $HOST:443:127.0.0.1 https://$HOST/"

step "Upgrade to $V2"
vmsh "docker load -q -i /tmp/servera-$V2.tar >/dev/null && /opt/servera/upgrade.sh --version $V2 --no-pull" 2>&1 | tail -3
check "control plane on $V2" "\"$V2\"" "curl -fsS http://127.0.0.1:8080/healthz"
in_slice "after the upgrade"
check "pre-upgrade database backup kept" "before-upgrade.dump" "ls /var/lib/servera/upgrade-backups/"
check "app kept serving through the upgrade" "Hostname" "curl -fsSk --max-time 10 --resolve $HOST:443:127.0.0.1 https://$HOST/"

step "Reboot"
limactl stop "$VM" >/dev/null 2>&1
limactl start "$VM" >/dev/null 2>&1
for _ in $(seq 1 60); do grep -q "\"$V2\"" <<<"$(vmsh "curl -fsS http://127.0.0.1:8080/healthz" 2>/dev/null)" && break; sleep 3; done
check "control plane back after reboot" "\"$V2\"" "curl -fsS http://127.0.0.1:8080/healthz"
in_slice "after the reboot"
for _ in $(seq 1 60); do grep -q Hostname <<<"$(fetch)" && break; sleep 3; done
check "app back after reboot" "Hostname" "curl -fsSk --max-time 10 --resolve $HOST:443:127.0.0.1 https://$HOST/"

printf '\n\033[1;32mVM installation test passed.\033[0m\n'
