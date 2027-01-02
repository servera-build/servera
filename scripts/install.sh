#!/usr/bin/env bash
# Servera installer for a single Ubuntu server (24.04 LTS or 26.04 LTS).
#
#   curl -fsSL <url>/install.sh | sudo bash -s -- \
#     --panel-domain servera.example.com --apps-domain apps.example.com
#
# What it does (idempotent: running it again upgrades in place and keeps your data):
#   1. checks the OS, architecture, memory, disk and that ports 80, 443 and 8080 are free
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
#   --join-code CODE      join an installation that has no public address, on a computer or behind a
#                         tunnel (ADR 0115): it connects to this server. The dashboard gives the code
#   --witness             with --join: a server that only votes on automatic takeover (ADR 0033)
#                         and takes no work; 1 GB of RAM and 10 GB of disk are enough
#   --no-public-address   with --join: a machine behind a router (at home, an office, a VM on a
#                         laptop) that nothing on the internet reaches (ADR 0085). It opens no
#                         ports, runs only what is moved to it, and reaches the other servers
#                         through their public addresses
#   --free-name           no domain of your own: a free name under servera.run, pointing at this
#                         server, for the dashboard and its apps (ADR 0094). Move to your own
#                         domain in Settings → Domains whenever you like
#   --private             with a free name, nothing published yet: the name leads nowhere, no
#                         certificate is asked for, and the dashboard and apps open on this machine
#                         only (ADR 0099). How the Mac app installs Servera
#   --node-name NAME      this server's name in Servera (default: its hostname)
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
#   --cgroup-parent SLICE Docker's containers go in this systemd slice, such as servera.slice. The
#                         slice and its limits are yours to make; a daemon.json that is there
#                         already is not changed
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
CGROUP_PARENT=""
FIREWALL=1
SSH_KEYS_ONLY=1
ASSUME_YES=0
JOIN_URL=""
JOIN_CODE=""
WITNESS=0
NO_PUBLIC=0
TUNNEL=0
DEEP_CERTS=0
FREE_NAME=0
PRIVATE=0
NODE_NAME=""
NAMES_URL=${SERVERA_NAMES_URL:-https://names.servera.build}
NODE_TOKEN=""
VERSION_TAG=latest
REGISTRY=ghcr.io/servera-build/servera
REGISTRY_USER=""
REGISTRY_TOKEN=""
BUILD=0
IMAGES_FILE=""
TLS_MODE=""

# ---- the screen ---------------------------------------------------------------------------
# In a terminal the installer draws the dashboard's mark and its steps, one line each, with how
# long each took; what the commands print goes to $LOG, and its last lines come up when a step
# fails (ADR 0093). Piped, or with NO_COLOR, it prints the plain "==>" lines it always did.

# >>> mark (generated by brand/source/terminal-mark.py; do not edit)
MARK_COLS=24 MARK_ROWS=11
MARK_CH=(⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⢄ ⢡ ⣴ ⢷ ⣶ ⢷ ⣶ ⢥ ⡄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⢤ ⢿ ⣿ ⢿ ⣿ ⠿ ⠟ ⠉ ⢅ ⢡ ⣤ ⢵ ⣶ ⠅ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⢱ ⣿ ⢿ ⣿ ⢿ ⡟ ⠁ ⢤ ⢿ ⣿ ⢿ ⣿ ⢿ ⣿ ⢿ ⣆ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⢴ ⢿ ⣿ ⢿ ⣿ ⢿ ⡇ ⠁ ⠜ ⢿ ⣿ ⢿ ⣿ ⢿ ⣿ ⢿ ⣿ ⠅ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⢼ ⢿ ⣿ ⢿ ⣿ ⢿ ⣿ ⢅ ⠄ ⠁ ⠝ ⢿ ⣿ ⢿ ⣿ ⢿ ⣿ ⠇ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠜ ⢿ ⣿ ⢿ ⣿ ⢿ ⣿ ⢿ ⣧ ⠁ ⠄ ⠁ ⣿ ⢿ ⣿ ⢿ ⣿ ⠃ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠹ ⣿ ⢿ ⠿ ⠿ ⠟ ⠛ ⠅ ⠁ ⠄ ⠁ ⣿ ⢿ ⣿ ⢿ ⠏ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⢄ ⢿ ⣿ ⢿ ⠟ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠡ ⠴ ⠿ ⠿ ⠛ ⠏ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄ ⠁ ⠄)
MARK_KIND=111111111111111111111111111111112222222211111111111112222222222222111111111122222212222222221111111222222212222222221111111222222221122222222111111222222222111222222111111122222221111222221111111111111111112222211111111111111112222221111111111111111111111111111111
MARK_ALONG=000011122223334444555666000111222233344445556666001112222333444455566667011112223334444555666677111122233344445556666777111222333344455566667778112223333444555666677788122233334445555666777888222333344455556667778888223333444555566677778889233334445555666777788899
# <<< mark

UI=0
if [ -t 1 ] && [ -z "${NO_COLOR:-}" ] && [ "${TERM:-dumb}" != dumb ]; then UI=1; fi
LOG=/var/log/servera-install.log
STEP_NOW="" STEP_DONE="" STEP_DETAIL="" STEP_T0=0 SPIN_PID="" T_START=$SECONDS QUIET=0
SPIN=(⣾ ⣽ ⣻ ⢿ ⡿ ⣟ ⣯ ⣷)

# took prints a duration the way the CLI does: 0.4s, 12s, 2m 05s.
took() {
  local ms=$1
  [ "$ms" -ge 0 ] || ms=0 # a clock set back while it ran (a VM catching up)
  if [ "$ms" -lt 10000 ]; then printf '%d.%ds' $((ms / 1000)) $((ms % 1000 / 100))
  elif [ "$ms" -lt 60000 ]; then printf '%ds' $((ms / 1000))
  else printf '%dm %02ds' $((ms / 60000)) $((ms % 60000 / 1000)); fi
}
now_ms() { local t; t=$(date +%s%3N); printf '%s' "$t"; }

# mark_frame prints the mark's rows, each followed by the matching line of $@; the band of light
# stands at $MARK_BAND (0..9, or -9 for none).
mark_frame() {
  local r c i k a line
  for ((r = 0; r < MARK_ROWS; r++)); do
    line="  "
    for ((c = 0; c < MARK_COLS; c++)); do
      i=$((r * MARK_COLS + c)); k=${MARK_KIND:i:1}; a=${MARK_ALONG:i:1}
      case $k in
        0) line+=" " ;;
        1) line+=$'\033[2m'"${MARK_CH[i]}"$'\033[0m' ;;
        *) if [ $((a - MARK_BAND)) -ge -1 ] && [ $((a - MARK_BAND)) -le 0 ]; then
             line+=$'\033[1m'"${MARK_CH[i]}"$'\033[0m'
           else
             line+="${MARK_CH[i]}"
           fi ;;
      esac
    done
    printf '%s    %s\033[K\n' "$line" "${HEAD_LINES[r]:-}"
  done
}

# header draws the mark beside what is about to happen, and lets a band of light cross it once.
header() {
  HEAD_LINES=("$@")
  local below=() cols
  cols=$(tput cols 2>/dev/null || echo 80)
  # Beside the mark it needs about 100 columns; a narrower terminal gets the lines under it, so
  # no line wraps and the band redraws in place.
  if [ "$cols" -lt 100 ]; then below=("$@"); HEAD_LINES=(); fi
  MARK_BAND=-9
  printf '\n'
  mark_frame
  local b
  printf '\033[?25l'
  for b in -1 0 1 2 3 4 5 6 7 8 9 10 11; do
    sleep 0.05
    printf '\033[%dA' "$MARK_ROWS"
    MARK_BAND=$b mark_frame
  done
  printf '\033[?25h\n'
  local l
  for l in "${below[@]}"; do [ -z "$l" ] || printf '  %s\n' "$l"; done
  [ "${#below[@]}" -eq 0 ] || printf '\n'
}

spin_stop() {
  [ -n "$SPIN_PID" ] || return 0
  kill "$SPIN_PID" 2>/dev/null; wait "$SPIN_PID" 2>/dev/null || true
  SPIN_PID=""
}

# step ends the step before (✓ and how long) and starts NOW, which reads DONE once it is done.
step() {
  if [ "$UI" -eq 0 ]; then printf '\033[1;36m==>\033[0m %s\n' "$1"; return; fi
  step_end
  if [ "$QUIET" -eq 0 ]; then
    # From the first step on, what commands print goes to the log, the screen keeps the steps.
    exec 3>&1 4>&2
    : >>"$LOG" && chmod 600 "$LOG"
    exec >>"$LOG" 2>&1
    printf '\n==== %s, Servera installer\n' "$(date -u +%FT%TZ)"
    QUIET=1
  fi
  STEP_NOW=$1 STEP_DONE=${2:-$1} STEP_DETAIL="" STEP_T0=$(now_ms)
  printf '\n==> %s\n' "$1"
  ( i=0; trap 'exit 0' TERM
    while :; do
      printf '\r  \033[33m%s\033[0m \033[1m%s\033[0m\033[K' "${SPIN[i % 8]}" "$STEP_NOW" >&3
      i=$((i + 1)); sleep 0.1
    done ) &
  SPIN_PID=$!
  printf '\033[?25l' >&3
}

step_end() {
  [ -n "$STEP_NOW" ] || return 0
  spin_stop
  local d=$(( $(now_ms) - STEP_T0 )) detail=""
  [ -z "$STEP_DETAIL" ] || detail="  \033[2m$STEP_DETAIL\033[0m"
  printf "\r  \033[32m✓\033[0m %s$detail  \033[2m%s\033[0m\033[K\n" "$STEP_DONE" "$(took "$d")" >&3
  STEP_NOW=""
}

# log says what a step is doing now; in a terminal it becomes the step's detail.
log() {
  if [ "$UI" -eq 0 ] || [ -z "$STEP_NOW" ]; then printf '\033[1;36m==>\033[0m %s\n' "$*"; return; fi
  STEP_DETAIL=$*
  printf '%s\n' "$*"
}

# finish ends the last step and prints the closing lines (on the terminal, not the log).
finish() {
  step_end
  local total=$(( SECONDS - T_START ))
  printf '\n  \033[32m✓\033[0m \033[1m%s\033[0m  \033[2m%s\033[0m\n' "$1" "$(took $((total * 1000)))" >&3
  shift
  local l
  for l in "$@"; do printf '%b\n' "$l" >&3; done
  printf '\n' >&3
}

# detail says more about the current step, on its line once it is done; nothing in plain output.
detail() { [ "$UI" -eq 0 ] || STEP_DETAIL=$*; }

warn() {
  if [ "$QUIET" -eq 1 ]; then
    printf 'warning: %s\n' "$*"
    printf '\r\033[K  \033[33m!\033[0m %s\n' "$*" >&4
  elif [ "$UI" -eq 1 ]; then
    printf '  \033[33m!\033[0m %s\n' "$*" >&2
  else
    printf '\033[1;33mwarning:\033[0m %s\n' "$*" >&2
  fi
}

# fail shows the step that failed, why, and the end of the log.
fail() {
  spin_stop
  if [ "$QUIET" -eq 1 ]; then
    printf '\r\033[K  \033[31m✕\033[0m \033[1m%s\033[0m\n' "${STEP_NOW:-Servera}" >&4
    [ -z "$1" ] || printf '    %s\n' "$1" >&4
    printf '\n' >&4
    tail -n 12 "$LOG" | sed 's/^/    \x1b[2m/; s/$/\x1b[0m/' >&4
    printf '\n  \033[2m›\033[0m The whole log: %s\n\n\033[?25h' "$LOG" >&4
    STEP_NOW=""
  elif [ -n "$1" ]; then
    printf '\033[1;31merror:\033[0m %s\n' "$1" >&2
  fi
}
die() { [ "$QUIET" -eq 0 ] || printf 'error: %s\n' "$*"; fail "$*"; exit 1; }
# A command that fails under `set -e` ends the script without die: say which step it was.
on_exit() {
  local rc=$?
  if [ "$rc" -ne 0 ] && [ -n "$STEP_NOW" ]; then fail "it stopped with exit code $rc"; fi
  spin_stop
  if [ "$UI" -eq 1 ] && [ "$QUIET" -eq 1 ]; then printf '\033[?25h' >&3; elif [ "$UI" -eq 1 ]; then printf '\033[?25h'; fi
}
trap on_exit EXIT
trap 'spin_stop; [ "$UI" -eq 0 ] || printf "\n\033[?25h"; exit 130' INT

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
    --cgroup-parent) CGROUP_PARENT=$2; shift 2 ;;
    --no-firewall)  FIREWALL=0; shift ;;
    --keep-ssh-passwords) SSH_KEYS_ONLY=0; shift ;;
    --join)         JOIN_URL=${2%/}; shift 2 ;;
    --node-token)   NODE_TOKEN=$2; shift 2 ;;
    --join-code)    JOIN_CODE=$2; shift 2 ;;
    --witness)      WITNESS=1; shift ;;
    --no-public-address) NO_PUBLIC=1; shift ;;
    --tunnel)       TUNNEL=1; shift ;;
    --free-name)    FREE_NAME=1; shift ;;
    --private)      PRIVATE=1; shift ;;
    --node-name)    NODE_NAME=$2; shift 2 ;;
    --deep-certificates) DEEP_CERTS=1; shift ;;
    --yes|-y)       ASSUME_YES=1; shift ;;
    -h|--help)      sed -n '2,69p' "$0"; exit 0 ;;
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
  # An installation that stopped halfway goes on with the name it already has.
  [ -z "${SERVERA_FREE_NAME:-}" ] || [ -n "$JOIN_URL" ] || FREE_NAME=0
  # It stays private to the installer: publishing is the dashboard's to do.
  [ "$PRIVATE" -eq 0 ] || [ "${SERVERA_DOOR:-}" = none ] || die "this server already runs a Servera installation that is not private"
  [ "${SERVERA_DOOR:-}" != none ] || PRIVATE=1
else
  UPGRADE=0
fi

JOIN_NAME=$JOIN_URL
[ -z "$JOIN_CODE" ] || JOIN_NAME="your Servera"
ask() { # var prompt
  local v
  if [ -z "${!1}" ]; then
    local flag=${1,,}
    [ -t 0 ] || die "--${flag//_/-} is required when not running interactively"
    read -r -p "$2: " v
    printf -v "$1" '%s' "$v"
  fi
}
if [ -n "$JOIN_CODE" ]; then
  # The home cannot be dialled: it dials this server. The code has this server's mesh key and place,
  # and the home's; the agent sets the mesh up from them before it looks for the control plane.
  [ -z "$JOIN_URL" ] || die "--join-code takes the place of --join"
  padded=$(tr -d ' \n' <<<"$JOIN_CODE" | tr '_-' '/+')
  while [ $((${#padded} % 4)) -ne 0 ]; do padded="$padded="; done
  read -r JOIN_V MESH_KEY MESH_INDEX MESH_OWN HOME_INDEX HOME_KEY HOME_ENDPOINT NODE_TOKEN rest \
    <<<"$(base64 -d <<<"$padded" 2>/dev/null | tr -d '\0')" || true
  [[ $JOIN_V = 1 || ! $JOIN_V =~ ^[0-9]+$ ]] || die "this join code is of a newer Servera: use the command as the dashboard shows it"
  [[ $JOIN_V = 1 && $MESH_KEY =~ ^[A-Za-z0-9+/]{43}=$ && $HOME_KEY =~ ^[A-Za-z0-9+/]{43}=$ && $MESH_INDEX =~ ^[0-9]{1,3}$ && $HOME_INDEX =~ ^[0-9]{1,3}$ &&
    $NODE_TOKEN =~ ^srvnode_[A-Za-z0-9_-]+$ && $MESH_OWN =~ ^(-|[0-9.]+:[0-9]+)$ && $HOME_ENDPOINT =~ ^(-|[][0-9A-Za-z.:-]+:[0-9]+)$ && -z $rest ]] ||
    die "the join code is not complete: copy the whole command from the dashboard"
  JOIN_URL="http://10.127.0.$HOME_INDEX:51880"
  [ "$MESH_OWN" != - ] || NO_PUBLIC=1
fi
[ -z "$NODE_NAME" ] || [[ $NODE_NAME =~ ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ ]] || die "--node-name takes small letters, digits and hyphens"
[ -z "$NODE_NAME" ] || [ -z "$JOIN_URL" ] || die "--node-name names a first server; one that joins was named in the dashboard"
# It goes into daemon.json as it is. systemd reads a hyphen as "a slice in a slice", so there is none at
# either end and no two in a row: with such a name Docker starts no container.
[ -z "$CGROUP_PARENT" ] || [[ $CGROUP_PARENT =~ ^[A-Za-z0-9_.]+(-[A-Za-z0-9_.]+)*\.slice$ ]] ||
  die "--cgroup-parent takes the name of a systemd slice, such as servera.slice: letters, digits, '-', '_' and '.', with .slice at the end"
if [ "$PRIVATE" -eq 1 ]; then
  [ -z "$JOIN_URL" ] || die "--private installs a first server; a server joins with --join"
  [ "$TUNNEL" -eq 0 ] || die "--private publishes nothing: it does not go with --tunnel"
  [ "$UPGRADE" -eq 1 ] || FREE_NAME=1
fi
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
  # No domain of one's own: a free name under servera.run (ADR 0094), offered when asked.
  if [ "$FREE_NAME" -eq 0 ] && [ "$UPGRADE" -eq 0 ] && [ "$TUNNEL" -eq 0 ] && [ -z "$PANEL_DOMAIN$APPS_DOMAIN" ] && [ -t 0 ]; then
    read -r -p "Dashboard hostname (e.g. servera.example.com), or Enter for a free name under servera.run: " PANEL_DOMAIN
    [ -n "$PANEL_DOMAIN" ] || FREE_NAME=1
  fi
  if [ "$FREE_NAME" -eq 1 ]; then
    [ "$UPGRADE" -eq 0 ] || die "this installation has its domains: change them in Settings → Domains"
    [ "$TUNNEL" -eq 0 ] || die "a free name points at this server's address: it does not go with --tunnel"
    [ -z "$PANEL_DOMAIN$APPS_DOMAIN" ] || die "--free-name is instead of --panel-domain and --apps-domain"
    [ "${TLS_MODE:-${SERVERA_TLS_MODE:-acme}}" = acme ] || die "a free name gets its certificate from Let's Encrypt: leave out --tls"
  else
    ask PANEL_DOMAIN "Dashboard hostname (e.g. servera.example.com)"
    ask APPS_DOMAIN "Base domain for apps (e.g. apps.example.com, needs wildcard DNS)"
  fi
  case ${TLS_MODE:-${SERVERA_TLS_MODE:-acme}} in
    acme|internal|none) ;;
    *) die "--tls must be acme, internal or none" ;;
  esac
  # Optional: Let's Encrypt no longer sends expiry warnings, and certificates renew on their own.
  if [ "${TLS_MODE:-${SERVERA_TLS_MODE:-acme}}" = acme ] && [ -z "$EMAIL" ] && [ -t 0 ]; then
    read -r -p "Email for Let's Encrypt (optional, Enter to skip): " EMAIL
  fi
  [ "$FREE_NAME" -eq 1 ] || for d in "$PANEL_DOMAIN" "$APPS_DOMAIN"; do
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

# The control plane is published at 127.0.0.1:8080 of a first server, however that is reached: also
# with --private and --tunnel. A server that joins has no control plane.
# One whose control plane never started has an .env already, and the port is still not its own.
if [ -z "$JOIN_URL" ] && { [ "$UPGRADE" -eq 0 ] ||
  [[ $(docker inspect -f '{{.State.StartedAt}}' servera-server 2>/dev/null || true) = 0001-* ]]; }; then
  # Only a listener that takes 127.0.0.1 too is in the way: not one on another address of this server.
  # ss names the interface a listener is bound to after a %, an IPv4 address on an IPv6 socket (as Java
  # listens) as [::ffff:127.0.0.1], and one for all addresses of both kinds as *; [::] takes IPv6 only.
  taken=$(ss -ltnpH "sport = :8080" | awk '{
    addr = $4; sub(/:8080$/, "", addr); sub(/%.*$/, "", addr)
    if (addr == "127.0.0.1" || addr == "0.0.0.0" || addr == "*" || addr == "[::ffff:127.0.0.1]") print
  }')
  if [ -n "$taken" ]; then
    holder=$(sed -nE 's/.*users:\(\("([^"]+)",pid=([0-9]+).*/\1 (process \2)/p' <<<"$taken")
    holder=${holder%%$'\n'*} hint=""
    # The distributions of WSL2 share one network, and ss sees the processes of its own only.
    if [ -z "$holder" ] && [[ $(uname -r) == *[Mm]icrosoft* ]]; then
      hint=". In WSL2 that can be a container of Docker Desktop or a program in another distribution, as they share their ports with this one"
    fi
    die "port 8080 is already in use${holder:+ by $holder}; Servera needs it on this machine for itself (127.0.0.1:8080, not from the internet). Stop what uses it or give that another port, then run the installer again$hint"
  fi
fi

PUBLIC_IP=$(curl -fsS4 --max-time 5 https://api.ipify.org 2>/dev/null || true)
if [ -n "$JOIN_CODE" ] && [ "$NO_PUBLIC" -eq 0 ]; then
  # The address the home dials is the one it was given, whatever this server looks like from outside.
  given=${MESH_OWN%:*}
  if [ "$given" != "$PUBLIC_IP" ] && ! grep -qF " $given/" <<<"$(ip -4 -o addr show 2>/dev/null)"; then
    warn "Servera was told that this server is at $given, but it looks like ${PUBLIC_IP:-another address}. If it does not connect, add the server again with the right address"
  fi
  PUBLIC_IP=$given
  if ! ip link show servera0 >/dev/null 2>&1 && [ -n "$(ss -lunH "sport = :51820")" ]; then
    die "UDP port 51820 is already in use on this server (another WireGuard?); Servera needs it to connect"
  fi
fi
check_dns() {
  local host=$1 resolved
  resolved=$(getent ahostsv4 "$host" | awk '{print $1; exit}' || true)
  if [ -z "$resolved" ]; then
    warn "$host does not resolve yet; certificates are issued once DNS points to ${PUBLIC_IP:-this server}"
  elif [ -n "$PUBLIC_IP" ] && [ "$resolved" != "$PUBLIC_IP" ]; then
    warn "$host resolves to $resolved, but this server's public IP is $PUBLIC_IP"
  fi
}
if [ "$NO_PUBLIC" -eq 0 ] && [ "$TUNNEL" -eq 0 ] && [ "$PRIVATE" -eq 0 ]; then
  [ -n "$PUBLIC_IP" ] || die "could not determine this server's public IPv4 address (needed for the node mesh)"
  # Not proof (a cloud server's public address is often not on its interface either), but the
  # usual sign of a machine behind a router, which the other servers cannot reach.
  if [ -n "$JOIN_URL" ] && ! grep -qF " $PUBLIC_IP/" <<<"$(ip -4 -o addr show 2>/dev/null)"; then
    warn "$PUBLIC_IP is not on any of this machine's interfaces. If it is behind a router (at home, in an office) and UDP 51820 is not forwarded to it, run the installer again with --no-public-address"
  fi
  # A free name points at that address: behind a router, visitors reach the router (ADR 0094).
  if [ "$FREE_NAME" -eq 1 ] && ! grep -qF " $PUBLIC_IP/" <<<"$(ip -4 -o addr show 2>/dev/null)"; then
    warn "$PUBLIC_IP is not on any of this machine's interfaces. If it is behind a router (at home, in an office), the free name opens from outside only once the router forwards TCP 80 and 443 to it"
  fi
fi
if [ -z "$JOIN_URL" ] && [ "$TUNNEL" -eq 0 ] && [ "$FREE_NAME" -eq 0 ] && [ "$PRIVATE" -eq 0 ]; then
  check_dns "$PANEL_DOMAIN"
  check_dns "servera-dns-check.$APPS_DOMAIN"
fi

if [ "$UI" -eq 1 ]; then
  B=$'\033[1m' D=$'\033[2m' R=$'\033[0m'
  images=$( [ "$BUILD" -eq 1 ] && echo "built from $REPO @ $REF" || { [ "$VERSION_TAG" = latest ] && echo "the latest release" || echo "$VERSION_TAG"; } )
  if [ -n "$JOIN_URL" ]; then
    header "${B}Servera${R}" "${D}$images${R}" "" \
      "Joining ${B}$JOIN_NAME${R}" "${D}this server ${R} $(hostname -s), ${PRETTY_NAME:-Ubuntu}, $ARCH" \
      "${D}reached at  ${R} $( [ "$NO_PUBLIC" -eq 1 ] && echo "nowhere: it connects out to the other servers" || echo "$PUBLIC_IP:51820 (UDP)" )" \
      "${D}runs        ${R} $( [ "$WITNESS" -eq 1 ] && echo "votes on automatic takeover only" || { [ "$NO_PUBLIC" -eq 1 ] && echo "only what is moved to it" || echo "services, as placement decides"; } )"
  else
    scheme=$( { [ "${TLS_MODE:-${SERVERA_TLS_MODE:-acme}}" = none ] && [ "$TUNNEL" -eq 0 ]; } && echo http || echo https )
    shown_panel=$PANEL_DOMAIN shown_apps=$APPS_DOMAIN
    [ "$FREE_NAME" -eq 0 ] || shown_panel="<free name>.servera.run" shown_apps="<free name>.servera.run"
    how=""
    if [ "$PRIVATE" -eq 1 ]; then how="${D}opens     ${R} on this machine only, until it is published"
    elif [ "$TUNNEL" -eq 1 ]; then how="${D}reached via${R} a Cloudflare Tunnel"
    elif [ -n "$EMAIL" ]; then how="${D}email     ${R} $EMAIL"; fi
    header "${B}Servera${R}" "${D}$images${R}" "" \
      "$( [ "$UPGRADE" -eq 1 ] && echo Upgrading || echo Installing ) on ${B}$(hostname -s)${R}  ${D}${PRETTY_NAME:-Ubuntu}, $ARCH, $((MEM_MB / 1024 + (MEM_MB % 1024 > 512))) GB${R}" \
      "${D}dashboard ${R} $scheme://$shown_panel$( [ "$FREE_NAME" -eq 1 ] && printf '  %s' "${D}(given when you continue)${R}" )" \
      "${D}apps      ${R} https://<service>-<project>.$shown_apps" \
      "$how" \
      "${D}data      ${R} $SERVERA_DIR, $DATA_DIR"
  fi
else
if [ -n "$JOIN_URL" ]; then
  cat <<EOF

  Servera node: joining $JOIN_NAME
    mesh endpoint $( [ "$NO_PUBLIC" -eq 1 ] && echo "none: no public address, it connects out to the other servers" || echo "$PUBLIC_IP:51820 (UDP, must be reachable from the other nodes)" )
    images        $( [ "$BUILD" -eq 1 ] && echo "built from $REPO @ $REF" || echo "$REGISTRY-*:$VERSION_TAG" )

EOF
else
  cat <<EOF

  Servera $( [ "$UPGRADE" -eq 1 ] && echo upgrade || echo installation )
    dashboard     $( { [ "${TLS_MODE:-${SERVERA_TLS_MODE:-acme}}" = none ] && [ "$TUNNEL" -eq 0 ]; } && echo http || echo https )://${PANEL_DOMAIN:-<free name>.servera.run}
    app domains   https://<service>-<project>.${APPS_DOMAIN:-<free name>.servera.run}$( [ "$TUNNEL" -eq 1 ] && printf '\n    reached via   a Cloudflare Tunnel (no public address; HTTP only, under Cloudflare'"'"'s terms)' )$( [ "$PRIVATE" -eq 1 ] && printf '\n    opens         on this machine only, until it is published' )
    ACME email    $EMAIL
    images        $( [ "$BUILD" -eq 1 ] && echo "built from $REPO @ $REF" || echo "$REGISTRY-*:$VERSION_TAG" )
    directory     $SERVERA_DIR (config), $DATA_DIR (backups, builds)

EOF
fi
fi
if [ "$ASSUME_YES" -eq 0 ] && [ -t 0 ]; then
  read -r -p "$( [ "$UI" -eq 1 ] && printf '  ' )Continue? [y/N] " a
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
        # In a terminal the spinner keeps turning; the step's own detail stays.
        [ "$i" -eq 1 ] && [ "$UI" -eq 0 ] && log "Waiting for another package manager (unattended upgrades) to finish"
        sleep 10 ;;
      # An earlier run was cut off in the middle of a package: finish that one first.
      *"dpkg was interrupted"*)
        dpkg --configure -a --force-confold </dev/null >/dev/null 2>&1 || sleep 10 ;;
      *) printf '%s\n' "$out" >&2; return "$rc" ;;
    esac
  done
  printf '%s\n' "$out" >&2
  return "$rc"
}

# ---- 2. Docker ---------------------------------------------------------------------------

# Asked for what is used below: a run that was cut off may have left the client without the rest.
if ! docker compose version >/dev/null 2>&1 || ! systemctl cat docker.service >/dev/null 2>&1; then
  step "Installing Docker" "Installed Docker"
  detail "Docker Engine from Docker's apt repository"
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

step "Configuring Docker" "Configured Docker"
mkdir -p /etc/docker
DAEMON_JSON=/etc/docker/daemon.json
WANT_DAEMON='{
  "live-restore": true,
  "log-driver": "json-file",
  "log-opts": { "max-size": "20m", "max-file": "5" },
  "default-address-pools": [ { "base": "10.200.0.0/16", "size": 24 } ]
}'
[ -z "$CGROUP_PARENT" ] || WANT_DAEMON="{
  \"cgroup-parent\": \"$CGROUP_PARENT\",${WANT_DAEMON#\{}"
if [ ! -f "$DAEMON_JSON" ]; then
  echo "$WANT_DAEMON" > "$DAEMON_JSON"
  systemctl restart docker
elif ! grep -q '"live-restore": true' "$DAEMON_JSON"; then
  warn "$DAEMON_JSON exists and was not changed; recommended settings:"
  echo "$WANT_DAEMON" >&2
fi
if [ -n "$CGROUP_PARENT" ] && ! grep -qF "\"cgroup-parent\":\"$CGROUP_PARENT\"" <<<"$(tr -d '[:space:]' <"$DAEMON_JSON")"; then
  warn "$DAEMON_JSON exists and was not changed; for Docker's containers to go in $CGROUP_PARENT it needs \"cgroup-parent\": \"$CGROUP_PARENT\""
fi
systemctl enable --now docker >/dev/null 2>&1

# ---- 3. host hardening -------------------------------------------------------------------

step "Turning on security updates" "Turned on security updates"
apt_get install -y -qq unattended-upgrades >/dev/null
echo 'APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";' > /etc/apt/apt.conf.d/20auto-upgrades

# Disk health: the agent reads RAID state itself (/proc/mdstat) but must not touch the disks, so
# a host timer writes SMART results for it every hour (alerts: node.raid_degraded,
# node.disk_failing). On a VM without SMART the folder stays empty and nothing is reported.
step "Setting up disk health checks" "Set up disk health checks"
detail "SMART and RAID, every hour"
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
    step "Allowing SSH keys only" "SSH takes keys only"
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

if [ "$FIREWALL" -eq 1 ] && { [ "$NO_PUBLIC" -eq 1 ] || [ "$TUNNEL" -eq 1 ] || [ "$PRIVATE" -eq 1 ]; }; then
  # Nothing reaches it from outside: SSH stays open for its owner, the mesh is outgoing.
  step "Setting up the firewall" "Set up the firewall"
  detail "SSH"
  apt_get install -y -qq ufw >/dev/null
  SSH_PORT=$(ss -ltnpH 2>/dev/null | awk '/sshd/ {split($4,a,":"); print a[length(a)]; exit}')
  ufw allow "${SSH_PORT:-22}/tcp" >/dev/null
  ufw --force enable >/dev/null
elif [ "$FIREWALL" -eq 1 ]; then
  step "Setting up the firewall" "Set up the firewall"
  detail "SSH, HTTP, HTTPS"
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

install -d -m 0750 "$SERVERA_DIR"
# A free name (ADR 0094): claimed now that the person said yes. The names service points it at the
# address this request comes from, IPv4 where the server has it, or holds it without an address for
# a private installation. The answer is kept until .env has it: the key is given once, and a run
# that stops in between goes on with the same name.
CLAIM_FILE="$SERVERA_DIR/.free-name"
if [ "$FREE_NAME" -eq 1 ]; then
  CLAIM_PATH=/v1/claim
  [ "$PRIVATE" -eq 0 ] || CLAIM_PATH=/v1/hold
  field() { grep -o "\"$1\":\"[^\"]*\"" "$2" | head -1 | cut -d'"' -f4 || true; }
  step "Claiming a free name" "Claimed a free name"
  if [ ! -s "$CLAIM_FILE$CLAIM_PATH" ]; then
    install -d -m 0700 "$(dirname "$CLAIM_FILE$CLAIM_PATH")"
    answer="$CLAIM_FILE$CLAIM_PATH.new"
    (umask 077 && : > "$answer")
    claim() { curl "$@" -sS --max-time 30 -X POST -o "$answer" -w '%{http_code}' "$NAMES_URL$CLAIM_PATH" 2>/dev/null; }
    code=$(claim -4 || true)
    [ "$code" = 201 ] || code=$(claim -6 || true)
    if [ "$code" != 201 ]; then
      reason=$(field error "$answer")
      rm -rf "$CLAIM_FILE"
      die "could not get a free name from $NAMES_URL${reason:+: $reason}${code:+ (HTTP $code)}"
    fi
    mv "$answer" "$CLAIM_FILE$CLAIM_PATH"
  fi
  FREE_FQDN=$(field fqdn "$CLAIM_FILE$CLAIM_PATH") FREE_KEY=$(field key "$CLAIM_FILE$CLAIM_PATH")
  [[ $FREE_FQDN =~ ^[a-z0-9]+\.[a-z0-9.-]+$ ]] && [ -n "$FREE_KEY" ] || { rm -rf "$CLAIM_FILE"; die "the names service gave an answer this installer does not understand"; }
  PANEL_DOMAIN=$FREE_FQDN APPS_DOMAIN=$FREE_FQDN
  detail "$FREE_FQDN"
fi

step "Preparing $SERVERA_DIR" "Prepared $SERVERA_DIR"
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
  if [ -n "$JOIN_CODE" ]; then
    # The agent's own files: its key, and the mesh as it was "last" (internal/agent/home.go).
    install -d -m 0700 "$DATA_DIR/mesh"
    printf '%s' "$MESH_KEY" > "$DATA_DIR/mesh/private.key"
    port=51820 endpoint=""
    [ "$NO_PUBLIC" -eq 0 ] || port=0
    [ "$HOME_ENDPOINT" = - ] || endpoint=$HOME_ENDPOINT
    cat > "$DATA_DIR/mesh/last.json" <<EOF
{"mesh":{"index":$MESH_INDEX,"address":"10.127.0.$MESH_INDEX/16","listenPort":$port,"peers":[{"index":$HOME_INDEX,"publicKey":"$HOME_KEY","endpoint":"$endpoint","allowedIps":["10.127.0.$HOME_INDEX/32","10.$((128 + HOME_INDEX)).0.0/16"]}],"envRules":[],"publicTargets":[]}}
EOF
  fi
  # A server that belonged to another installation knows a home of that one, not of this.
  [ ! -f "$DATA_DIR/home-term.json" ] || echo '{"term":0}' > "$DATA_DIR/home-term.json"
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
    echo "SERVERA_NODE_NAME=${NODE_NAME:-$(hostname -s)}"
    echo "SERVERA_PANEL_DOMAIN=$PANEL_DOMAIN"
    echo "SERVERA_BASE_DOMAIN=$APPS_DOMAIN"
    echo "SERVERA_ACME_EMAIL=$EMAIL"
    echo "SERVERA_TLS_MODE=${TLS_MODE:-acme}"
    if [ "$FREE_NAME" -eq 1 ]; then
      # The free name and its key (ADR 0094): the control plane renews it, and the edge gets its
      # certificate with it. Another domain replaces it in Settings → Domains.
      echo "SERVERA_FREE_NAME=$FREE_FQDN"
      echo "SERVERA_FREE_NAME_KEY=$FREE_KEY"
      echo "SERVERA_NAMES_URL=$NAMES_URL"
    fi
    if [ "$TUNNEL" -eq 1 ]; then
      # Reached through a Cloudflare Tunnel (ADR 0086): no endpoint, the edge on this machine
      # only, and the token the control plane keeps the tunnel and its records with.
      echo "SERVERA_TUNNEL=cloudflare"
      echo "SERVERA_CLOUDFLARE_TOKEN=$CF_TOKEN"
      echo "SERVERA_MESH_ENDPOINT="
      echo "SERVERA_EDGE_HTTP=127.0.0.1:"
      echo "SERVERA_EDGE_HTTPS=127.0.0.1:"
    elif [ "$PRIVATE" -eq 1 ]; then
      # Private until it is published (ADR 0099): no endpoint, and an edge on this machine only,
      # on its usual ports, which the Mac app forwards to.
      echo "SERVERA_DOOR=none"
      echo "SERVERA_MESH_ENDPOINT="
      echo "SERVERA_EDGE_HTTP=127.0.0.1:80"
      echo "SERVERA_EDGE_HTTPS=127.0.0.1:443"
    else
      echo "SERVERA_MESH_ENDPOINT=$PUBLIC_IP:51820"
    fi
    echo "SERVERA_GITHUB_TOKEN="
    echo "SERVERA_SERVER_IMAGE="
    echo "SERVERA_AGENT_IMAGE="
  } > "$SERVERA_DIR/.env.new"
  # Whole or not at all: a half-written .env would be taken for an installation the next time.
  # On the disk first: after a power cut the new name could otherwise stand for an empty file.
  sync "$SERVERA_DIR/.env.new"
  mv "$SERVERA_DIR/.env.new" "$SERVERA_DIR/.env"
  rm -rf "$CLAIM_FILE"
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
  step "Building Servera from $REPO ($REF)" "Built Servera from $REPO ($REF)"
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
    step "Loading images from $IMAGES_FILE" "Loaded images from $IMAGES_FILE"
    docker load -q -i "$IMAGES_FILE" >/dev/null || die "cannot load $IMAGES_FILE"
    docker image inspect "$NEW_AGENT" >/dev/null 2>&1 || die "$IMAGES_FILE does not contain $NEW_AGENT"
    [ -n "$JOIN_URL" ] || docker image inspect "$NEW_SERVER" >/dev/null 2>&1 || die "$IMAGES_FILE does not contain $NEW_SERVER"
  elif [ -n "$REGISTRY_TOKEN" ]; then
    step "Logging in to ${REGISTRY%%/*}" "Logged in to ${REGISTRY%%/*}"
    printf '%s' "$REGISTRY_TOKEN" | docker login "${REGISTRY%%/*}" -u "${REGISTRY_USER:-token}" --password-stdin >/dev/null ||
      die "registry login failed; check the token (it needs read:packages)"
  fi
  if [ -z "$IMAGES_FILE" ]; then
    step "Pulling Servera $VERSION_TAG" "Pulled Servera $VERSION_TAG"
    docker pull -q "$NEW_AGENT" >/dev/null || die "cannot pull $NEW_AGENT (private images need --registry-user and --registry-token)"
    [ -n "$JOIN_URL" ] || docker pull -q "$NEW_SERVER" >/dev/null || die "cannot pull $NEW_SERVER"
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
# >>> check images (scripts/install-images-test.sh runs this part by itself)
# What was pulled has to be what the release was published with, before anything of it runs: the
# digests in the release's images.txt, which comes from GitHub and not from the registry, and the
# release workflow's signature where cosign is installed. Images from a file or from a registry of
# one's own are the choice of whoever names them: there a missing signature is only said.
check_images() {
  local list="" code read=0 kind image digests digest want out official=0
  local report="Nothing was started. Try again, and if it says this again, report it: https://github.com/servera-build/servera/security/advisories/new"
  [ "$REGISTRY" != ghcr.io/servera-build/servera ] || official=1
  if [ "$official" -eq 1 ]; then
    list=$(curl -sSL --max-time 30 -w '\n%{http_code}' "https://github.com/servera-build/servera/releases/download/$VERSION/images.txt" 2>/dev/null) || true
    code=${list##*$'\n'}
    list=${list%$'\n'*}
    case $code in
      200) read=1 ;;
      404) die "$VERSION is not a published release of Servera. Nothing was started." ;;
      *) warn "could not read the release's list of images from GitHub, so the images were not compared with it" ;;
    esac
  fi
  for kind in agent server; do
    image=$NEW_AGENT
    if [ "$kind" = server ]; then
      [ -z "$JOIN_URL" ] || continue
      image=$NEW_SERVER
    fi
    digests=$(docker image inspect -f '{{range .RepoDigests}}{{println .}}{{end}}' "$image" | awk -v r="${image%:*}@" 'index($0, r) == 1 { print substr($0, length(r) + 1) }')
    digest=${digests%%$'\n'*}
    if [ "$read" -eq 1 ]; then
      want=$(printf '%s\n' "$list" | awk -v k="$kind" '$1 == k { sub(/^.*@/, "", $2); print $2; exit }')
      case $'\n'"$digests"$'\n' in
        *$'\n'"${want:-none}"$'\n'*) digest=$want ;;
        *) die "$image is not the image $VERSION was released with. $report" ;;
      esac
    fi
    command -v cosign >/dev/null 2>&1 || continue
    # Signed by the release workflow of servera-build/servera; releases before the repository moved
    # (ADR 0074) were signed by tayfunerbilen/servera's.
    if out=$(cosign verify "${image%:*}@$digest" \
      --certificate-identity-regexp '^https://github\.com/(servera-build|tayfunerbilen)/servera/\.github/workflows/release\.yml@refs/tags/v' \
      --certificate-oidc-issuer https://token.actions.githubusercontent.com 2>&1 >/dev/null); then
      log "$kind: signature verified"
    elif [ "$official" -eq 1 ]; then
      printf '%s\n' "$out"
      die "cosign cannot verify the signature of $image. An old cosign, or no way to sigstore.dev, can be the cause. $report"
    else
      warn "cosign cannot verify the signature of $image"
    fi
  done
}
# <<< check images
if [ "$BUILD" -eq 0 ] && [ -z "$IMAGES_FILE" ]; then check_images; fi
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
# A stack whose database never ran is not one to upgrade: a first start was cut off, and goes on below.
if [ "$UPGRADE" -eq 1 ] && [ -z "$JOIN_URL" ] && docker inspect servera-server >/dev/null 2>&1 &&
  [[ $(docker inspect -f '{{.State.StartedAt}}' servera-db 2>/dev/null || true) != 0001-* ]]; then
  step "Upgrading to $VERSION" "Upgraded to $VERSION"
  detail "with a database backup first"
  SERVERA_UPGRADE_HANDOFF=1 SERVERA_UPGRADE_STACK="$SHARE" bash "$SHARE/upgrade.sh" \
    --dir "$SERVERA_DIR" --server-image "$NEW_SERVER" --agent-image "$NEW_AGENT" --no-pull
  if [ "$UI" -eq 1 ]; then
    finish "Servera $VERSION is running" "    \033[2m›\033[0m The log: $LOG"
  else
    printf '\n  Servera %s is running.\n\n' "$VERSION"
  fi
  exit 0
fi
install -m 0755 "$SHARE/upgrade.sh" "$SERVERA_DIR/upgrade.sh"
[ ! -f "$SHARE/rotate-secrets.sh" ] || install -m 0755 "$SHARE/rotate-secrets.sh" "$SERVERA_DIR/rotate-secrets.sh"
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
step "Starting Servera" "Started Servera"
[ -n "$JOIN_URL" ] || set_image SERVERA_SERVER_IMAGE "$NEW_SERVER"
set_image SERVERA_AGENT_IMAGE "$NEW_AGENT"
docker compose --project-directory "$SERVERA_DIR" -f "$SERVERA_DIR/compose.yaml" --env-file "$SERVERA_DIR/.env" up -d --remove-orphans >/dev/null
if [ -n "$JOIN_CODE" ]; then
  # First the private network, apart from the rest: what is wrong with it is put right elsewhere.
  met=0
  for _ in $(seq 1 60); do
    if docker exec servera-mesh wg show servera0 latest-handshakes 2>/dev/null | awk -v k="$HOME_KEY" '$1 == k && $2 > 0 {f=1} END {exit !f}'; then met=1; break; fi
    sleep 2
  done
  if [ "$met" -eq 0 ]; then
    if [ "$NO_PUBLIC" -eq 1 ]; then
      die "this server did not reach Servera at $HOME_ENDPOINT (UDP). Check that UDP is not blocked here, then run the same command again"
    fi
    die "Servera has not connected to this server at $PUBLIC_IP. Open UDP 51820 in your provider's firewall, check that the address is this server's and that the computer Servera runs on is awake, then run the same command again"
  fi
fi
if [ -n "$JOIN_URL" ]; then
  for _ in $(seq 1 60); do
    grep -q '"connected to control plane"' <<<"$(docker logs servera-agent 2>&1)" && break
    sleep 2
  done
  grep -q '"connected to control plane"' <<<"$(docker logs servera-agent 2>&1)" ||
    die "the agent could not connect to $JOIN_NAME; see: docker logs servera-agent"
  if [ "$UI" -eq 1 ]; then
    finish "$(hostname -s) joined $JOIN_NAME" "    It appears under Servers in the dashboard." "    \033[2m›\033[0m The log: $LOG"
  else
    printf '\n  This server joined %s as a node. It appears under Nodes in the dashboard.\n\n' "$JOIN_NAME"
  fi
  exit 0
fi
for _ in $(seq 1 90); do
  curl -fsS http://127.0.0.1:8080/healthz >/dev/null 2>&1 && break
  sleep 2
done
curl -fsS http://127.0.0.1:8080/healthz >/dev/null || die "the control plane did not become healthy; see: docker logs servera-server"
if [ "$TUNNEL" -eq 1 ]; then
  step "Waiting for the Cloudflare Tunnel" "The Cloudflare Tunnel carries https://$PANEL_DOMAIN"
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

if [ "$PRIVATE" -eq 1 ]; then
  # Its caller may keep this output (the Mac app does), so the token stays in .env.
  first="Open http://127.0.0.1:8080 on this machine."
  [[ $(curl -fsS http://127.0.0.1:8080/api/v1/setup 2>/dev/null || true) != *'"needsSetup":true'* ]] ||
    first="Create the owner account at http://127.0.0.1:8080/setup, with SERVERA_SETUP_TOKEN from $SERVERA_DIR/.env."
  if [ "$UI" -eq 1 ]; then
    finish "Servera $VERSION is ready" "    $first" "  \033[2m›\033[0m The log: $LOG"
  else
    printf '\n  Servera %s is running.\n\n  %s\n\n' "$VERSION" "$first"
  fi
  exit 0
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

if [ "$UI" -eq 1 ]; then
  if [ -n "${SETUP_TOKEN:-}" ]; then
    first="    Open \033[4m$PANEL_URL/setup#token=$SETUP_TOKEN\033[0m\n    and create the owner account. \033[2mOnly someone with this link can.\033[0m"
  else
    first="    Open \033[4m$PANEL_URL\033[0m and sign in."
  fi
  finish "Servera $VERSION is ready" "$first" "" \
    "  \033[2m›\033[0m Then: Settings → Backups, and keep a copy of $SERVERA_DIR/.env off this server." \
    "  \033[2m›\033[0m Logs: docker compose -f $SERVERA_DIR/compose.yaml logs -f   Upgrade: run this installer again" \
    "  \033[2m›\033[0m This installation's log: $LOG"
else
cat <<EOF

  Servera $VERSION is running.

  $SETUP_STEP
  2. Settings → Backups: configure off-site storage and save the recovery key somewhere safe.
  3. Back up $SERVERA_DIR/.env (it contains SERVERA_SECRET_KEY) outside this server.

  Logs:     docker compose -f $SERVERA_DIR/compose.yaml logs -f
  Upgrade:  run this installer again

EOF
fi
