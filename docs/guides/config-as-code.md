# Config as code

Keep deployment settings next to your code ([ADR 0013](../adr/0013-config-as-code.md),
[ADR 0014](../adr/0014-servera-ts.md)):

- **`servera.ts`** (recommended) or **`servera.json`** describes a project's environments and is
  applied with `servera config plan/apply`.
- **`railway.json` / `railway.toml`** in a service's code are read at build time, for repositories
  that come from Railway.

## servera.ts

```bash
servera config init        # servera.ts from the linked environment (or a starter) + servera-env.d.ts
servera config plan        # evaluates servera.ts for the linked environment and shows the changes
servera config plan -e staging
servera config apply
```

```ts
import { defineConfig, postgres, redis, service, shared, secret } from "servera/config";

export default defineConfig(({ environment }) => {
  const prod = environment === "production";
  const db = postgres({ backup: { schedule: "0 3 * * *", retentionDays: 30 }, tcpProxy: prod });
  const cache = redis();

  const api = service("api", {
    source: { repo: "acme/shop-api", branch: prod ? "main" : "develop" },
    deploy: { replicas: prod ? 3 : 1, healthcheckPath: "/health", preDeployCommand: "npm run migrate" },
    variables: {
      DATABASE_URL: db.ref("DATABASE_URL"),
      REDIS_URL: cache.ref("REDIS_URL"),
      LOG_LEVEL: shared("LOG_LEVEL"),
      STRIPE_SECRET_KEY: secret("STRIPE_SECRET_KEY"), // read from the CI environment
    },
    domains: prod ? ["api.example.com"] : ["generated"],
  });

  const worker = service("worker", {
    source: { repo: "acme/shop-api", rootDir: "worker" },
    deploy: { startCommand: "node worker.js" },
    variables: { DATABASE_URL: db.ref("DATABASE_URL") },
  });

  return {
    project: "shop",
    sharedVariables: { LOG_LEVEL: prod ? "info" : "debug" },
    services: [db, cache, api, worker],
  };
});
```

| SDK | Meaning |
|---|---|
| `defineConfig(config)` or `defineConfig(({ environment }) => config)` | the default export; the function form gets the environment being planned/applied |
| `service(name, options)` | an app: `source` (`{ repo, branch?, rootDir?, watchPaths?, autoDeploy?, waitForCI? }`, `{ image, autoUpdate?: { days?, startHour, endHour } }` with the hours in UTC, or, for a cron job that only calls a URL, `{ request: { url, method?, headers?, body?, retries?, timeoutSeconds? } }`, with `deploy.cronSchedule`, see [cron jobs](cron-jobs.md#requests)), `build` (`{ builder?: "railpack" \| "dockerfile" \| "static", buildCommand?, dockerfilePath?, staticDir?, spaFallback?, buildServer? }`, see [builds](builds.md)), `deploy`, `networking`, `variables`, `domains`, `volumes`, `tcpProxies` |
| `postgres()`, `mysql()`, `mariadb()`, `redis()`, `mongo()` (optional name and options) | databases from templates; options `deploy`, `backup`, `variables`, `volumes`, `tcpProxy: true`; Postgres also `version` (`"16"`, `"17"`, `"18"`, for a new database) and `extensions` (`["vector", "postgis", "pg_cron"]`, see [databases](databases.md#extensions)); Redis also `version` (`"9"`, `"8"`); MySQL `version` (`"9.7"`, `"8.4"`); `mariadb()` with `version` (`"12.3"`, `"11.8"`, `"11.4"`, `"10.11"`); `mongo()` with `version` (`"9.0"`, `"8.3"`, `"8.0"`, `"7.0"`) |
| `svc.ref("VAR")`, `svc.privateDomain` | references resolved by Servera at deploy time |
| `shared("VAR")` | a shared variable of the environment |
| `secret("NAME")` | the value of `NAME` in the environment of `servera config plan/apply`; fails if unset |

How it runs: the CLI bundles `servera.ts` and the local files it imports with esbuild and runs the
result in an embedded JavaScript engine: no Node.js needed, no file system or network access, at
most 5 seconds. Only local imports and `servera/config` are allowed. Keep `servera-env.d.ts` next
to the file for completion and type checking (`servera config init --types-only` refreshes it).
`servera config pull --format ts -f current.ts` renders the live environment as TypeScript, useful
to compare with your file. [Functions](functions.md) and [buckets](buckets.md) cannot be described in
`servera.ts` yet: `pull` and `init` leave them out, with a comment for each, and `apply` keeps them as
they are. `servera.json` has them.

Everything below about plans, safety rules and CI applies to `servera.ts` too: it compiles to the
same document as `servera.json`.

### A command without a shell

`deploy.startCommand` runs in the image's `/bin/sh`. For an image that has none, give `deploy.startArgs`
instead, a program and its arguments:

```ts
deploy: { startArgs: ["/whoami", "--port", "${{PORT}}", "--name", "two words"] },
```

They run as they are, so `$PORT` would stay that text. `${{PORT}}` is the service's own variable, which
Servera fills in. Each of the two takes the other's place; where a file has both, the command runs. A
[Compose file](compose.md#what-becomes-what) that writes its command as a list sets `startArgs`
([ADR 0132](../adr/0132-a-command-written-as-a-list.md)).

## railway.json / railway.toml (per service, read at build time)

A `railway.json` or `railway.toml` in the service's root directory is read on every build, exactly
as Railway does. Values in the file win over the service settings for that deployment:

```json
{
  "$schema": "https://railway.com/railway.schema.json",
  "build": { "builder": "RAILPACK", "buildCommand": "npm run build" },
  "deploy": {
    "startCommand": "node dist/server.js",
    "preDeployCommand": ["npm run migrate"],
    "healthcheckPath": "/health",
    "healthcheckTimeout": 120,
    "restartPolicyType": "ON_FAILURE",
    "restartPolicyMaxRetries": 5,
    "numReplicas": 2
  }
}
```

| Key | Effect |
|---|---|
| `build.builder` | `RAILPACK` (also `NIXPACKS`), or `DOCKERFILE` (Railway has no static builder; set **Static files** in the service's Settings → Source → Advanced) |
| `build.buildCommand`, `build.dockerfilePath` | as in the service's build settings |
| `deploy.startCommand`, `preDeployCommand` (string or list, joined with `&&`) | as in the deploy settings |
| `deploy.healthcheckPath`, `healthcheckTimeout` | health check (Servera's own `healthcheckCommand` and `liveness` are set in the dashboard or `servera.ts`) |
| `deploy.restartPolicyType` (`ON_FAILURE`, `ALWAYS`, `NEVER`), `restartPolicyMaxRetries` | restart policy |
| `deploy.pageCheck` | `false`: do not open the pages of a new version before it goes live ([the first visitor](first-visitor.md)). Servera's own: Railway ignores it |
| `deploy.numReplicas`, `cronSchedule`, `drainingSeconds`, `overlapSeconds` | replicas, cron service, draining and overlap ([health checks](health-checks.md#switching-to-the-new-deployment)) |

Other keys (for example `multiRegionConfig`, `sleepApplication`) are ignored and listed in the build
log. The build log shows `Using settings from railway.json` and which settings it changed. Settings
that come from the file are not shown as unsaved changes of the service: they belong to the source.

### Cron services

A service with a cron schedule (`deploy.cronSchedule`, Settings → Running, or **+ → Cron Job**, which
sets up a repository, an image, a new function or a request to a URL with its schedule) behaves as on Railway:

- no container runs between runs; each run starts a fresh one and ends when the command exits (at
  most 24 hours);
- a run executes the start command, or, without one, the image's own command (the Dockerfile's
  `CMD`, or what Railpack detected);
- a run gets the service's volumes and variables, on its private network;
- schedules are in UTC;
- a run that comes due while the previous one still runs is skipped (the deployment log says so),
  never started over it.

**Run Now** on the cron job's overview (or `servera cron run`) starts a run outside the schedule with
the same rules; its output is in the deployment's logs. The Overview says when it runs next.

## servera.json

```bash
servera config pull                      # write the linked environment to servera.json
servera config pull --with-variables     # include variable values (may contain secrets)
servera config plan                      # what would change
servera config apply                     # apply, then deploy changed services
servera config apply -f servera.staging.json -e staging --no-deploy
```

The file looks like this:

```json
{
  "project": "shop",
  "environment": "production",
  "sharedVariables": { "LOG_LEVEL": "info" },
  "services": {
    "api": {
      "config": {
        "source": { "type": "repo", "repo": "acme/shop-api", "branch": "main", "autoDeploy": true },
        "deploy": { "replicas": 2, "healthcheckPath": "/health" }
      },
      "variables": { "DATABASE_URL": "${{Postgres.DATABASE_URL}}" },
      "domains": [{ "generated": true }, { "hostname": "api.example.com", "port": 8080 }]
    },
    "Postgres": {
      "template": "postgres",
      "config": { "backup": { "schedule": "0 3 * * *", "retentionDays": 30 } },
      "volumes": ["/var/lib/postgresql"],
      "tcpProxies": [5432]
    }
  }
}
```

- **`config`** is a merge patch of the service settings (`servera variable`/dashboard fields: `source`,
  `build`, `deploy`, `networking`, `backup`); keys you leave out keep their current value.
  An empty value (`""` or `[]`) clears a setting, and changes nothing where none is set.
  A service that gets its repository deploys on every push unless `autoDeploy` is `false`; afterwards
  `autoDeploy` follows the same rule, so what was switched off in the dashboard stays off until the file says
  `true`.
- **`template`** creates a database from a template when the service does not exist yet.
- **`variables`**, **`domains`**, **`tcpProxies`** are created or updated as listed.
- **`volumes`** gives a service without a volume the one listed. A database from a template comes with its
  own, so listing that changes nothing. `apply` neither adds a second volume nor moves one to another
  path: when the file asks for that, `plan` and `apply` say so and change nothing. A
  [shared volume](volumes.md#sharing-a-volume) is listed only with the service it belongs to: the file cannot
  say that others use it too. `pull` names them, in `servera.ts` as a comment, with the command that shares it
  in another environment. `apply` leaves the sharing as it is.

### Keys the CLI does not know

A key that this CLI does not know is refused, in `servera.ts` too, and nothing is changed: it is a typing
mistake, or the file was written for a newer version. The message names the place:

```
servera.json: services.web.variabels is not a key this CLI knows. Did you mean variables? A newer one may know it: run servera upgrade
```

What is inside `config` in `servera.json`, and inside `build`, `deploy`, `networking` and `backup` in
`servera.ts`, is checked by the server when the file is applied.

### Safety rules

- `apply` shows the plan and asks for confirmation (`-y` in CI).
- Nothing is removed unless you pass `--prune`, and even then only variables, domains and TCP
  proxies. **Services and volumes are never deleted by `apply`**; services missing from the file are
  reported as kept.
- `pull` leaves variable values out unless `--with-variables` is given. Prefer references
  (`${{Service.VAR}}`, `${{shared.VAR}}`) in committed files and keep secrets in Servera.
- After applying, changed services are deployed (`--no-deploy` to skip), and the plan says how:
  - **from its source**, when the change asks for another image or a new build: anything in `source`, such
    as its image, repository, branch, request or a function's runtime, and `build` for a service that is
    built. A repository is then built at the newest commit of its branch, and an image is pulled again.
    What is sent with `servera up` is built again from the last upload;
  - **with its current code**, after any other change, such as a variable or the number of replicas: the
    commit, upload or exact image of its last deployment. So are settings that only say when or where Servera
    builds and updates (`autoDeploy`, `waitForCI`, `watchPaths`, `autoUpdate`, `build.buildServer`).

  A newly created service without a source is left for `servera up`.

### The plan as JSON

`servera config plan --json` prints the plan for a script, for example to notice when an environment no
longer matches its file (`actions` is then not empty):

```json
{
  "project": "shop",
  "environment": "production",
  "actions": [{ "service": "api", "kind": "update-config", "detail": "deploy.replicas" }],
  "deploys": [{ "service": "api", "fromSource": false }]
}
```

`deploys` are the services already there that `apply` would deploy, and whether from their source. Both
lists are empty when nothing would change. New keys and new kinds of action may appear in later versions:
let a script pass over what it does not know.

### In CI

```yaml
- run: servera config apply -y -e production
  env:
    SERVERA_URL: https://servera.example.com
    SERVERA_TOKEN: ${{ secrets.SERVERA_TOKEN }}          # servera token create ci --project shop --role member
    STRIPE_SECRET_KEY: ${{ secrets.STRIPE_SECRET_KEY }}  # read by secret("STRIPE_SECRET_KEY")
```
