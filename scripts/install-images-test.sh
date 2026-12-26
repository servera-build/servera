#!/usr/bin/env bash
# Tests the installer's check of the images it pulled (check_images in install.sh): an image the
# release was not published with, or one whose signature cosign refuses, stops the installer before
# anything of it runs; a GitHub that cannot be reached does not.
#
# Runs that part of the real install.sh with stand-ins for docker, curl and cosign.
#
# Usage: scripts/install-images-test.sh
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
ok() { echo "✔ $*"; }
fail() { echo "✖ $*" >&2; exit 1; }

sed -n '/^# >>> check images/,/^# <<< check images/p' "$ROOT/scripts/install.sh" >"$WORK/part.sh"
grep -q '^check_images()' "$WORK/part.sh" || fail "install.sh has no check_images"

A=sha256:aaaa S=sha256:5555 X=sha256:0bad
OFFICIAL=ghcr.io/servera-build/servera

# run NAME=VALUE…: the check, with what the stand-ins answer. Its output is in $WORK/out.
run() {
  env -i PATH="$PATH" WORK="$WORK" REGISTRY=$OFFICIAL JOIN_URL="" CODE=200 COSIGN=none \
    AGENT_HAS=$A SERVER_HAS=$S LIST="server $OFFICIAL-server@$S
agent $OFFICIAL-agent@$A" "$@" bash -c '
    set -euo pipefail
    VERSION=v1.2.3 NEW_AGENT=$REGISTRY-agent:v1.2.3 NEW_SERVER=$REGISTRY-server:v1.2.3
    log() { echo "log: $*"; }
    warn() { echo "warn: $*"; }
    die() { echo "die: $*"; exit 1; }
    docker() { # image inspect -f … IMAGE, as Docker lists them: every name the image has
      local has=$AGENT_HAS image=${!#} d
      case $image in *-server:*) has=$SERVER_HAS ;; esac
      echo "registry.example.com/copy@sha256:c0b1"
      for d in $has; do echo "${image%:*}@$d"; done
      echo
    }
    curl() {
      case "$*" in *"/releases/download/v1.2.3/images.txt"*) ;; *) echo "asked for $*" >&2; exit 9 ;; esac
      [ "$CODE" = 200 ] && printf "%s\n" "$LIST"
      printf "\n%s" "$CODE"
      [ "$CODE" != 000 ]
    }
    if [ "$COSIGN" != none ]; then
      cosign() {
        echo "$2" >>"$WORK/asked"
        [ "$COSIGN" = good ] || { echo "Error: no matching signatures" >&2; return 1; }
      }
    else
      command() { [ "$*" != "-v cosign" ] && builtin command "$@"; }
    fi
    . "$WORK/part.sh.run"
    check_images
    echo "went on"' >"$WORK/out" 2>&1
}
# Only the function: what calls it in the installer stands behind its last line.
sed '/^# <<< check images/,$d' "$WORK/part.sh" >"$WORK/part.sh.run"

passes() { local what=$1; shift; run "$@" && grep -q '^went on$' "$WORK/out" || { cat "$WORK/out"; fail "$what: stopped"; }; }
stops() { # WHAT, the words it stops with, …
  local what=$1 words=$2; shift 2
  if run "$@"; then cat "$WORK/out"; fail "$what: went on"; fi
  grep -q "^die: .*$words" "$WORK/out" || { cat "$WORK/out"; fail "$what: stopped for another reason"; }
  ok "$what: stops"
}
says() { grep -q "$1" "$WORK/out" || { cat "$WORK/out"; fail "does not say: $1"; }; }
quiet() { ! grep -q '^warn' "$WORK/out" || { cat "$WORK/out"; fail "warns"; }; }

passes "the release's images"; quiet; ok "the release's images: goes on"
passes "an image with two digests" AGENT_HAS="sha256:0001 $A"; quiet; ok "one of two digests is the release's: goes on"
stops "another agent image" "not the image v1.2.3 was released with" AGENT_HAS=$X
stops "another server image" "not the image v1.2.3 was released with" SERVER_HAS=$X
stops "an image without a digest" "not the image v1.2.3 was released with" AGENT_HAS=
stops "a list without the agent" "not the image v1.2.3 was released with" LIST="server $OFFICIAL-server@$S"
stops "an empty list" "not the image v1.2.3 was released with" LIST=
stops "no such release" "not a published release" CODE=404
passes "GitHub out of reach" CODE=000; says '^warn: could not read'; ok "GitHub out of reach: says so and goes on"
passes "GitHub answers 503" CODE=503; says '^warn: could not read'; ok "GitHub answers 503: says so and goes on"
passes "a server that joins" JOIN_URL=https://x SERVER_HAS=$X; quiet; ok "a server that joins has no server image: goes on"

: >"$WORK/asked"
passes "a good signature" COSIGN=good; says 'agent: signature verified'; says 'server: signature verified'
[ "$(cat "$WORK/asked")" = "$OFFICIAL-agent@$A
$OFFICIAL-server@$S" ] || { cat "$WORK/asked"; fail "cosign was asked about something else than the pulled digests"; }
ok "a good signature, asked by digest: goes on"
stops "a bad signature" "cosign cannot verify the signature" COSIGN=bad
says 'no matching signatures'
stops "a bad signature and GitHub out of reach" "cosign cannot verify the signature" COSIGN=bad CODE=000

passes "a registry of one's own" REGISTRY=registry.example.com:5000/servera AGENT_HAS=$X SERVER_HAS=$X CODE=404
quiet; ok "a registry of one's own: goes on"
passes "a registry of one's own, unsigned" REGISTRY=registry.example.com:5000/servera COSIGN=bad
says '^warn: cosign cannot verify'; ok "a registry of one's own, unsigned: says so and goes on"
echo "The check of the images holds."
