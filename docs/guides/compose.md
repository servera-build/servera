# Compose files

Most self-hosted apps publish a `docker-compose.yml`, and many apps people move to Servera have one
of their own. Import it and each Compose service becomes a Servera service: its own deployments,
logs, domain, scaling and backups. Official database images become managed databases. Nothing runs
`docker compose`, and the services are ordinary services afterwards
([ADR 0038](../adr/0038-docker-compose-import.md)).

## Start an import

- **Dashboard:** **+ → Compose File**, or paste the whole file into the field of **+**, or drop it on
  the window. From the Projects page it makes a new project; in a project it is added to that one. A
  file that comes over whole is imported at once, or after **Look It Over First**; one that needs a
  value only you have, or something Servera does not carry over, opens the preview.
- **CLI:** `servera compose import docker-compose.yml` (below).
- **MCP:** the `import-compose` tool, with `dryRun` to see the plan first.

Paste the file, choose it, drop it anywhere on the page, or paste only a link to it: it is fetched.
A GitHub page link (`https://github.com/owner/repo/blob/main/compose.yaml`) is read as its raw file.
Files are at most 256 KiB, and one that becomes far larger once its aliases, `extends`, variables
and port ranges are written out is refused. All port ranges together may name 65,536 ports, a range
counted once for each service and protocol that has it: shorten the ranges of a media server to what
it needs. Once the file can be read, the map of what it becomes stands beside it; on a phone, **File**
and **Map** switch between them.

## Before you import

Nothing is created until you press **Import**. The map follows the file while you edit it: the same
cards in the same places as after the import, and a line from each service to the services it
reaches.

- **Each card** says what the service becomes: the image it runs, or a managed database and its
  version. In amber it says what needs you: a build waits for its repository, an image was not
  found, a file or a port stays behind. A globe marks a service that gets a **domain**, a plug one
  that gets a **TCP proxy**.
- **Press a card** to see what will be set for it, and to decide two things: whether a database is
  a managed one or a plain container, and how the service is reached from outside.
- **Variables** the file leaves to a `.env` (`${DB_PASSWORD}`) stand under the file. A secret that
  only the file's own services share, such as a new database's password, is generated for you; you
  can type your own. A value only you have is **Required**; **Generate** fills a secret one with a
  random text. Those with a default are behind **Change N Defaults**.
- **A problem in the file** is marked on its line and said under the file; press the sentence to go
  there.
- **The project's name** stands beside the button; change it there.

## What becomes what

| Compose | Servera |
|---|---|
| `image` | an image service |
| `build` | a service without a source: connect it to its repository afterwards (the root directory is the build context) |
| an official `postgres`, `mysql`, `mariadb`, `redis`/`valkey` or `mongo` image (also `postgis/postgis`, `pgvector/pgvector`, `timescale/timescaledb`) | a managed database of the newest version offered of the same major, or of the nearest newer major; without a version in the tag, the newest of all |
| an S3 server (`minio/minio`, `quay.io/minio/minio`, `bitnami/minio`, `pgsty/silo`, `rustfs/rustfs`) the other services use as one bucket | a [bucket](buckets.md#from-a-compose-file); a `minio/mc` service that creates the bucket is left out |
| `environment` | variables |
| `ports` | the first published HTTP port gets a generated domain; a database or other TCP port is offered a TCP proxy |
| `ports` bound to `127.0.0.1` or a private address | the service's port, reached inside the project only |
| `expose`, or the image's own exposed port | the service's port; without `ports` it is reached inside the project only |
| named and anonymous `volumes` | volumes at the same paths; a named one that several services mount is [one shared volume](#shared-volumes) |
| a bind-mounted directory | a volume at the same path, starting empty |
| `command`, `entrypoint` | the start command (`command` runs with the image's own entrypoint, read from its registry, unless `entrypoint: []` takes that away); written as lists, they run without a shell, see below |
| a `healthcheck` that calls `http://localhost…/path` | the health check path |
| `deploy.replicas`, `deploy.resources.limits`, `cpus`, `mem_limit` | replicas, CPU and memory limits |
| `restart`, `stop_grace_period` | restart policy, drain time |
| `extends` of a service in the same file | the service with what it extends |
| services behind a `profile`, and files in `include` | left out; the page says so |
| `${SERVERA_PUBLIC_DOMAIN}`, `${SERVERA_PRIVATE_DOMAIN}` | the service's own domain and private name (`${{SERVERA_PUBLIC_DOMAIN}}`), never asked for |
| a service's `x-servera: { name: … }` | the name its card shows |
| a Postgres `command` of `-c name=value` options | the managed database's start options |

**Managed databases.** A Compose database becomes a template database, with daily backups,
point-in-time recovery, the database browser, upgrades and high availability. Its credentials come
from the file (`POSTGRES_USER`, `POSTGRES_PASSWORD`, `POSTGRES_DB`, `MYSQL_*` and `MARIADB_*`,
`MONGO_INITDB_ROOT_*`), so the apps that use them keep working. A Postgres database is named after
its user unless the file names one, as the official image does. A database that let clients in
without a password (`POSTGRES_HOST_AUTH_METHOD=trust`, a Redis without `requirepass`, a MongoDB
without a root user) gets one. The other services' connection URLs are given it
(`redis://default:${{cache.REDIS_PASSWORD}}@cache:6379`). Turn **Managed Database** off to keep the
file's image as a plain container instead.

**Connections keep working.** A service keeps its Compose name as its name on the private network,
so `db:5432` still resolves. Where Servera has to choose another name (`my_app` is `my-app`, or `db`
is taken in the project and becomes `db-2`), the other services' variables are changed to it. A
password another service copied becomes a reference to the database's own variable
(`${{db.POSTGRES_PASSWORD}}`), so changing it later changes it everywhere.

**A command written as a list**, such as `command: ["--port", "8080"]`, runs as Docker runs it: without a
shell, so the image need not have one ([ADR 0132](../adr/0132-a-command-written-as-a-list.md)). Where
`command` or `entrypoint` is text, the service gets a start command, which runs in the image's `/bin/sh`: write
a list for an image that has none.

- **There is no `$PORT` in a list,** nor any other variable of the container: only a shell reads those.
  Write `$${{PORT}}`, and Servera puts the service's own variable there when it deploys. A name the service
  does not have fails the deployment, which says which one it is; `SERVERA_PUBLIC_DOMAIN` is there once the
  service has a domain. For another service's value, give this one a variable that refers to it, and write
  that name.
- **To have a shell all the same,** start it in the list: `["sh", "-c", "exec app --port $$PORT"]`.
- **Settings → Running** shows the list on one line. Once you change that line, it is a start command like
  any other and runs in a shell.

**What stays behind** is listed on the service: mounted files (put them in the image, or their
contents in a variable), the server's own directories (`/sys`, `/var/run`), the Docker socket,
`network_mode`, `privileged`, `cap_add`, devices and GPUs, `secrets` and `configs`, `env_file`,
`label_file`, `pre_start`, healthcheck commands, routing labels, a database's own `command`, an empty
`entrypoint` with no `command` beside it (the image's own still runs: write the command too), and an
`x-servera` key this Servera does not know, as in a file written for a newer one (one at the top of
the file is listed below the file). An import is the one file you give: no other file is opened. A
service that `extends` one of another file, itself or through another service here, keeps what this
file says of it; one that has its image only there cannot be imported until you put that service into
this file. `/etc/localtime` and
`/etc/timezone` are not needed: set `TZ` to give a service a time zone. Every service joins the
project's one private network. `user`, `working_dir` and `shm_size` are carried, as the service's
**User**, **Working directory** and **Shared memory** settings; a `user` that is not a name or ID
with an optional `:group`, or a relative `working_dir`, is listed instead.

Every image is looked up in its registry while the preview is drawn. One the registry does not
have, or has only behind a login, is flagged on its service before anything is created: its
deployment would fail. For a private image, add its registry under
[Settings → Sources](images.md#private-registries).

<a id="shared-volumes"></a>
**Shared volumes.** A named volume that several services mount, such as the uploads of a `web` and its
`worker`, becomes one [shared volume](volumes.md#sharing-a-volume), at each service's own path. It belongs
to the first service, by name, that mounts it without `:ro`, and is backed up with that one.

- **`:ro` is not kept.** Every service that uses a shared volume can write to it; the preview says so.
- **A database or an S3 server shares nothing.** A backup container beside a database does not see its files:
  a managed database has [backups](backups.md) of its own.
- **Some services get a volume of their own instead,** and say that theirs is not shared: one that mounts only
  a folder of the volume (`subpath`), mounts it a second time, or has it inside or around another of its volumes.
- **A folder of the server** (`./uploads:/data`) is not shared: each service gets a volume of its own, which
  starts empty. Give it a name under `volumes:` to share it.

**S3 servers.** MinIO and the like become a Servera bucket when the services that use them name one
bucket (`AWS_S3_BUCKET_NAME`, `S3_BUCKET`…): those services get the bucket's endpoint, key, name
and region in place of the file's, each rewrite shown in the preview. With two bucket names, or
none (an app that creates its own buckets), it stays a container and the preview says why. Turn
**Servera Bucket** off to keep the file's image ([ADR 0080](../adr/0080-s3-servers-in-compose-files-become-buckets.md)).

An imported database starts empty. To bring data along, import it from the running one (its Backups → ⋯ → **Import Data…**), or
import the project from Railway with its data ([guide](import-from-railway.md)).

## From the CLI

```bash
servera compose import docker-compose.yml --dry-run          # the plan only
servera compose import docker-compose.yml --generate         # random values for secret variables
servera compose import https://github.com/owner/repo/blob/main/compose.yaml \
  --set APP_SECRET=… --plain redis --public db=tcp -p shop
cat compose.yaml | servera compose import -                  # from stdin
```

`--plain` keeps a database a plain container, `--public SERVICE=domain|tcp|private` sets how a
service is reached, and `--json` prints the plan or the created services.
