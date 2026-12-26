# Move from Heroku

There is no importer for Heroku, as there is [for Railway](import-from-railway.md), but the pieces have the same shapes. This
guide says what each becomes, and then moves an app: its code, its config vars, its Postgres data and its domain. Heroku keeps
serving while you set up and try the copy. For the switch itself the app is in maintenance mode, from the last copy of the
data until the DNS record has changed.

## What becomes what

| On Heroku | On Servera |
| --- | --- |
| An app | A project. Its process types are services in it |
| `web:` in the `Procfile` | A service. It uses the line as it is, with `$PORT` |
| `worker:`, `clock:` and others | One more service each, from the same repository, with the line as its **Start command** |
| `release:` | It runs before each new version of the web service starts, as its pre-deploy command |
| Buildpacks | [Railpack](languages.md), which finds the language by itself, or your `Dockerfile` |
| Config vars | [Variables](variables.md); those that several services need are shared variables |
| Heroku Postgres | A [Postgres](databases.md) in the project, with daily backups and point-in-time recovery |
| Heroku Key-Value Store (Redis) | A Redis (Valkey) in the project |
| Heroku Scheduler | [Cron jobs](cron-jobs.md), one service for each |
| Bucketeer and other S3 add-ons | A [bucket](buckets.md), or keep the one you have |
| Dynos (`ps:scale web=2`) | Replicas, under Settings → Scale |
| Review apps | [Pull request previews](previews.md) |
| A staging app in a pipeline | An environment of the same project |
| `heroku run bash` | `servera ssh`, or **Terminal** in the service's ⋯ menu |
| `heroku logs --tail` | `servera logs` |
| Add-ons for logs and metrics | [Logs](logs.md) and [metrics](observability.md) are there |

### What has no equivalent

- **Promoting a build.** A pipeline moves one finished slug from staging to production. Here each environment builds its own
  branch.
- **Data add-ons** that Servera has no database for, such as Kafka. Keep the one you have and its URL, or run an image.
- **Private Spaces and Heroku's compliance certificates.** The servers are yours, and so is that work.
- **Somebody who looks after the machine.** Servera keeps the apps running and [updates itself](upgrading.md) when you say so.
  The server's own updates and its size are up to you.

## Prepare

You need an installation of Servera ([install it](installation.md)), the code in a repository on GitHub, GitLab, Gitea
or Forgejo, and the Heroku CLI. When the code is only on Heroku, `heroku git:clone -a example-app` brings it.

Look at what there is to move:

```bash
heroku ps -a example-app
heroku addons -a example-app
heroku domains -a example-app
```

**Lower the TTL** of your domain's DNS record to 60 or 300 seconds a day ahead, so that the switch is quick.

## Move the app

### The project and its databases

1. **+ → Git Repository**, and choose the repository. Its first deployment has no variables yet, so it may fail.
2. In the project, **+ → Database → PostgreSQL**, and **Redis (Valkey)** when the app uses one. Take the same Postgres version as on
   Heroku or a newer one: `heroku pg:info -a example-app` says which it is.

### The config vars

```bash
heroku config -s -a example-app > ~/heroku.env
```

**Use test keys until the switch.** With the live keys of your mail and payment providers, the copy sends real mail and takes
real payments. A bucket or another database that you keep is the live one, too: give the copy one of its own.

Take out the lines that belong to Heroku: `DATABASE_URL`, `REDIS_URL`, `HEROKU_…`, `PORT`, `PGSSLMODE` and those of add-ons you leave
behind. Then, in the project's **Settings → Variables** (shared, so that the worker gets them too), choose **Edit as Text…**,
paste the rest and add the new databases:

```bash
DATABASE_URL=${{PostgreSQL.DATABASE_URL}}
REDIS_URL=${{redis-valkey.REDIS_URL}}
```

The file quotes values for a shell, so compare one with quotes, backslashes or several lines with
`heroku config:get NAME -a example-app`. Delete `~/heroku.env` afterwards: it holds every secret of the app.

**Turn off SSL for the database.** Heroku's Postgres accepts only encrypted connections, so many apps ask for them
(`ssl: { rejectUnauthorized: false }`, `sslmode=require`, `ssl_require=True`). Servera's is on the app's private network and
answers `The server does not support SSL connections`. Take the setting out, or let a variable decide:

```js
const pool = new Pool({
  connectionString: process.env.DATABASE_URL,
  ssl: process.env.DATABASE_SSL === '1' ? { rejectUnauthorized: false } : false,
})
```

Set `DATABASE_SSL=1` on Heroku before you deploy that there. The same goes for Redis: its address begins with `redis://` here,
and with `rediss://` on Heroku.

### The Procfile

Take this one:

```text
web: gunicorn shop.wsgi --bind 0.0.0.0:$PORT
worker: celery -A shop worker
release: python manage.py migrate
```

- **`web`** needs nothing when its command is part of your app or its packages, as here. Look only that it listens on
  `0.0.0.0` and `$PORT`. Commands that Heroku's buildpack brings do not exist here: for PHP (`heroku-php-apache2`,
  `heroku-php-nginx`) set Settings → Running → **Start command** to `/start-container.sh`. When the line names a folder,
  as in `heroku-php-apache2 public/`, add the variable `RAILPACK_PHP_ROOT_DIR=/app/public`; Laravel and Symfony do not need it.
  For Go, where the line names the binary, the command is `./out`, for the worker too: `RAILPACK_GO_BIN` of each service says
  which folder in `cmd/` it is built from. A `Dockerfile` at the root comes first, though, and then the `Procfile` is not read. If yours is
  only for development, set Settings → Source → Advanced → **Builder** to **Railpack**.
- **`release`** needs nothing either: it runs before each new version of the web service starts. As on Heroku, the version
  does not start when it fails. Its output is under **Pre-Deploy** in the log. If you gave the web service a
  **Start command**, or a `Dockerfile` builds it, the line is not run: put its command into Settings → Running →
  **Pre-deploy command** ([more](languages.md#a-release-line-in-the-procfile)).
- **`worker`** becomes a service of its own: **+ → Empty Service**, then in its Settings **Use a Repository…** with the same
  repository, and `celery -A shop worker` as the **Start command**. Press **Deploy** only after that. **+ → Git Repository**
  deploys at once, and without a start command the service would run `web` and get a public address.
- **`clock`**, or another process that starts work by itself, is made the same way, but deployed only at the
  [switch](#switch). Before that, both sides would do the work. Turn off **Deploy on push** (Settings → Source) for it until
  then, as a push would start it.

A worker has 10 seconds to end when a new version takes over, and 30 on Heroku. Settings → Running → Advanced → **Draining**
sets it.

### Scheduled jobs

Write down the jobs of Heroku Scheduler, with their commands and times: `heroku addons:open scheduler -a example-app` shows
them. Do not make them here yet, or both sides do the work. That is the [last step of the switch](#switch).

### A copy of the data

Get the address of Heroku's database:

```bash
heroku pg:credentials:url DATABASE -a example-app
```

On the Advanced tier the commands begin with `data:pg`: `heroku data:pg:credentials:url DATABASE -a example-app`, and
`heroku data:pg:info DATABASE -a example-app` for its version.

In Servera, open the Postgres, then **Backups → ⋯ → Import Data…**, and paste the address that begins with `postgres://`.
Servera takes a safety backup of what is there, copies everything in one transaction, and counts the rows of each table on
both sides. When something fails, nothing has changed. On a very large or slow database the count can be skipped. Heroku's database is only read.
What Heroku itself keeps in it, the schema `_heroku` and its own roles, stays there.

This needs a database that can be reached from outside, so it does not work for one in a Private Space.

**Redis**: when it only holds a cache, sessions or a queue, let it start empty. **Import Data…** cannot copy from Heroku's, which
accepts only encrypted connections, so data you have to keep needs another tool.

### Try it

Deploy, and open the app at its generated address. Its Postgres is a copy, and with [test keys](#the-config-vars) and a
bucket of its own you can click through everything.

## Switch

1. **Add the domain** to the web service under Settings → Networking. **Set Up** beside it says which DNS record it needs.
   Do not change the record yet.
2. **Stop writing on Heroku**, so that nothing is lost between the copy and the switch. Visitors see Heroku's maintenance page
   from now on, while the workers go on:

   ```bash
   heroku ps -a example-app
   heroku maintenance:on -a example-app
   ```

   Note the numbers that `heroku ps` lists, for [the way back](#the-way-back). Stop what makes new jobs: those of the
   Scheduler, and a `clock` with `heroku ps:scale clock=0 -a example-app`. Wait until the queue is empty, as the new Redis does
   not get the jobs that are still in it. Then stop the worker, and every other process but `web`:

   ```bash
   heroku ps:scale worker=0 -a example-app
   ```

3. **Import the data once more.** Push nothing until the next step, as a push starts stopped services. Stop the worker on Servera first (**Stop…** in the ⋯ menu of its Overview), and empty Redis:
   jobs from your tries would run on the real data. `servera connect` with the name of the Redis opens its console, and
   `FLUSHALL` empties it. Then import as above, which replaces the copy you tried things on.
4. **Put the live keys in** where you used test keys. Then deploy the web app, the worker and a `clock` in any case: with
   **Deploy**, with **Redeploy** in the ⋯ menu when nothing has changed, or with the **Start** button of one that is stopped,
   such as the worker. The pre-deploy command runs on the new copy, and the
   apps connect to it anew.
5. **Change the DNS record.** Open the domain once with `https://`: the first visit requests the certificate.
6. **Make the scheduled jobs.** Each is a service like the worker: from an empty one, with the same repository, the job's
   command as its **Start command** and a **Cron schedule** (Settings → Running → Advanced). "Daily at 3:00" is `0 3 * * *`,
   "every 10 minutes" is `*/10 * * * *`, and the times are UTC on both sides. Then press **Deploy**.

### The way back

1. On Servera, stop the worker, a `clock` and each scheduled job (**Stop…** in the ⋯ menu of its Overview), or both
   sides do the work. Turn off **Deploy on push** (Settings → Source) for each, or the next push starts them again.
2. Put the old DNS record back.
3. Start Heroku again, with the numbers you noted for each process, and turn the jobs of the Scheduler on again:

   ```bash
   heroku ps:scale worker=1 -a example-app
   heroku maintenance:off -a example-app
   ```

What was written on Servera meanwhile is not on Heroku, so decide soon. Delete the Heroku app when you are sure, and take
a last backup before: `heroku pg:backups:capture -a example-app` and `heroku pg:backups:download -a example-app`.
The Advanced tier has no `pg:backups`: take it with `pg_dump` and the database's address.

## Good to know

- **The disk.** As on a dyno, files that the app writes are gone with the next version. Here a [volume](volumes.md) keeps them.
- **No daily restart.** Heroku restarts each dyno once a day. Here a container runs until the next deployment, so a slow
  memory leak shows after days. The service's **Memory** on its Overview tells.
- **`HEROKU_…` variables** such as `HEROKU_SLUG_COMMIT` do not exist. [What Servera provides](variables.md#what-servera-provides)
  lists its own.
- **The language version** comes from the same files (`.python-version`, `engines.node`, the `Gemfile`). Where there is none, the
  default can differ from Heroku's: [pin it](languages.md#rules-for-every-app).
