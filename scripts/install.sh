#!/usr/bin/env bash
# Servera installer for a single Ubuntu server (24.04 LTS or 26.04 LTS).
#
#   curl -fsSL <url>/install.sh | sudo bash -s -- \
#     --panel-domain servera.example.com --apps-domain apps.example.com
#
# What it does (idempotent: running it again upgrades in place and keeps your data):
#   1. checks the OS, architecture, memory, disk and that ports 80/443 are free
#   2. installs Docker Engine from Docker's official apt repository and configures it
#      (log rotation, live-restore so containers survive Docker restarts, address pools)
#   3. hardens the host: firewall (SSH, 80, 443), unattended security upgrades, SSH with keys
#      only (when a key is installed, so nobody is locked out), disk and RAID health checks
#   4. creates /opt/servera with generated secrets (/opt/servera/.env, mode 600)
#   5. pulls the signed release images from GHCR (or builds them from source with --build)
#   6. starts the stack and waits until the control plane is healthy; on an existing
#      installation it upgrades through /opt/servera/upgrade.sh, which backs up the
#      control-plane database first and rolls back automatically if the new version is unhealthy
#
# Adding a node to an existing installation (Nodes → Add node in the dashboard gives the command):
#
#   curl -fsSL https://servera.example.com/install.sh -o install.sh && \
#     sudo bash install.sh --join https://servera.example.com --node-token srvnode_...
#
# Flags:
#   --join URL            join an existing installation as a worker node (with --node-token)
#   --node-token TOKEN    node token from the dashboard
#   --witness             with --join: a server that only votes on automatic takeover (ADR 0033)
#                         and takes no work; 1 GB of RAM and 10 GB of disk are enough
#   --no-public-address   with --join: a machine behind a router (at home, an office, a VM on a
#                         laptop) that nothing on the internet reaches (ADR 0085). It opens no
#                         ports, runs only what is moved to it, and reaches the other servers
#                         through their public addresses
#   --panel-domain HOST   dashboard hostname (DNS A/AAAA record must point to this server)
#   --apps-domain DOMAIN  base domain for generated service domains (wildcard DNS *.DOMAIN)
#   --email EMAIL         contact for Let's Encrypt (optional)
#   --version V           release to install or upgrade to (default: latest)
#   --registry PREFIX     image prefix (default: ghcr.io/servera-build/servera)
#   --registry-user U     registry login for private images (with --registry-token)
#   --registry-token T    a GitHub token with read:packages (private images only)
#   --build               build the images from source instead of pulling releases
#   --images FILE         offline install: load the images from a `docker save` archive
#                         (servera-server and servera-agent of --version) instead of pulling
#   --tunnel              a first server with no public address (at home, behind any router),
#                         reached through a Cloudflare Tunnel (ADR 0086). Needs a Cloudflare API
#                         token (asked for, or CLOUDFLARE_API_TOKEN) with Account → Cloudflare
#                         Tunnel → Edit, Zone → Zone → Read and Zone → DNS → Edit; the apps domain
#                         must be a zone itself (example.com), see --deep-certificates
#   --deep-certificates   with --tunnel: the apps domain may be below a zone (apps.example.com);
#                         its zone needs Advanced Certificate Manager or Total TLS
#   --tls MODE            acme (Let's Encrypt, default), internal (own CA, for servers that are
#                         not reachable from the internet) or none
#   --ref REF             with --build: git branch, tag or full commit hash (default: main); with
#                         several servers, give them all the same commit
#   --repo URL            with --build: git repository (default: https://github.com/servera-build/servera.git)
#   --no-firewall         do not touch the firewall
#   --keep-ssh-passwords  leave SSH password login as it is
#   --yes                 do not ask for confirmation
set -euo pipefail

SERVERA_DIR=/opt/servera
DATA_DIR=/var/lib/servera
REPO=https://github.com/servera-build/servera.git
REF=main
PANEL_DOMAIN=""
APPS_DOMAIN=""
EMAIL=""
FIREWALL=1
SSH_KEYS_ONLY=1
ASSUME_YES=0
JOIN_URL=""
WITNESS=0
NO_PUBLIC=0
TUNNEL=0
DEEP_CERTS=0
NODE_TOKEN=""
VERSION_TAG=latest
REGISTRY=ghcr.io/servera-build/servera
REGISTRY_USER=""
REGISTRY_TOKEN=""
BUILD=0
IMAGES_FILE=""
TLS_MODE=""

log()  { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mwarning:\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case $1 in
    --panel-domain) PANEL_DOMAIN=$2; shift 2 ;;
    --apps-domain)  APPS_DOMAIN=$2; shift 2 ;;
    --email)        EMAIL=$2; shift 2 ;;
    --ref)          REF=$2; shift 2 ;;
    --version)      VERSION_TAG=$2; shift 2 ;;
    --registry)     REGISTRY=$2; shift 2 ;;
    --registry-user)  REGISTRY_USER=$2; shift 2 ;;
    --registry-token) REGISTRY_TOKEN=$2; shift 2 ;;
    --build)        BUILD=1; shift ;;
    --images)       IMAGES_FILE=$2; shift 2 ;;
    --tls)          TLS_MODE=$2; shift 2 ;;
    --repo)         REPO=$2; shift 2 ;;
    --no-firewall)  FIREWALL=0; shift ;;
    --keep-ssh-passwords) SSH_KEYS_ONLY=0; shift ;;
    --join)         JOIN_URL=${2%/}; shift 2 ;;
    --node-token)   NODE_TOKEN=$2; shift 2 ;;
    --witness)      WITNESS=1; shift ;;
    --no-public-address) NO_PUBLIC=1; shift ;;
    --tunnel)       TUNNEL=1; shift ;;
    --deep-certificates) DEEP_CERTS=1; shift ;;
    --yes|-y)       ASSUME_YES=1; shift ;;
    -h|--help)      sed -n '2,40p' "$0"; exit 0 ;;
    *) die "unknown option: $1" ;;
  esac
done

# ---- 1. preflight -----------------------------------------------------------------------

[ "$(id -u)" -eq 0 ] || die "run as root (sudo)"
. /etc/os-release
[ "${ID:-}" = "ubuntu" ] || die "Servera supports Ubuntu 24.04 and 26.04 (found ${PRETTY_NAME:-unknown})"
case ${VERSION_ID:-} in
  24.04|26.04) ;;
  *) die "Servera supports Ubuntu 24.04 and 26.04 LTS (found $VERSION_ID)" ;;
esac
ARCH=$(dpkg --print-architecture)
case $ARCH in amd64|arm64) ;; *) die "unsupported architecture $ARCH" ;; esac

MEM_MB=$(awk '/MemTotal/ {print int($2/1024)}' /proc/meminfo)
if [ "$WITNESS" -eq 1 ]; then
  # A witness runs the agent and its voter only (ADR 0033).
  [ "$MEM_MB" -ge 900 ] || die "a witness needs at least 1 GB of RAM (found ${MEM_MB} MB)"
else
  [ "$MEM_MB" -ge 1800 ] || die "at least 2 GB of RAM is required (found ${MEM_MB} MB); a server that only votes on automatic takeover can join with --witness"
fi
DISK_GB=$(df -BG --output=avail / | tail -1 | tr -dc '0-9')
if [ "$WITNESS" -eq 1 ]; then
  [ "$DISK_GB" -ge 10 ] || die "a witness needs at least 10 GB of free disk space (found ${DISK_GB} GB)"
else
  [ "$DISK_GB" -ge 20 ] || die "at least 20 GB of free disk space is required (found ${DISK_GB} GB)"
fi

# Existing install: keep its settings unless overridden.
if [ -f "$SERVERA_DIR/.env" ]; then
  # The image template holds <major>, which the shell would read as a redirection (written
  # unquoted by the first version that had it); the installer sets it again below anyway.
  eval "$(grep -Ev '^SERVERA_(POSTGRES|FUNCTION)_IMAGE=' "$SERVERA_DIR/.env")"
  PANEL_DOMAIN=${PANEL_DOMAIN:-${SERVERA_PANEL_DOMAIN:-}}
  APPS_DOMAIN=${APPS_DOMAIN:-${SERVERA_BASE_DOMAIN:-}}
  EMAIL=${EMAIL:-${SERVERA_ACME_EMAIL:-}}
  UPGRADE=1
else
  UPGRADE=0
fi

ask() { # var prompt
  local v
  if [ -z "${!1}" ]; then
    local flag=${1,,}
    [ -t 0 ] || die "--${flag//_/-} is required when not running interactively"
    read -r -p "$2: " v
    printf -v "$1" '%s' "$v"
  fi
}
if [ -n "$JOIN_URL" ]; then
  [[ $JOIN_URL =~ ^https?:// ]] || die "--join must be the dashboard URL, e.g. https://servera.example.com"
  [ -n "$NODE_TOKEN" ] || die "--node-token is required with --join"
  if [ "$UPGRADE" -eq 1 ] && [ -z "${SERVERA_SERVER_URL:-}" ]; then
    die "this server already runs a full Servera installation"
  fi
  # A witness exists to vote, and a server without a public address does not (ADR 0085).
  [ "$WITNESS" -eq 0 ] || [ "$NO_PUBLIC" -eq 0 ] || die "--witness needs a public address: a server behind a router does not vote"
elif [ "$WITNESS" -eq 1 ]; then
  die "--witness joins an existing installation: use it with --join"
elif [ "$NO_PUBLIC" -eq 1 ]; then
  die "--no-public-address joins an existing installation: use it with --join (a first server with no public address installs with --tunnel)"
else
  ask PANEL_DOMAIN "Dashboard hostname (e.g. servera.example.com)"
  ask APPS_DOMAIN "Base domain for apps (e.g. apps.example.com, needs wildcard DNS)"
  case ${TLS_MODE:-${SERVERA_TLS_MODE:-acme}} in
    acme|internal|none) ;;
    *) die "--tls must be acme, internal or none" ;;
  esac
  # Optional: Let's Encrypt no longer sends expiry warnings, and certificates renew on their own.
  if [ "${TLS_MODE:-${SERVERA_TLS_MODE:-acme}}" = acme ] && [ -z "$EMAIL" ] && [ -t 0 ]; then
    read -r -p "Email for Let's Encrypt (optional, Enter to skip): " EMAIL
  fi
  for d in "$PANEL_DOMAIN" "$APPS_DOMAIN"; do
    [[ $d =~ ^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$ ]] || die "invalid domain: $d"
  done
  [ -z "$EMAIL" ] || [[ $EMAIL =~ ^[^@[:space:]]+@[^@[:space:]]+\.[^@[:space:]]+$ ]] || die "invalid email: $EMAIL"
fi
[ "$TUNNEL" -eq 0 ] || [ -z "$JOIN_URL" ] || die "--tunnel installs a first server; a server joins with --join"
[ "$DEEP_CERTS" -eq 0 ] || [ "$TUNNEL" -eq 1 ] || die "--deep-certificates goes with --tunnel"

# A first server reached through a Cloudflare Tunnel (ADR 0086): Cloudflare holds the certificates,
# and the control plane keeps the tunnel and the records with this token. Checked before anything is
# installed.
if [ "$TUNNEL" -eq 1 ]; then
  TLS_MODE=none
  CF_TOKEN=${CLOUDFLARE_API_TOKEN:-${SERVERA_CLOUDFLARE_TOKEN:-}}
  if [ -z "$CF_TOKEN" ]; then
    [ -t 0 ] || die "--tunnel needs a Cloudflare API token: set CLOUDFLARE_API_TOKEN"
    read -r -s -p "Cloudflare API token (Account → Cloudflare Tunnel → Edit; Zone → Zone → Read, DNS → Edit): " CF_TOKEN
    echo
  fi
  [ -n "$CF_TOKEN" ] || die "no Cloudflare API token"
  command -v python3 >/dev/null || die "python3 is needed to check the Cloudflare token"
  cf_get() { curl -fsS --max-time 20 -H "Authorization: Bearer $CF_TOKEN" "https://api.cloudflare.com/client/v4$1" 2>/dev/null; }
  ZONES_JSON=$(cf_get "/zones?per_page=50") || die "Cloudflare refused the token (it may be wrong, expired or lack Zone → Zone → Read)"
  CF_ACCOUNT=$(PANEL="$PANEL_DOMAIN" APPS="$APPS_DOMAIN" DEEP="$DEEP_CERTS" python3 -c '
import json, os, sys
zones = json.load(sys.stdin).get("result") or []
def zone(host):
    best = None
    for z in zones:
        n = z["name"].lower()
        if (host == n or host.endswith("." + n)) and (best is None or len(n) > len(best["name"])):
            best = z
    return best
panel, apps = zone(os.environ["PANEL"]), zone(os.environ["APPS"])
for host, z in ((os.environ["PANEL"], panel), (os.environ["APPS"], apps)):
    if z is None:
        sys.exit("error: " + host + " is not in a zone this Cloudflare token can read")
if panel["account"]["id"] != apps["account"]["id"]:
    sys.exit("error: the dashboard and the apps domain are in different Cloudflare accounts")
if os.environ["DEEP"] != "1" and apps["name"].lower() != os.environ["APPS"]:
    sys.exit("error: the apps domain must be a zone itself (" + apps["name"] + ", not " + os.environ["APPS"] + "): Cloudflare'"'"'s free certificate covers one level of names below a zone. With Advanced Certificate Manager or Total TLS on that zone, add --deep-certificates")
print(panel["account"]["id"])
' <<<"$ZONES_JSON") || die "${CF_ACCOUNT:-the Cloudflare check failed}"
  cf_get "/accounts/$CF_ACCOUNT/cfd_tunnel?per_page=1" >/dev/null ||
    die "the Cloudflare token cannot manage tunnels: give it Account → Cloudflare Tunnel → Edit"
fi

# A server behind a router publishes nothing: its edge listens on this machine only (ADR 0085, 0086).
if [ "$UPGRADE" -eq 0 ] && [ "$NO_PUBLIC" -eq 0 ] && [ "$TUNNEL" -eq 0 ]; then
  for port in 80 443; do
    if [ -n "$(ss -ltnH "sport = :$port")" ]; then
      die "port $port is already in use; Servera's edge proxy needs ports 80 and 443"
    fi
  done
fi

PUBLIC_IP=$(curl -fsS4 --max-time 5 https://api.ipify.org 2>/dev/null || true)
check_dns() {
  local host=$1 resolved
  resolved=$(getent ahostsv4 "$host" | awk '{print $1; exit}' || true)
  if [ -z "$resolved" ]; then
    warn "$host does not resolve yet; certificates are issued once DNS points to ${PUBLIC_IP:-this server}"
  elif [ -n "$PUBLIC_IP" ] && [ "$resolved" != "$PUBLIC_IP" ]; then
    warn "$host resolves to $resolved, but this server's public IP is $PUBLIC_IP"
  fi
}
if [ "$NO_PUBLIC" -eq 0 ] && [ "$TUNNEL" -eq 0 ]; then
  [ -n "$PUBLIC_IP" ] || die "could not determine this server's public IPv4 address (needed for the node mesh)"
  # Not proof (a cloud server's public address is often not on its interface either), but the
  # usual sign of a machine behind a router, which the other servers cannot reach.
  if [ -n "$JOIN_URL" ] && ! ip -4 -o addr show 2>/dev/null | grep -qF " $PUBLIC_IP/"; then
    warn "$PUBLIC_IP is not on any of this machine's interfaces. If it is behind a router (at home, in an office) and UDP 51820 is not forwarded to it, run the installer again with --no-public-address"
  fi
fi
if [ -z "$JOIN_URL" ] && [ "$TUNNEL" -eq 0 ]; then
  check_dns "$PANEL_DOMAIN"
  check_dns "servera-dns-check.$APPS_DOMAIN"
fi

if [ -n "$JOIN_URL" ]; then
  cat <<EOF

  Servera node: joining $JOIN_URL
    mesh endpoint $( [ "$NO_PUBLIC" -eq 1 ] && echo "none: no public address, it connects out to the other servers" || echo "$PUBLIC_IP:51820 (UDP, must be reachable from the other nodes)" )
    images        $( [ "$BUILD" -eq 1 ] && echo "built from $REPO @ $REF" || echo "$REGISTRY-*:$VERSION_TAG" )

EOF
else
  cat <<EOF

  Servera $( [ "$UPGRADE" -eq 1 ] && echo upgrade || echo installation )
    dashboard     $( { [ "${TLS_MODE:-${SERVERA_TLS_MODE:-acme}}" = none ] && [ "$TUNNEL" -eq 0 ]; } && echo http || echo https )://$PANEL_DOMAIN
    app domains   https://<service>-<project>.$APPS_DOMAIN$( [ "$TUNNEL" -eq 1 ] && printf '\n    reached via   a Cloudflare Tunnel (no public address; HTTP only, under Cloudflare'"'"'s terms)' )
    ACME email    $EMAIL
    images        $( [ "$BUILD" -eq 1 ] && echo "built from $REPO @ $REF" || echo "$REGISTRY-*:$VERSION_TAG" )
    directory     $SERVERA_DIR (config), $DATA_DIR (backups, builds)

EOF
fi
if [ "$ASSUME_YES" -eq 0 ] && [ -t 0 ]; then
  read -r -p "Continue? [y/N] " a
  [[ $a =~ ^[Yy]$ ]] || exit 1
fi

export DEBIAN_FRONTEND=noninteractive

# apt_get runs apt-get, waiting for another package manager to finish first: a new server often
# runs its unattended upgrades in its first minutes, and apt-get fails at once on their lock.
apt_get() {
  local out rc i
  for i in $(seq 1 90); do
    rc=0
    out=$(apt-get -o DPkg::Lock::Timeout=10 "$@" 2>&1) || rc=$?
    [ "$rc" -eq 0 ] && { printf '%s' "$out"; return 0; }
    case "$out" in
      *"Could not get lock"* | *"Unable to acquire the dpkg"* | *"Unable to lock"*)
        [ "$i" -eq 1 ] && log "Waiting for another package manager (unattended upgrades) to finish"
        sleep 10 ;;
      *) printf '%s\n' "$out" >&2; return "$rc" ;;
    esac
  done
  printf '%s\n' "$out" >&2
  return "$rc"
}

# ---- 2. Docker ---------------------------------------------------------------------------

if ! command -v docker >/dev/null 2>&1; then
  log "Installing Docker Engine from Docker's apt repository"
  apt_get update -qq
  apt_get install -y -qq ca-certificates curl gnupg >/dev/null
  install -m 0755 -d /etc/apt/keyrings
  curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
  chmod a+r /etc/apt/keyrings/docker.asc
  echo "deb [arch=$ARCH signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu $VERSION_CODENAME stable" \
    > /etc/apt/sources.list.d/docker.list
  apt_get update -qq
  apt_get install -y -qq docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin >/dev/null
fi

log "Configuring Docker"
mkdir -p /etc/docker
DAEMON_JSON=/etc/docker/daemon.json
WANT_DAEMON='{
  "live-restore": true,
  "log-driver": "json-file",
  "log-opts": { "max-size": "20m", "max-file": "5" },
  "default-address-pools": [ { "base": "10.200.0.0/16", "size": 24 } ]
}'
if [ ! -f "$DAEMON_JSON" ]; then
  echo "$WANT_DAEMON" > "$DAEMON_JSON"
  systemctl restart docker
elif ! grep -q '"live-restore": true' "$DAEMON_JSON"; then
  warn "$DAEMON_JSON exists and was not changed; recommended settings:"
  echo "$WANT_DAEMON" >&2
fi
systemctl enable --now docker >/dev/null 2>&1

# ---- 3. host hardening -------------------------------------------------------------------

log "Enabling unattended security upgrades"
apt_get install -y -qq unattended-upgrades >/dev/null
echo 'APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";' > /etc/apt/apt.conf.d/20auto-upgrades

# Disk health: the agent reads RAID state itself (/proc/mdstat) but must not touch the disks, so
# a host timer writes SMART results for it every hour (alerts: node.raid_degraded,
# node.disk_failing). On a VM without SMART the folder stays empty and nothing is reported.
log "Setting up disk health checks (SMART, RAID)"
apt_get install -y -qq smartmontools >/dev/null
install -d -m 0755 "$DATA_DIR/host-health"
cat >/usr/local/sbin/servera-disk-health <<'SCRIPT'
#!/bin/sh
# Written by the Servera installer: SMART results per disk for the Servera agent.
set -u
out=/var/lib/servera/host-health/smart
tmp=$(mktemp -d /var/lib/servera/host-health/.smart.XXXXXX)
smartctl --scan | while read -r dev _ type _; do
  # smartctl's exit code is a bit mask that is non-zero for warnings too; the JSON says it all.
  smartctl --json=c -H -A -i -d "$type" "$dev" >"$tmp/$(basename "$dev").json" 2>/dev/null || true
done
chmod 0755 "$tmp"
rm -rf "$out.old"
[ -d "$out" ] && mv "$out" "$out.old"
mv "$tmp" "$out" && rm -rf "$out.old"
SCRIPT
chmod 0755 /usr/local/sbin/servera-disk-health
cat >/etc/systemd/system/servera-disk-health.service <<'UNIT'
[Unit]
Description=Servera disk health (SMART) for the agent

[Service]
Type=oneshot
ExecStart=/usr/local/sbin/servera-disk-health
UNIT
cat >/etc/systemd/system/servera-disk-health.timer <<'UNIT'
[Unit]
Description=Servera disk health check every hour

[Timer]
OnBootSec=2min
OnUnitActiveSec=1h
RandomizedDelaySec=5min

[Install]
WantedBy=timers.target
UNIT
systemctl daemon-reload
systemctl enable --now servera-disk-health.timer >/dev/null 2>&1
systemctl start servera-disk-health.service >/dev/null 2>&1 || warn "the first disk health check failed; see journalctl -u servera-disk-health"

# SSH: keys only. Bots try passwords against every public address all day; with password login
# off they have nothing to try. Only done when root or the user running the installer already
# has a key, so this can never lock anyone out.
if [ "$SSH_KEYS_ONLY" -eq 1 ]; then
  have_key=0
  for f in /root/.ssh/authorized_keys ${SUDO_USER:+"/home/$SUDO_USER/.ssh/authorized_keys"}; do
    [ -s "$f" ] && grep -qE '^(ssh-|ecdsa-|sk-)' "$f" && have_key=1
  done
  if [ "$have_key" -eq 1 ]; then
    log "SSH: key login only"
    printf '%s\n' '# Written by the Servera installer: SSH keys only (--keep-ssh-passwords to skip).' \
      'PasswordAuthentication no' 'KbdInteractiveAuthentication no' 'PermitRootLogin prohibit-password' \
      'PubkeyAuthentication yes' 'MaxAuthTries 4' >/etc/ssh/sshd_config.d/10-servera.conf
    if sshd -t 2>/dev/null; then
      systemctl reload ssh 2>/dev/null || systemctl reload sshd 2>/dev/null || true
    else
      rm -f /etc/ssh/sshd_config.d/10-servera.conf
      warn "the SSH configuration did not validate; SSH was left unchanged"
    fi
  else
    warn "no SSH key is installed for root${SUDO_USER:+ or $SUDO_USER}: password login stays on. Add a key and run the installer again."
  fi
fi

if [ "$FIREWALL" -eq 1 ] && { [ "$NO_PUBLIC" -eq 1 ] || [ "$TUNNEL" -eq 1 ]; }; then
  # Nothing reaches it from outside: SSH stays open for its owner, the mesh is outgoing.
  log "Configuring the firewall (SSH)"
  apt_get install -y -qq ufw >/dev/null
  SSH_PORT=$(ss -ltnpH 2>/dev/null | awk '/sshd/ {split($4,a,":"); print a[length(a)]; exit}')
  ufw allow "${SSH_PORT:-22}/tcp" >/dev/null
  ufw --force enable >/dev/null
elif [ "$FIREWALL" -eq 1 ]; then
  log "Configuring the firewall (SSH, HTTP, HTTPS)"
  apt_get install -y -qq ufw >/dev/null
  SSH_PORT=$(ss -ltnpH 2>/dev/null | awk '/sshd/ {split($4,a,":"); print a[length(a)]; exit}')
  ufw allow "${SSH_PORT:-22}/tcp" >/dev/null
  ufw allow 80/tcp >/dev/null
  ufw allow 443/tcp >/dev/null
  ufw allow 443/udp >/dev/null
  ufw allow 51820/udp >/dev/null # WireGuard mesh between nodes
  # TCP proxies (public database ports). Docker-published ports bypass ufw anyway; this rule
  # documents the range (SERVERA_TCP_PROXY_PORTS) and keeps it open if that ever changes.
  ufw allow 20000:29999/tcp >/dev/null
  ufw --force enable >/dev/null
fi

# ---- 4. configuration --------------------------------------------------------------------

log "Preparing $SERVERA_DIR"
install -d -m 0750 "$SERVERA_DIR"
install -d -m 0700 "$DATA_DIR" "$DATA_DIR/backups" "$DATA_DIR/builds"
rand_hex() { openssl rand -hex "$1"; }
if [ -n "$JOIN_URL" ]; then
  WS_URL="${JOIN_URL/#https:/wss:}"
  WS_URL="${WS_URL/#http:/ws:}"
  umask 077
  {
    echo "# Servera worker node. The node token authenticates this server to the control plane."
    echo "SERVERA_SERVER_URL=$WS_URL/api/agent/connect"
    echo "SERVERA_NODE_TOKEN=$NODE_TOKEN"
    if [ "$NO_PUBLIC" -eq 1 ]; then
      # Behind a router (ADR 0085): no endpoint, and the edge listens on this machine only, on
      # ports Docker picks, so nothing is published and nothing already on 80/443 is in the way.
      echo "SERVERA_MESH_ENDPOINT="
      echo "SERVERA_NO_PUBLIC_ADDRESS=1"
      echo "SERVERA_EDGE_HTTP=127.0.0.1:"
      echo "SERVERA_EDGE_HTTPS=127.0.0.1:"
    else
      echo "SERVERA_MESH_ENDPOINT=$PUBLIC_IP:51820"
    fi
    [ "$WITNESS" -eq 1 ] && echo "SERVERA_WITNESS=1"
    echo "SERVERA_AGENT_IMAGE="
  } > "$SERVERA_DIR/.env"
  umask 022
elif [ "$UPGRADE" -eq 0 ]; then
  umask 077
  {
    echo "# Servera configuration. Keep a copy of SERVERA_SECRET_KEY outside this server:"
    echo "# without it, encrypted variables and the backup recovery key cannot be decrypted."
    echo "SERVERA_DB_PASSWORD=$(rand_hex 24)"
    echo "SERVERA_SECRET_KEY=$(openssl rand -base64 32)"
    echo "SERVERA_NODE_TOKEN=$(rand_hex 32)"
    echo "# Needed once, to create the owner account in the dashboard."
    echo "SERVERA_SETUP_TOKEN=$(rand_hex 16)"
    echo "SERVERA_STORAGE_RPC_SECRET=$(rand_hex 32)"
    echo "SERVERA_STORAGE_ADMIN_TOKEN=$(rand_hex 32)"
    echo "SERVERA_NODE_NAME=$(hostname -s)"
    echo "SERVERA_PANEL_DOMAIN=$PANEL_DOMAIN"
    echo "SERVERA_BASE_DOMAIN=$APPS_DOMAIN"
    echo "SERVERA_ACME_EMAIL=$EMAIL"
    echo "SERVERA_TLS_MODE=${TLS_MODE:-acme}"
    if [ "$TUNNEL" -eq 1 ]; then
      # Reached through a Cloudflare Tunnel (ADR 0086): no endpoint, the edge on this machine
      # only, and the token the control plane keeps the tunnel and its records with.
      echo "SERVERA_TUNNEL=cloudflare"
      echo "SERVERA_CLOUDFLARE_TOKEN=$CF_TOKEN"
      echo "SERVERA_MESH_ENDPOINT="
      echo "SERVERA_EDGE_HTTP=127.0.0.1:"
      echo "SERVERA_EDGE_HTTPS=127.0.0.1:"
    else
      echo "SERVERA_MESH_ENDPOINT=$PUBLIC_IP:51820"
    fi
    echo "SERVERA_GITHUB_TOKEN="
    echo "SERVERA_SERVER_IMAGE="
    echo "SERVERA_AGENT_IMAGE="
  } > "$SERVERA_DIR/.env"
  umask 022
else
  sed -i "s|^SERVERA_PANEL_DOMAIN=.*|SERVERA_PANEL_DOMAIN=$PANEL_DOMAIN|; s|^SERVERA_BASE_DOMAIN=.*|SERVERA_BASE_DOMAIN=$APPS_DOMAIN|; s|^SERVERA_ACME_EMAIL=.*|SERVERA_ACME_EMAIL=$EMAIL|" "$SERVERA_DIR/.env"
  grep -q '^SERVERA_MESH_ENDPOINT=' "$SERVERA_DIR/.env" || echo "SERVERA_MESH_ENDPOINT=$PUBLIC_IP:51820" >> "$SERVERA_DIR/.env"
  # Added in later versions: generate what an older .env lacks.
  grep -q '^SERVERA_STORAGE_RPC_SECRET=' "$SERVERA_DIR/.env" || echo "SERVERA_STORAGE_RPC_SECRET=$(rand_hex 32)" >> "$SERVERA_DIR/.env"
  grep -q '^SERVERA_STORAGE_ADMIN_TOKEN=' "$SERVERA_DIR/.env" || echo "SERVERA_STORAGE_ADMIN_TOKEN=$(rand_hex 32)" >> "$SERVERA_DIR/.env"
  if [ -n "$TLS_MODE" ]; then
    grep -q '^SERVERA_TLS_MODE=' "$SERVERA_DIR/.env" && sed -i "s|^SERVERA_TLS_MODE=.*|SERVERA_TLS_MODE=$TLS_MODE|" "$SERVERA_DIR/.env" ||
      echo "SERVERA_TLS_MODE=$TLS_MODE" >> "$SERVERA_DIR/.env"
  fi
fi
chmod 600 "$SERVERA_DIR/.env"

# ---- 5. images ---------------------------------------------------------------------------

if [ "$BUILD" -eq 1 ]; then
  log "Building Servera from $REPO ($REF)"
  command -v git >/dev/null 2>&1 || apt_get install -y -qq git >/dev/null
  SRC="$SERVERA_DIR/src"
  # A fetch rather than a clone takes a commit as well as a branch or tag.
  if [ ! -d "$SRC/.git" ]; then
    git init -q "$SRC"
    git -C "$SRC" remote add origin "$REPO"
  fi
  git -C "$SRC" remote set-url origin "$REPO"
  git -C "$SRC" fetch -q --depth 1 origin "$REF" || die "cannot fetch $REF from $REPO"
  git -C "$SRC" checkout -q --force FETCH_HEAD
  VERSION=$(git -C "$SRC" rev-parse --short HEAD)
  NEW_SERVER=servera/server:$VERSION
  NEW_AGENT=servera/agent:$VERSION
  if [ -z "$JOIN_URL" ]; then
    docker build -q -f "$SRC/deploy/docker/Dockerfile" --target server --build-arg VERSION="$VERSION" -t "$NEW_SERVER" "$SRC" >/dev/null
  fi
  docker build -q -f "$SRC/deploy/docker/Dockerfile" --target agent --build-arg VERSION="$VERSION" -t "$NEW_AGENT" "$SRC" >/dev/null
  # Servera's PostgreSQL images (ADR 0027): every server may run a database, so every server builds
  # them (a witness runs none). Unchanged images come from the build cache.
  for major in 16 17 18; do
    [ "$WITNESS" -eq 1 ] && break
    log "Building PostgreSQL $major"
    docker build -q --build-arg PG_MAJOR="$major" -t "servera/postgres:$major-$VERSION" "$SRC/images/postgres" >/dev/null ||
      die "cannot build the PostgreSQL $major image"
  done
  POSTGRES_IMAGE='servera/postgres:<major>-<version>'
  # The edge (ADR 0063), versioned on its own.
  EDGE_IMAGE="servera/edge:$(cat "$SRC/images/edge/VERSION")"
  log "Building the edge"
  docker build -q -t "$EDGE_IMAGE" "$SRC/images/edge" >/dev/null || die "cannot build the edge image"
  # The function runtimes (ADR 0067), each versioned on its own; every server may run a function.
  for runtime in bun node python deno go php; do
    [ "$WITNESS" -eq 1 ] && break
    log "Building the $runtime runtime"
    docker build -q -t "servera/function-$runtime:$(cat "$SRC/images/functions/$runtime/VERSION")" "$SRC/images/functions/$runtime" >/dev/null ||
      die "cannot build the $runtime runtime image"
  done
  FUNCTION_IMAGE='servera/function-<runtime>:<version>'
else
  EDGE_IMAGE="" # the compose file's own, from the registry
  FUNCTION_IMAGE=
  POSTGRES_IMAGE="$REGISTRY-postgres:<major>-<version>"
  VERSION=$VERSION_TAG
  NEW_SERVER=$REGISTRY-server:$VERSION_TAG
  NEW_AGENT=$REGISTRY-agent:$VERSION_TAG
  if [ -n "$IMAGES_FILE" ]; then
    [ -f "$IMAGES_FILE" ] || die "no such file: $IMAGES_FILE"
    log "Loading images from $IMAGES_FILE"
    docker load -q -i "$IMAGES_FILE" >/dev/null || die "cannot load $IMAGES_FILE"
    docker image inspect "$NEW_AGENT" >/dev/null 2>&1 || die "$IMAGES_FILE does not contain $NEW_AGENT"
    [ -n "$JOIN_URL" ] || docker image inspect "$NEW_SERVER" >/dev/null 2>&1 || die "$IMAGES_FILE does not contain $NEW_SERVER"
  elif [ -n "$REGISTRY_TOKEN" ]; then
    log "Logging in to ${REGISTRY%%/*}"
    printf '%s' "$REGISTRY_TOKEN" | docker login "${REGISTRY%%/*}" -u "${REGISTRY_USER:-token}" --password-stdin >/dev/null ||
      die "registry login failed; check the token (it needs read:packages)"
  fi
  if [ -z "$IMAGES_FILE" ]; then
    log "Pulling Servera $VERSION_TAG"
    docker pull -q "$NEW_AGENT" >/dev/null || die "cannot pull $NEW_AGENT (private images need --registry-user and --registry-token)"
    [ -n "$JOIN_URL" ] || docker pull -q "$NEW_SERVER" >/dev/null || die "cannot pull $NEW_SERVER"
  fi
  if command -v cosign >/dev/null 2>&1; then
    # Signed by the release workflow of servera-build/servera; releases before the repository moved
    # (ADR 0074) were signed by tayfunerbilen/servera's.
    cosign verify "$NEW_AGENT" --certificate-identity-regexp '^https://github\.com/(servera-build|tayfunerbilen)/servera/' \
      --certificate-oidc-issuer https://token.actions.githubusercontent.com >/dev/null 2>&1 &&
      log "Signature of $NEW_AGENT verified" || warn "could not verify the image signature with cosign"
  fi
fi
# `latest` is resolved to the version it carries, and that exact version is pinned in .env, so
# a later pull of `latest` never changes what runs (ADR 0021).
if [ "$BUILD" -eq 0 ] && [ "$VERSION_TAG" = latest ]; then
  v=$(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.version"}}' "$NEW_AGENT" 2>/dev/null || true)
  if [ -n "$v" ]; then
    VERSION=$v
    docker tag "$NEW_AGENT" "$REGISTRY-agent:$v"
    NEW_AGENT=$REGISTRY-agent:$v
    if [ -z "$JOIN_URL" ]; then
      docker tag "$NEW_SERVER" "$REGISTRY-server:$v"
      NEW_SERVER=$REGISTRY-server:$v
    fi
  fi
fi
# The stack definition and the upgrade script come from the agent image.
SHARE="$SERVERA_DIR/share"
rm -rf "$SHARE" && mkdir -p "$SHARE"
cid=$(docker create "$NEW_AGENT")
docker cp -q "$cid:/usr/local/share/servera/." "$SHARE/"
docker rm -f "$cid" >/dev/null

# ---- 6. start ----------------------------------------------------------------------------

# An existing installation is upgraded by the new version's own upgrade script, which backs up
# the database and the current stack files before installing the new ones (ADR 0021).
# The image new databases get (ADR 0027): the server fills in <major> and its own <version>.
if [ -z "$JOIN_URL" ]; then
  sed -i '/^SERVERA_POSTGRES_IMAGE=/d' "$SERVERA_DIR/.env"
  echo "SERVERA_POSTGRES_IMAGE='$POSTGRES_IMAGE'" >> "$SERVERA_DIR/.env"
fi
sed -i '/^SERVERA_FUNCTION_IMAGE=/d' "$SERVERA_DIR/.env"
[ -z "$FUNCTION_IMAGE" ] || [ -n "$JOIN_URL" ] || echo "SERVERA_FUNCTION_IMAGE='$FUNCTION_IMAGE'" >> "$SERVERA_DIR/.env"
sed -i '/^SERVERA_EDGE_IMAGE=/d' "$SERVERA_DIR/.env"
[ -z "$EDGE_IMAGE" ] || echo "SERVERA_EDGE_IMAGE=$EDGE_IMAGE" >> "$SERVERA_DIR/.env"
if [ "$UPGRADE" -eq 1 ] && [ -z "$JOIN_URL" ] && docker inspect servera-server >/dev/null 2>&1; then
  log "Upgrading to $VERSION (database backup first, automatic rollback if unhealthy)"
  SERVERA_UPGRADE_HANDOFF=1 SERVERA_UPGRADE_STACK="$SHARE" bash "$SHARE/upgrade.sh" \
    --dir "$SERVERA_DIR" --server-image "$NEW_SERVER" --agent-image "$NEW_AGENT" --no-pull
  printf '\n  Servera %s is running.\n\n' "$VERSION"
  exit 0
fi
install -m 0755 "$SHARE/upgrade.sh" "$SERVERA_DIR/upgrade.sh"
if [ -n "$JOIN_URL" ]; then
  install -m 0644 "$SHARE/node-compose.yaml" "$SERVERA_DIR/compose.yaml"
else
  install -m 0644 "$SHARE/compose.yaml" "$SERVERA_DIR/compose.yaml"
fi
[ -f "$SERVERA_DIR/caddy.json" ] || install -m 0644 "$SHARE/caddy.json" "$SERVERA_DIR/caddy.json"
if [ -z "$JOIN_URL" ]; then
  install -m 0644 "$SHARE/garage.toml" "$SERVERA_DIR/garage.toml"
  install -d -m 0700 "$DATA_DIR/storage" "$DATA_DIR/storage/meta" "$DATA_DIR/storage/data"
fi

set_image() { sed -i "s|^$1=.*|$1=$2|" "$SERVERA_DIR/.env"; grep -q "^$1=" "$SERVERA_DIR/.env" || echo "$1=$2" >> "$SERVERA_DIR/.env"; }
log "Starting Servera"
[ -n "$JOIN_URL" ] || set_image SERVERA_SERVER_IMAGE "$NEW_SERVER"
set_image SERVERA_AGENT_IMAGE "$NEW_AGENT"
docker compose --project-directory "$SERVERA_DIR" -f "$SERVERA_DIR/compose.yaml" --env-file "$SERVERA_DIR/.env" up -d --remove-orphans >/dev/null
if [ -n "$JOIN_URL" ]; then
  for _ in $(seq 1 60); do
    grep -q '"connected to control plane"' <<<"$(docker logs servera-agent 2>&1)" && break
    sleep 2
  done
  grep -q '"connected to control plane"' <<<"$(docker logs servera-agent 2>&1)" ||
    die "the agent could not connect to $JOIN_URL; see: docker logs servera-agent"
  printf '\n  This server joined %s as a node. It appears under Nodes in the dashboard.\n\n' "$JOIN_URL"
  exit 0
fi
for _ in $(seq 1 90); do
  curl -fsS http://127.0.0.1:8080/healthz >/dev/null 2>&1 && break
  sleep 2
done
curl -fsS http://127.0.0.1:8080/healthz >/dev/null || die "the control plane did not become healthy; see: docker logs servera-server"
if [ "$TUNNEL" -eq 1 ]; then
  log "Waiting for the Cloudflare Tunnel to carry https://$PANEL_DOMAIN"
  # Resolved through Cloudflare's DNS over HTTPS: the first try runs before the record exists, and
  # the machine's resolver would keep that "no such name" for the zone's negative TTL.
  panel_up() { curl -fsS --max-time 5 --doh-url https://cloudflare-dns.com/dns-query -o /dev/null "https://$PANEL_DOMAIN/healthz" 2>/dev/null; }
  for _ in $(seq 1 60); do
    panel_up && break
    sleep 3
  done
  panel_up ||
    warn "https://$PANEL_DOMAIN does not answer through Cloudflare yet; see: docker logs servera-server | grep -i tunnel"
fi

# The owner account needs the setup token: from .env, or generated by the server (older .env).
# Plain HTTP when the edge serves no TLS itself (--tls none, a .localhost domain); a tunnel
# installation is HTTPS at Cloudflare.
PANEL_URL="https://$PANEL_DOMAIN"
if [ "$TUNNEL" -eq 0 ] && { [ "${TLS_MODE:-${SERVERA_TLS_MODE:-acme}}" = none ] || [[ $PANEL_DOMAIN == *.localhost ]]; }; then
  PANEL_URL="http://$PANEL_DOMAIN"
fi
SETUP_STEP="1. Open $PANEL_URL and sign in."
SETUP_STATE=$(curl -fsS http://127.0.0.1:8080/api/v1/setup 2>/dev/null || true)
if [[ $SETUP_STATE == *'"needsSetup":true'* ]]; then
  SETUP_TOKEN=$(sed -n 's/^SERVERA_SETUP_TOKEN=//p' "$SERVERA_DIR/.env")
  [ -n "$SETUP_TOKEN" ] || SETUP_TOKEN=$(docker exec servera-server cat /var/lib/servera-server/setup-token 2>/dev/null || true)
  SETUP_STEP="1. Create the owner account: $PANEL_URL/setup#token=$SETUP_TOKEN
     (setup token: $SETUP_TOKEN; only someone with this token can create it)"
fi

cat <<EOF

  Servera $VERSION is running.

  $SETUP_STEP
  2. Settings → Backups: configure off-site storage and save the recovery key somewhere safe.
  3. Back up $SERVERA_DIR/.env (it contains SERVERA_SECRET_KEY) outside this server.

  Logs:     docker compose -f $SERVERA_DIR/compose.yaml logs -f
  Upgrade:  run this installer again

EOF
