# Work on Servera

The local stack is a complete Servera on one server, running on Docker: the same images and the
same code paths as production, with `*.localhost` domains instead of real ones.

## Requirements

- Docker (Docker Desktop on macOS works) with at least 6 GB of memory for the VM
- Go 1.27+, Node.js 22+ (for the dashboard), `make`, `openssl`
- Ports 80, 443 and 8080 free on the host

## Start

```bash
make dev
```

This generates `deploy/dev/.env` with fresh secrets on the first run (it is git-ignored and must
never be committed), builds the dashboard and the images, and starts:

| Container | Role |
|---|---|
| `servera-db` | control-plane PostgreSQL |
| `servera-server` | API + dashboard, `http://localhost:8080` |
| `servera-agent` | agent of the one server (`local`) |
| `servera-edge` | Caddy on ports 80/443 |
| `servera-buildkit` | image builds |

Open **http://servera.localhost** and create the first account. Generated service domains look like
`http://<service>-<project>.servera.localhost` (`http://<project>.servera.localhost` for a service named
as its project); browsers and curl resolve `*.localhost` to your machine.

## Everyday commands

```bash
make dev-logs                # follow logs of all Servera containers
make test                    # Go unit tests
SERVERA_NET_TESTS=1 make test  # include tests that reach GitHub
scripts/test-db.sh           # Go store tests on a throwaway Postgres 18 (needs only Docker and Go)
scripts/smoke-test.sh        # end-to-end test against the running stack
scripts/security-test.sh     # build, runtime and API security checks (needs make build-cli)
scripts/storage-test.sh      # buckets end to end with the AWS CLI (needs make build-cli)
scripts/import-test.sh       # Railway import of every environment, against a fake Railway API
scripts/import-dokploy-test.sh  # Dokploy import of every environment, against a fake Dokploy API
scripts/languages-test.sh    # every app in examples/ builds and answers (needs make build-cli)
make dev-down                # stop (data stays in Docker volumes)
```

After changing Go code, rebuild the affected container:

```bash
docker compose -f deploy/dev/compose.yaml --env-file deploy/dev/.env up -d --build servera-server servera-agent
```

For dashboard work, run the Vite dev server (see `web/README.md`); it proxies `/api` to `localhost:8080`.

## End-to-end smoke test

`scripts/smoke-test.sh` signs in (or completes setup), creates a project, and verifies:

1. a Docker image service with a generated domain answers over HTTP;
2. a PostgreSQL database: write a row, back up, delete the row, restore, the row is back;
3. a Git repository built with Railpack, with `DATABASE_URL=${{Postgres.DATABASE_URL}}` resolved, answers over HTTP.

Override the account with `SERVERA_EMAIL` / `SERVERA_PASSWORD` and the test app with `SMOKE_REPO`,
`SMOKE_BRANCH`, `SMOKE_ROOT_DIR`.

## Private repositories

Until the GitHub App integration lands, set `SERVERA_GITHUB_TOKEN` in `deploy/dev/.env` to a
fine-grained token with read access to the repositories you want to build, then restart the stack.

## Resetting

`make dev-down` keeps data. To start from scratch, remove the stack's volumes as well
(`docker compose -f deploy/dev/compose.yaml --env-file deploy/dev/.env down -v`) and the containers
Servera created (`docker ps -a --filter label=dev.servera.managed=true`). This deletes all local data.
