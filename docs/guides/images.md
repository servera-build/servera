# Images

A service that runs a Docker image (an app such as `ghcr.io/acme/api:latest`, or a database such as
`mysql:9.7`) names it by a tag, and a tag moves: its publisher points it at each new release. Servera
makes sure every service runs one exact image until you choose another, and tells you when a newer
one is out ([ADR 0029](../adr/0029-pinned-images-and-version-catalog.md)).

## One exact image per deployment

When a deployment of an image starts, the server pulls the tag and Servera records the image's
digest: the deployment log says `Using image mysql:9.7, now sha256:b0007ee20ed1`, and the service's
image setting says which digest it runs. Everything of that deployment runs exactly that image:
its replicas on every server, restarts, a move to another server, its cron runs and pre-deploy
command, test restores.

When a new deployment takes the newest image of the tag:

| Deployment | App | Database |
| --- | --- | --- |
| Deploy (a person, the CLI, an agent, a push) | the newest | the one it runs |
| An earlier deployment, redeployed or put back | that deployment's image | that deployment's image |
| **Update** (below) | the newest | the newest, checked first |

A database never changes release because a variable changed or a server was added: only an update,
or a new version you choose, moves it. An image whose tag already names a digest
(`mysql:9.7@sha256:…`) runs that digest.

## Updates

Every six hours Servera asks each registry what the tags in use point to now: one request per tag,
that counts against no pull limit (signed in with the workspace's credentials for a private
registry). A tag that moved shows up:

- in the service's **Settings → Source** (a database's **Settings**), under its image:
  **Newer image**, 9.7.4 → 9.7.5, with **Update**;
- for a **database**, also in amber on its card and its Overview (**A newer image is available**), as it
  usually carries security fixes.

**Update** deploys the newest image. A database restarts on it after the checks of the
[databases guide](databases.md) (an image that cannot open the data is refused with the database left
running; MySQL and MariaDB are backed up first, and MongoDB when its release series changes). If the
image's tag in Settings names a digest, Update moves it to the new one.

### Update automatically

Turn on **Update automatically** (under the image, or in a database's **Settings**) to have
a newer image taken by itself inside the **Update window** under it: the days and hours you pick, in
UTC (the dialog says when that is where you are). A window whose end is before its start runs past
midnight ([ADR 0053](../adr/0053-automatic-image-updates.md)).

- Within a few minutes of the window opening, a service with a known newer image is deployed on it,
  as **Update** would; a database goes through the same checks first.
- Each newer image is tried once. A deployment of it that fails, or a database check that refuses it,
  is not retried; the service keeps its image, and the failed deployment is reported as any other.
  The next image of the tag is tried in its turn.
- An image pinned to a digest in the settings is left alone.
- The window applies when saved, without a deploy. The deployment says it was an automatic update.

Without a window, nothing is updated by itself: you choose when a service restarts on a new image.

The release versions come from the image itself (`PG_VERSION`, `MYSQL_VERSION`, `VALKEY_VERSION`,
`MONGO_VERSION`, or the `org.opencontainers.image.version` label); an image that says none is shown
by its digest.

## Private registries

An image on a private registry is pulled with credentials the workspace keeps under **Settings →
Sources** ([ADR 0050](../adr/0050-private-registries.md)): **Add Source**, then the registry. Add one
set per registry, or per namespace in it; an image uses the set whose registry its name starts with,
the longest first.

| Registry | Registry to enter | Username | Password |
|---|---|---|---|
| GitHub Container Registry | `ghcr.io`, or `ghcr.io/<owner>` | your GitHub username | a personal access token (classic) with `read:packages` |
| Docker Hub | `docker.io`, or `docker.io/<namespace>` | your Docker Hub username | a personal access token with read-only access |
| GitLab | `registry.gitlab.com/<group>` | the deploy token's username | a deploy token with `read_registry` |
| Your own | `registry.example.com[:port][/namespace]` | its user | its password |

Saving signs in to the registry first and says why when it refuses. A registry that only your
servers can reach (on a private network) cannot be checked from the control plane: use **Save
Anyway**. The service's Source setting says which credentials its image is pulled with. The token
is stored encrypted and never shown again; to change it, use **Change Credentials…** in the line's ⋯
menu and enter a new one. Members see which registries are set up; owners and admins change them.

A pull the registry refuses fails the deployment with what to do: add credentials (the image is
private, or the name is wrong), or check the saved ones (the token was revoked or cannot read the
image). Running containers keep running when credentials are removed or stop working; the next
deploy, or a move to another server, needs them.

The same credentials let the [update check](#updates) see a private image's new releases, and a
Compose file's private images be read on import. Builds do not use them yet: a Dockerfile whose
`FROM` is a private image cannot be built. Registries with tokens that expire within hours (AWS
ECR) are not supported.

Through the API: `GET`, `POST /api/v1/workspaces/{id}/registries`, `PATCH` and `DELETE
…/registries/{registryID}` (see the API reference).

## How it runs

A service runs its image's own command, as its image's user, in its image's working directory, with
Docker's 64 MB of shared memory. Settings → Running changes each, the last three under **Advanced**:

- **Start command** replaces the command, run with `sh -c`.
- **User** runs it as another user: a name or UID, with an optional `:group` (`1000:1000`,
  `node`). Files it writes to a volume belong to that user.
- **Working directory** is where the command starts, an absolute path.
- **Shared memory** sizes `/dev/shm`, in MB. Headless browsers (Chromium, Playwright, Puppeteer)
  need more than the default for large pages; 1024 is a common choice. It counts against the
  service's memory limit.

The pre-deploy command and cron runs use the same settings. On a database, whatever chooses what runs
on its data (its image or source, its commands, its user, its working directory, its schedule) takes a
project admin, in its settings and through **Sync** alike.

## What to know

- **A name, not an ID:** an image source is a name such as `nginx:1.29`, with a digest if you like
  (`nginx@sha256:…`). An image's ID (`sha256:…`, or the digits `docker images` prints) is refused, and
  so is an image Servera built for another service: deploy that service's source instead.
- **A deleted image:** a registry that deletes an old image makes its digest impossible to pull. A
  move to a server that does not have it then fails with that error, instead of quietly running
  another version: **Update** moves the service to the tag's current image.
- **Images in no registry** (built on the server, or loaded from an offline bundle with
  `install.sh --images`) run as the server has them: when the pull fails and the image is there,
  the deployment uses it and says so in its log.
- **Older agents** (before this release) deploy the tag as before, without a digest, until their
  server is upgraded.
