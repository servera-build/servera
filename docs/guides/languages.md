# Languages

Servera builds apps without configuration with [Railpack](builds.md), the builder Railway uses, so
an app that deploys on Railway deploys here the same way. Every language below is checked end to end
by `scripts/languages-test.sh`, which deploys the apps in [`examples/`](../../examples) with
`servera up` and fetches their pages. Build times from that run (a warm builder, small apps):

| Example | Detected as | Build |
|---|---|---|
| [Node.js](../../examples/node) | `node` | ~40 s |
| [Python](../../examples/python) (Flask + gunicorn) | `python` | ~30 s |
| [Go](../../examples/go) | `golang` | ~25 s |
| [PHP](../../examples/php) | `php` (FrankenPHP) | ~40 s |
| [Ruby](../../examples/ruby) (Sinatra + Puma) | `ruby` | ~100 s |
| [Java](../../examples/java) (Maven) | `java` | ~60 s |
| [Rust](../../examples/rust) | `rust` | ~100 s |
| [Static site](../../examples/static) | `staticfile` | ~20 s |
| [Dockerfile](../../examples/dockerfile) | Dockerfile | ~15 s |

Railpack also detects Deno, Bun, Elixir/Phoenix, .NET, Gleam, C/C++ (CMake, Meson), Zig and shell
scripts.

## Rules for every app

1. **Listen on `$PORT`, on all interfaces** (`0.0.0.0`, not `localhost`). Servera sets `PORT`
   (8080 unless the service sets a port) and routes the domain to it.
2. **Pin the language version** in the file your ecosystem uses (below). Without one you get
   Railpack's current default, which moves with Railpack upgrades. Any version can also be forced
   with a `RAILPACK_<LANGUAGE>_VERSION` variable on the service.
3. **Commit the lock file** (`package-lock.json`, `poetry.lock`/`uv.lock`, `Gemfile.lock`,
   `go.sum`, `Cargo.lock`, `composer.lock`): builds are reproducible and faster.
4. **Database migrations** go in the service's pre-deploy command (`npm run migrate`,
   `python manage.py migrate`, `php artisan migrate --force`, `bundle exec rails db:migrate`): it
   runs inside the environment, with the database reachable, before the new version takes traffic.
   Build steps cannot reach your databases. A `release:` line in a `Procfile` does the same without
   the setting, see [below](#a-release-line-in-the-procfile).
5. **Variables** are available while building (Railpack passes them as secrets, a Dockerfile as
   build arguments) and at runtime.

### A release line in the Procfile

When Railpack builds the app and its `Procfile` has a line such as `release: python manage.py migrate`,
that command runs before each new version starts, as the pre-deploy command does. The version does not
start when it fails. The deployment's log says `Running pre-deploy command from the Procfile:` and the command.

- The line belongs to the version: a redeploy or a rollback runs the one of the version it brings back.
- A **Pre-deploy command** in the settings, `servera.ts` or `railway.json` wins. To run nothing, set it to `true`.
- It counts where `web:` does. A service that starts with another command, such as a worker from the same
  repository with a **Start command** of its own, leaves the line out, so that two services do not migrate one
  database at the same time. So does one with `RAILPACK_START_CMD` or a start command in `railpack.json`. Its log
  says so. Set the pre-deploy command where you want it.
- With a Dockerfile and for a static site the line is not run, and the log says so.
- Like the pre-deploy command, it does not see the service's volume. When the database is a file there, such as SQLite,
  put the migration in front of the **Start command**: `python manage.py migrate && gunicorn …`.
- A [dropped folder](drop-a-folder.md) gets the line as its **Pre-deploy command** when the service is made, or in
  front of its **Start command** when it has a volume. Change it there afterwards; when you empty it, the line of the `Procfile` counts.
- The agent of the server that builds has to be [up to date](upgrading.md). An older one does not send the line, and
  nothing is run.

## Node.js

- Detected by `package.json`. The package manager comes from the lock file (npm, pnpm, Yarn,
  Bun).
- Runs the `start` script (or `main`). Frameworks are recognized: Next.js, Nuxt, Remix, Astro,
  SvelteKit, Vite SPAs (served as static files), NestJS…
- Version: `engines.node` in `package.json`, `.nvmrc` or `.node-version`
  (`RAILPACK_NODE_VERSION`).
- Step by step: [Next.js with Postgres](nextjs.md).

## Python

- Detected by `requirements.txt`, `pyproject.toml` (pip, Poetry, PDM, uv) or `Pipfile`.
- Start command: a `Procfile` `web:` line is the clearest (`gunicorn app:app --bind 0.0.0.0:$PORT`).
  Django is recognized, and so are FastAPI and FastHTML apps with a `main.py` and `uvicorn`.
- Version: `.python-version`, `runtime.txt` or `pyproject.toml` (`RAILPACK_PYTHON_VERSION`).
- Step by step: [Django with Postgres and a worker](django.md), and what differs for FastAPI.

## Go

- Detected by `go.mod`; builds the main package into one binary and runs it. Pick another main
  package with `RAILPACK_GO_BIN`, a workspace module with `RAILPACK_GO_WORKSPACE_MODULE`.
- Version: the `go` line of `go.mod` (`RAILPACK_GO_VERSION`).

## PHP and Laravel

- Detected by `index.php` or `composer.json`; served by FrankenPHP (Caddy) on `$PORT`.
- Laravel is recognized: the document root is `public/` (`RAILPACK_PHP_ROOT_DIR` to change it), and
  the configuration, routes and events are cached during the build. **Set `APP_KEY` (and the rest
  of the configuration) as variables before the first deploy**: a cached configuration does not
  read runtime variables. Run `php artisan migrate --force` as the pre-deploy command.
- Version: `require.php` in `composer.json`. Extensions from `ext-*` requirements, or
  `RAILPACK_PHP_EXTENSIONS`.
- Step by step: [Laravel with MySQL, a queue and the scheduler](laravel.md).

## Ruby and Rails

- Detected by `Gemfile`. Rails is recognized (assets precompiled, `rails server`); otherwise use a
  `Procfile` `web:` line. Bind to `0.0.0.0` and `$PORT` (Sinatra: `set :bind, "0.0.0.0"`).
- Commit `Gemfile.lock` with the Linux platforms (`bundle lock --add-platform x86_64-linux
  aarch64-linux`).
- Version: `.ruby-version` or the `ruby` line of the `Gemfile` (`RAILPACK_RUBY_VERSION`).

## Java

- Detected by `pom.xml` (Maven) or `build.gradle(.kts)` (Gradle, wrapper preferred); runs the built
  jar with `java -jar`. Build an executable jar (a `Main-Class` in the manifest, or Spring Boot's
  plugin).
- Version: `RAILPACK_JDK_VERSION` (default: a current LTS), `RAILPACK_GRADLE_VERSION`.

## Rust

- Detected by `Cargo.toml`; builds in release mode and runs the binary. Pick one of several with
  `RAILPACK_RUST_BIN`, a workspace member with `RAILPACK_CARGO_WORKSPACE`.
- Version: `rust-toolchain.toml` / `rust-toolchain` (`RAILPACK_RUST_VERSION`).
- The first build compiles every dependency; later builds reuse the service's build cache.

## Static sites

- Detected by `index.html` at the root (or a `Staticfile`); served by Caddy on `$PORT`. To serve
  a folder whatever else the repository holds, set the builder to **Static files** and pick the folder
  ([builds](builds.md#static-sites)).
- Single-page apps built with Vite are detected as Node apps and served the same way after the
  build.

## Anything else: a Dockerfile

A `Dockerfile` at the root (or at the path set in the service's build settings) is used instead of
Railpack. See [builds](builds.md#dockerfile-notes) for cache mounts and the `# syntax` line.

## Moving from Railway

Railpack and `railway.json` / `railway.toml` behave the same, so most apps need no change. Check:

- with the [importer](import-from-railway.md), `*.railway.internal` names and `RAILWAY_*`
  variables keep working; a project moved by hand uses `*.servera.internal` and `SERVERA_*`, with
  the same values. `${{Postgres.DATABASE_URL}}` style references work unchanged either way;
- object storage: Railway buckets become Servera [buckets](buckets.md) with the same variable
  names;
- the [import guide](import-from-railway.md) moves projects, services, variables and data.
