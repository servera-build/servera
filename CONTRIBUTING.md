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
| Dashboard | `cd web && npx tsc -b && npx eslint src && npm test` | when `web/` changes |
| Scripts | `shellcheck -S warning scripts/*.sh` | when `scripts/` changes |
| Models | `scripts/tla-check.sh` (TLA+, needs Java 11+ or Docker) | when `docs/formal/` or what it models changes |
| End to end | `scripts/<area>-test.sh` against `make dev` | for the area you change (databases, backups, domains, imports…) |
| A template | `go test ./internal/server -run Templates`, `scripts/stacks-test.sh <key>` | when `templates/` changes (CI runs both) |
| Client matrix | `scripts/client-matrix-test.sh` | for any change to deploys, restarts, networking or database images |

The client matrix runs long-lived clients in Node, Bun, Python, Go and Java with their common
Postgres, MySQL and Redis libraries, plus nginx, through redeploys, restarts, upgrades, rebuilds and
moves. A change passes when no service name ever fails to resolve and every client recovers on
its own. CI runs the unit tests, linters, migration compatibility and a vulnerability scan on every
pull request.

## Conventions

- **English everywhere** in the repository: code, comments, docs, commit messages.
- **Docs are part of the change.** A feature or an operational step is not done until it is in
  [`docs/`](docs). Keep [`docs/ROADMAP.md`](docs/ROADMAP.md) and [`CHANGELOG.md`](CHANGELOG.md)
  (under **Unreleased**, written from the user's side) current.
- **Commits:** imperative mood, a subject of 72 characters or less, a body that explains why.
- **No secrets** in commits: tokens, passwords, private keys, `.env` files. Examples use
  `example.com` and documentation addresses (`192.0.2.0/24`).
- **Database migrations** must stay compatible with the last release (`scripts/check-migrations.sh`,
  [ADR 0021](docs/adr/0021-upgrade-compatibility.md)): add, never rename or drop in the same release.
- **Database versions** live in one file, [`internal/catalog/catalog.json`](internal/catalog/catalog.json)
  ([ADR 0029](docs/adr/0029-pinned-images-and-version-catalog.md)). A weekly workflow refreshes each
  series' end of support from endoflife.date and opens a pull request; offering a new series means
  editing `offered` there, with the image, the upgrade path and a test that cover it.
- **UI** follows [the experience design](docs/design/experience.md): check every state (empty,
  loading, error, long content, both themes) before calling a screen done.

## Pull requests

Keep a pull request to one change. Describe what it does, why, how you tested it (which scripts,
on what), and anything a reviewer should look at closely. Screenshots for UI changes.

CI runs the unit tests, the linters and the migration check, not the end-to-end scripts (they need
the local stack): a maintainer runs those of the area you changed before merging, and tells you in
the pull request what they found. Pull requests are squash-merged.

### Sign your work (DCO)

Servera is under the [Apache License 2.0](LICENSE). Every commit carries a `Signed-off-by` line, by
which you certify the [Developer Certificate of Origin](https://developercertificate.org): that you
wrote the change, or otherwise have the right to submit it under the project's license.

```bash
git commit -s                 # adds: Signed-off-by: Your Name <you@example.com>
git rebase --signoff main     # signs off the commits already on your branch
```

A check on every pull request says which commits lack it.

## Security

Please do not open public issues for vulnerabilities: see [SECURITY.md](SECURITY.md).

## Code of conduct

Everyone taking part follows our [Code of Conduct](CODE_OF_CONDUCT.md).
