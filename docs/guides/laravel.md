# Deploy Laravel with MySQL, a queue and the scheduler

This guide puts a Laravel app online with MySQL, Redis, a queue worker, the scheduler and a bucket for files. The app,
the worker and the scheduler are three services from **one repository**, each with its own start command.

You need an installation of Servera ([install it](installation.md)) and the app in a repository on GitHub, GitLab,
Gitea or Forgejo, with `composer.lock` and `package-lock.json` committed.

## Prepare the app

Servera builds it with [Railpack](languages.md#php-and-laravel), without a Dockerfile: PHP with FrankenPHP, the Composer
packages, and `npm run build` for the front end.

**The PHP version** comes from `composer.json`, and it has to fit `composer.lock`. A new Laravel project asks for
`^8.3` there, and Railpack then takes PHP 8.3. When you installed the packages with a newer PHP, some of them need
that one, and the build ends with `requires php >=8.4.1`. Ask for the version you work with:

```bash
composer require "php:^8.4"
```

**PHP extensions**: those for Laravel are there. The one for MySQL is added when `DB_CONNECTION` is `mysql`, and the
one for Redis when `REDIS_URL` is set. Name others in `composer.json`, such as `composer require ext-gd`, or in the
variable `RAILPACK_PHP_EXTENSIONS` ([below](#variables)).

**Trust the proxy.** Servera ends HTTPS before your app. Without this, Laravel makes `http://` links, and every visitor
has the same address. In `bootstrap/app.php`:

```php
use Illuminate\Http\Request; // at the top, if it is not there yet

->withMiddleware(function (Middleware $middleware): void {
    $middleware->trustProxies(
        at: '*',
        headers: Request::HEADER_X_FORWARDED_FOR | Request::HEADER_X_FORWARDED_HOST | Request::HEADER_X_FORWARDED_PROTO,
    );
})
```

`*` is right here: the app has no other way in from the internet. The three headers are
[those Servera sets](domains.md#what-your-app-learns-about-a-visitor).

**For files in a bucket**, add Laravel's S3 driver:

```bash
composer require league/flysystem-aws-s3-v3 "^3.0"
```

## Create the project and its services

1. **+ → Git Repository**, and choose the repository. The first deployment has no `APP_KEY` and no database yet, so it
   may fail.
2. In the project, **+ → Database → MySQL**, and again for **Redis (Valkey)**.
3. **+ → Bucket**. It is called `Bucket` at first: name it `Uploads` in its Settings, as the variables below do.
4. In the app's Settings, name the service `web`.

## Variables

All three services need the same values, so make them [shared variables](variables.md): the project's **Settings →
Variables**. **Edit as Text…** takes the whole list at once:

```bash
APP_KEY=base64:…
APP_URL=https://shop.example.com

DB_CONNECTION=mysql
DB_URL=${{MySQL.MYSQL_URL}}

REDIS_URL=${{redis-valkey.REDIS_URL}}
QUEUE_CONNECTION=redis
CACHE_STORE=redis
SESSION_DRIVER=redis

FILESYSTEM_DISK=s3
AWS_BUCKET=${{Uploads.BUCKET}}
AWS_ACCESS_KEY_ID=${{Uploads.ACCESS_KEY_ID}}
AWS_SECRET_ACCESS_KEY=${{Uploads.SECRET_ACCESS_KEY}}
AWS_DEFAULT_REGION=${{Uploads.REGION}}
AWS_ENDPOINT=${{Uploads.ENDPOINT}}
AWS_USE_PATH_STYLE_ENDPOINT=true

RAILPACK_SKIP_MIGRATIONS=true
RAILPACK_PHP_EXTENSIONS=pcntl
```

- **`APP_KEY`** comes from `php artisan key:generate --show` on your computer. **Seal** it afterwards (its ⋯ menu), so that
  the dashboard and the CLI no longer show it ([sealed variables](variables.md#sealed-variables)). Keep a copy: without it,
  encrypted data and sessions are lost. A [pull request preview](#pull-request-previews)
  does not get a sealed value.
- **`RAILPACK_SKIP_MIGRATIONS`** stops Railpack from running the migrations each time a container starts. The pre-deploy
  command below runs them once for each version.
- **`RAILPACK_PHP_EXTENSIONS=pcntl`** lets the queue worker finish its job when a new version takes over. Without `pcntl` PHP
  ends at once, in the middle of the job. More extensions go into the same line, with commas.
- **`MYSQL_URL`** is the address of MySQL's `root` account. To give the app [one of its own](#a-mysql-account-of-its-own), do
  that before the first deployment with these variables.
- **The cache is emptied** each time `web` starts, as Railpack runs `php artisan optimize:clear` then. Sessions and queued jobs
  stay.
- `APP_ENV=production`, `APP_DEBUG=false` and `LOG_CHANNEL=stderr` are set already. The last one brings Laravel's log into
  the service's **Logs**.

The first deployment with them comes with [the app](#the-app). Shared variables reach the databases too, so these show a change
that waits as well. They need none of it: press **Deploy** on the pages of your own services, or untick the databases in
[**Review**](changes.md#review).

**A changed variable needs a deployment, not a restart**: the build puts the configuration in a cache, and the worker and
the scheduler read it from there. **Deploy** builds again and is enough.

### A MySQL account of its own

`servera connect MySQL` opens the database's console. This account reaches the app's database and nothing else. Write a long
password of letters and digits in place of the dots, as other characters need encoding in an address:

```sql
CREATE USER 'shop'@'%' IDENTIFIED BY '…';
GRANT ALL PRIVILEGES ON app.* TO 'shop'@'%';
```

Add the same password as a shared variable, `SHOP_DB_PASSWORD`, **Seal** it, and put this in place of `DB_URL` above:

```bash
DB_URL=mysql://shop:${{shared.SHOP_DB_PASSWORD}}@${{MySQL.SERVERA_PRIVATE_DOMAIN}}:3306/app
```

## The app

In the settings of `web`:

| Setting | Value |
| --- | --- |
| Running → **Pre-deploy command** | `php artisan migrate --force` |
| Running → **Health check** | the HTTP path `/up`, which Laravel brings |

Leave the start command empty. Press **Deploy**. When a migration fails, the new version does not start, and the old one
keeps serving. If `web` is live and has no address, press **Generate Domain** on its Overview.

## The queue worker

Begin with an empty service here. **+ → Git Repository** deploys at once, before there is a start command: the site would
start a second time and get a public address of its own.

1. In the same project, press **+ → Empty Service**. In its Settings, name it `worker`.
2. Under **Source**, press **Use a Repository…** and choose the same repository. Nothing is deployed yet.
3. Set what follows, and press **Deploy**.

| Setting | Value |
| --- | --- |
| Running → **Start command** | `php artisan queue:work --tries 3` |
| Running → Advanced → **Restart policy** | **Always**, so that it starts again however it ended |
| Running → Advanced → **Draining** | `60`, the seconds a job has to finish when a new version takes over |
| Running → Advanced → **Overlap** | `0`, so that the old worker takes no more jobs once the new one is up |

- **Do not leave the restart policy at On failure.** A queue worker ends by itself now and then: with `--max-time` or
  `--max-jobs`, which many examples have, it ends without an error, and **On failure** does not start it again. The service
  then says **It ended without an error, so it was not started again**, and jobs wait. After an error, **On failure** starts it again 10 times at most.
- `queue:restart` is not needed after a deployment, as each one starts a new worker with the new code.
- A push deploys all three services side by side, and none waits for the other. For a moment a new worker can meet the old
  tables, so add columns in one version and use them in the next.
- When the worker uses more than 128 MB, it ends and is started again. `--memory` changes the limit.

## The scheduler

Make a third service the same way, from an empty one, name it `scheduler`, and set this before its first **Deploy**:

| Setting | Value |
| --- | --- |
| Running → **Start command** | `php artisan schedule:run` |
| Running → Advanced → **Cron schedule** | `* * * * *` |

It starts each minute, runs what is due in `routes/console.php` and ends. Its Overview lists the
[runs](cron-jobs.md#runs) with what they printed. While a run is still going, the next ones are skipped, so give long
work to the queue.

Does the app have tasks with `runInBackground()`, or ones that run more often than each minute? The first are cut off when
the run ends, and the second keep a run going into the next one, which is then skipped. Leave the cron schedule empty for
such an app: set the start command to `php artisan schedule:work`, the restart policy to **Always** and **Overlap** to `0`, as for the
worker. During a deployment the old and the new one still both run for a moment, so give tasks that must not run twice
`onOneServer()`, which works with the Redis cache above.

## Files

What the app writes to its own disk is gone with the next version. With the variables above, `Storage::put()` writes to
the bucket, and `web` and `worker` see the same files. Buckets are private: give people a link that ends by itself.

```php
Storage::temporaryUrl('invoices/42.pdf', now()->addMinutes(5));
```

Such a link needs `Uploads.ENDPOINT`. The bucket's private address opens only for your services
([buckets](buckets.md#inside-the-private-network)).

A [volume](volumes.md) works too, mounted at `/app/storage/app` in `web` and
[shared](volumes.md#sharing-a-volume) with `worker`, with `FILESYSTEM_DISK=local`. But then both are away for a
moment at each of their deployments, and run one replica each.

## Pull request previews

A [preview](previews.md) copies an environment without its sealed values and without the accounts of its database. Let
previews copy a `staging` environment that has an `APP_KEY` for tests, not sealed, and `DB_URL=${{MySQL.MYSQL_URL}}`.

## Your own domain

Add it to `web` under **Settings → Networking** ([domains](domains.md)), set `APP_URL` to it, and deploy. Until then, the
address that `web` was given belongs in `APP_URL`, or links in mails lead nowhere.

## When something is wrong

| You see | Usually |
| --- | --- |
| The build failed, with `requires php >=8.4.1` | The PHP version in `composer.json` is older than the lock file needs ([above](#prepare-the-app)). |
| `could not find driver` | `DB_CONNECTION` is missing. It adds the extension while the app is built, so deploy after setting it. |
| `No application encryption key has been specified` | `APP_KEY` is missing, or it was added and not deployed. |
| Links and assets with `http://` | `trustProxies` is missing, or `APP_URL` begins with `http://`. |
| Jobs wait and nothing runs them | `worker` has ended, or `QUEUE_CONNECTION` is not `redis` in both services. |

[When a deploy does not go live](troubleshooting.md) has the rest.
