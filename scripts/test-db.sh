#!/usr/bin/env bash
# Runs the server tests against a throwaway Postgres instance in Docker.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."
make web/dist/index.html

container=
cleanup() {
  if [[ -n "$container" ]]; then
    docker rm --force --volumes "$container" >/dev/null
  fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

container=$(docker run --detach --publish 127.0.0.1::5432 \
  --tmpfs /var/lib/postgresql --env POSTGRES_PASSWORD=postgres postgres:18-alpine)
address=$(docker port "$container" 5432/tcp)

# The image starts a temporary server on a Unix socket during initialization.
# A TCP check waits for the server that the Go tests can reach.
ready_deadline=$((SECONDS + 30))
until docker exec "$container" pg_isready -q -h 127.0.0.1 -U postgres -d postgres -t 1; do
  if (( SECONDS >= ready_deadline )); then
    echo "Postgres did not become ready within 30 seconds" >&2
    docker logs "$container" >&2
    exit 1
  fi
  sleep 1
done

SERVERA_TEST_DATABASE_URL="postgres://postgres:postgres@$address/postgres?sslmode=disable" \
  go test -count=1 -v ./internal/server/ "$@"
