#!/usr/bin/env bash
# Checks the TLA+ models in docs/formal with TLC (ADR 0033): the designs must hold, and the flawed
# variants must be caught, so a model that stopped checking anything does not pass unnoticed.
#
# Needs Java 11+ (or Docker, which runs it in eclipse-temurin). TLC is downloaded once, pinned by
# its checksum.
#
# Usage: scripts/tla-check.sh [model...]   e.g. scripts/tla-check.sh Takeover
set -euo pipefail
cd "$(dirname "$0")/../docs/formal"

# A stable release: v1.8.0 is a pre-release whose jar is rebuilt in place, which breaks the checksum.
TLA_VERSION=v1.7.4
TLA_SHA256=936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88
CACHE=${XDG_CACHE_HOME:-$HOME/.cache}/servera/tla
JAR=$CACHE/tla2tools-$TLA_VERSION.jar

ok() { printf '\033[32m✔ %s\033[0m\n' "$*"; }
fail() { printf '\033[31m✖ %s\033[0m\n' "$*"; exit 1; }

sha256() { if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1; }
if [ ! -f "$JAR" ] || [ "$(sha256 "$JAR")" != "$TLA_SHA256" ]; then
  mkdir -p "$CACHE"
  curl -fsSL -o "$JAR.tmp" "https://github.com/tlaplus/tlaplus/releases/download/$TLA_VERSION/tla2tools.jar"
  [ "$(sha256 "$JAR.tmp")" = "$TLA_SHA256" ] || { rm -f "$JAR.tmp"; fail "tla2tools.jar does not match its checksum"; }
  mv "$JAR.tmp" "$JAR"
fi

java_major() { java -version 2>&1 | sed -n 's/.*version "\([0-9]*\)\.*\([0-9]*\).*/\1 \2/p' | awk '{print ($1 == 1) ? $2 : $1}'; }
if command -v java >/dev/null && [ "$(java_major)" -ge 11 ]; then
  tlc() { local states; states=$(mktemp -d); java -XX:+UseParallelGC -cp "$JAR" tlc2.TLC -workers auto -deadlock -metadir "$states" "$@"; rm -rf "${states:?}"; }
else
  # TLC's state queue goes to a directory of the host, not the container's disk: a large model
  # would fill Docker's virtual disk.
  tlc() { local states; states=$(mktemp -d); docker run --rm -m 5g -v "$CACHE:/tla:ro" -v "$states:/states" -v "$PWD:/m" -w /m eclipse-temurin:21-jre \
    java -XX:+UseParallelGC -Xmx4g -cp "/tla/$(basename "$JAR")" tlc2.TLC -workers auto -deadlock -metadir /states "$@"; rm -rf "${states:?}"; }
fi

# model config expectation
CHECKS=(
  "Takeover Takeover hold"
  "Takeover TakeoverDeep hold"
  "Takeover TakeoverAsyncAlone violate"
  "Takeover TakeoverNoCatchUp violate"
  "Takeover TakeoverStaleCommand violate"
  "Register Register hold"
  "Register RegisterAnyValue violate"
)
for c in "${CHECKS[@]}"; do
  read -r model cfg want <<<"$c"
  if [ $# -gt 0 ] && ! printf '%s\n' "$@" | grep -x "$model" >/dev/null; then continue; fi
  start=$(date +%s)
  out=$(tlc -config "$cfg.cfg" "$model.tla" 2>&1) || true
  rm -f "${model}"_TTrace_*
  states=$(sed -n 's/.* \([0-9,]*\) distinct states found.*/\1/p' <<<"$out" | tail -1)
  took=$(( $(date +%s) - start ))s
  if grep -q "No error has been found" <<<"$out"; then
    [ "$want" = hold ] || fail "$cfg: expected a violation, none found ($states states)"
    ok "$cfg holds: $states distinct states, $took"
  elif grep -q "is violated" <<<"$out"; then
    [ "$want" = violate ] || { echo "$out" | tail -60; fail "$cfg: violated"; }
    ok "$cfg is caught, as it must be: $(grep -c '^State [0-9]*:' <<<"$out") steps to $(grep -o 'Invariant [A-Za-z]* is violated' <<<"$out")"
  else
    echo "$out" | tail -40
    fail "$cfg: TLC did not finish"
  fi
done
