# Contributing to Servera

Thanks for helping. Servera runs other people's apps and databases, so the bar is "it keeps working
for everyone who depends on it": every change comes with its tests and its documentation.

## Getting started

```bash
make dev          # the local stack: control plane, agent, edge, BuildKit (needs Docker, Go, Node.js)
make test         # unit tests
```

`make test` and `make lint` can run before starting the stack. If the dashboard has yet to be
built, they create a placeholder for Go to embed.

Open http://servera.localhost. [Local development](docs/guides/local-development.md) covers the
stack, a second node (`scripts/dev-node.sh up`), and how to reset it.

## Questions

Ask in [Discussions](https://github.com/servera-build/servera/discussions) (**Q&A**): how to do
something, whether Servera suits a setup, what an error means. Issues are for bugs and for features
to add; an issue that is a question is moved there.

## What happens to an issue

A new issue gets **`needs-triage`**. A maintainer answers within two working days and labels it:

| Label | Means |
| --- | --- |
| `bug`, `enhancement`, `question`, `documentation` | what kind of issue it is |
| `area: …` | the part of Servera it is about (databases, backups, templates, networking…) |
| `needs-info` | we need something from you (steps, logs, versions) before we can go on |
| `needs-design` | the approach has to be agreed first, often in an ADR |
| `accepted` | agreed: it will be done, by a maintainer or by you if you offered |
| `help wanted`, `good first issue` | a good place to contribute |
| `wontfix`, `duplicate` | closed, with the reason in a comment |

A bug report is reproduced on the local stack before it is accepted. A feature is weighed against
[the roadmap](docs/ROADMAP.md) and the ADRs; if we say no, we say why. If you want to send the pull
request yourself, say so in the issue and wait for `accepted`, so your work does not go into an
approach we would not merge.

## Before you write code

- **Read the relevant [ADR](docs/adr/README.md).** A decision that is expensive to reverse (a data
  format, a network layout, a public API) gets a new ADR in the same pull request, with the
  alternatives you considered.
- **For anything that touches how services start, stop, move or are reached**, write down what an
  app connected to them goes through first (see [ADR 0028](docs/adr/0028-stable-service-addresses.md)).
- **Open an issue first** for a larger change, so we can agree on the approach.
- **Adding an app template** needs no Go: it is a Compose file and an icon in `templates/<key>/`.
  [templates/README.md](templates/README.md) says how to write one and test it.

## Tests

| What | Command | When |
| --- | --- | --- |
| Unit tests, vet, formatting | `make test`, `make lint`, `gofmt -l ./cmd ./internal` | always |
| Postgres integration | `scripts/test-db.sh` (needs Docker) | when server queries or migrations change |
| Read-only queries on real databases | `SERVERA_TEST_DOCKER=docker go test ./internal/server -run TestReadOnlyOnRealDatabases` | when the database browser's queries or a database's versions change |
| Off-site storage integration | `scripts/test-offsite.sh` (needs Docker) | when off-site storage changes |
| Dashboard | `cd web && npx tsc -b && npx eslint src && npm test` | when `web/` changes |
| Scripts | `shellcheck -S warning scripts/*.sh` | when `scripts/` changes |
| Models | `scripts/tla-check.sh` (TLA+, needs Java 11+ or Docker) | when `docs/formal/` or what it models changes |
| End to end | `scripts/<area>-test.sh` against `make dev` | for the area you change (databases, backups, domains, imports…) |
| A template | `go test ./internal/server -run Templates`, `scripts/stacks-test.sh <key>` | when `templates/` changes (CI runs both) |
| Client matrix | `scripts/client-matrix-test.sh` | for any change to deploys, restarts, networking or database images |

`scripts/test-db.sh` runs the server tests against a temporary Postgres 18 instance and removes
the container on exit. It forwards arguments to `go test`, so you can select a test with `-run`.
CI supplies Postgres in the Go job. The database tests skip when `SERVERA_TEST_DATABASE_URL` is
unset, so `make test` can still run without Docker. To use your own instance, set the URL to a
dedicated test instance and use a role that can create databases. Each test creates and drops
its own database.

The client matrix runs long-lived clients in Node, Bun, Python, Go and Java with their common
Postgres, MySQL and Redis libraries, plus nginx, through redeploys, restarts, upgrades, rebuilds and
moves. A change passes when no service name ever fails to resolve and every client recovers on
its own. CI runs the unit and Postgres integration tests, linters, the migration compatibility
check and a vulnerability scan on every pull request.

## Conventions

- **English everywhere** in the repository: code, comments, docs, commit messages.
- **Docs are part of the change.** A feature or an operational step is not done until it is in
  [`docs/`](docs). Keep [`docs/ROADMAP.md`](docs/ROADMAP.md) and [`CHANGELOG.md`](CHANGELOG.md)
  (under **Unreleased**, written from the user's side) current. [docs.servera.build](https://docs.servera.build)
  is built from `docs/` on every push to main; `npm --prefix site install` then
  `npm --prefix site run dev` shows it locally. A new guide goes in a group of the sidebar
  (`site/.vitepress/config.mjs`).
- **Commits:** imperative mood, a subject of 72 characters or less, a body that explains why.
- **No secrets** in commits: tokens, passwords, private keys, `.env` files. Examples use
  `example.com` and documentation addresses (`192.0.2.0/24`).
- **API routes** under `/api/v1` are declared once, in `declaredRoutes` in
  [`internal/server/routes.go`](internal/server/routes.go), with named request and response types and
  the role they need, which the handler takes with `routeAccess(r)`
  ([ADR 0046](docs/adr/0046-openapi-from-declared-routes.md)). `make openapi` rebuilds
  `docs/api/openapi.json` and the dashboard's `web/src/lib/openapi.gen.ts` from them; tests fail when
  either is out of date or a route is missing. Only the event streams and terminal WebSocket
  listed in [routes_test.go](internal/server/routes_test.go) are outside the document.
- **API errors** that a client tells apart get a code (`snake_case`, for what went wrong) in
  [`internal/server/api.go`](internal/server/api.go), listed under
  [Errors](docs/guides/api-tokens.md#errors). Clients branch on the code, never on the text.
- **Database migrations** must stay compatible with the last release (`scripts/check-migrations.sh`,
  [ADR 0021](docs/adr/0021-upgrade-compatibility.md)): add, never rename or drop in the same release.
- **GitHub Actions** are named by the full commit with the version behind it
  (`actions/checkout@<commit> # v4.4.0`); CI refuses a tag, which can be moved to other code.
- **Database versions** live in one file, [`internal/catalog/catalog.json`](internal/catalog/catalog.json)
  ([ADR 0029](docs/adr/0029-pinned-images-and-version-catalog.md)). A weekly workflow refreshes each
  series' end of support from endoflife.date and opens a pull request; offering a new series means
  editing `offered` there, with the image, the upgrade path and a test that cover it.
- **Database engine facts** (a template's engine, its port, its client's name, whether it takes an
  import or point-in-time recovery) are in [`internal/dbengine`](internal/dbengine/dbengine.go), which
  the server, the agent and the CLI read. The dashboard reads what a service can do from its
  `database` field in the API, not from its template. What differs in how an engine does its work
  stays with that work.
- **Deployment statuses** are the `DeploymentStatus` constants in
  [`internal/server/store.go`](internal/server/store.go). Code and queries that ask for several take
  them from the named sets there (`inProgressStatuses()`, `runningStatuses()`, …): a query passes its
  set as `status = ANY($n)`, or writes it in with `sqlIn` where a generic plan would differ. A new
  status gets a row in the table in `internal/server/deploymentstatus_test.go`, which decides its sets.
- **UI** follows [the experience design](docs/design/experience.md): check every state (empty,
  loading, error, long content, both themes) before calling a screen done.

## Pull requests

Keep a pull request to one change. Describe what it does, why, how you tested it (which scripts,
on what), and anything a reviewer should look at closely. Screenshots for UI changes.

A maintainer runs the end-to-end scripts for the area you changed against the local stack before
merging and reports the results in the pull request. Pull requests are squash-merged.

### Sign your work (DCO)

Servera is under the [Apache License 2.0](LICENSE). Every commit carries a `Signed-off-by` line, by
which you certify the [Developer Certificate of Origin](https://developercertificate.org): that you
wrote the change, or otherwise have the right to submit it under the project's license.

```bash
git commit -s                 # adds: Signed-off-by: Your Name <you@example.com>
git rebase --signoff main     # signs off the commits already on your branch
```

A check on every pull request says which commits lack it.

## Releases

Until 1.0, a release candidate (`v0.1.0-rc.N`) every **week**, from what is on main and passes CI,
the upgrade-path test from the previous release and the changelog's review. A week with nothing
worth upgrading for is skipped, not padded. From 1.0 on, a minor release every month and patch
releases when a fix cannot wait; a security fix is released as soon as it is ready, whatever the
day (its notes get a **Security** section, and the dashboard asks every administrator to upgrade).

Each release's notes are its section of [`CHANGELOG.md`](CHANGELOG.md); the release workflow
refuses a final release without **Upgrade notes**. [Upgrading](docs/guides/upgrading.md) says what
an upgrade does.

## Security

Please do not open public issues for vulnerabilities: see [SECURITY.md](SECURITY.md).

## Code of conduct

Everyone taking part follows our [Code of Conduct](CODE_OF_CONDUCT.md).
