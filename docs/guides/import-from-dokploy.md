# Move from Dokploy

Servera can recreate a [Dokploy](https://dokploy.com) project from Dokploy's API: its environments,
applications, databases, Compose files, variables and domains. The import **only reads** from Dokploy: your apps
keep running there, and nothing on it changes until you [switch](#switch). Dokploy's API gives out every
secret of the project, so only an administrator of the Servera installation can start the move.

Databases and volumes start empty here. One command, run on Dokploy's server, brings their data and stops the
apps there, and Servera then points the domains here.

## What you need

- **The address you open Dokploy at**, over HTTPS. Plain `http://` works only for an address on a private
  network, as the answers carry the project's secrets. If you open Dokploy at `http://<ip>:3000`,
  [give it a domain first](#give-dokploy-a-domain-with-https).
- **An API key**, from your profile in Dokploy. Make one for the move, and delete it there
  once you have switched: Servera does not keep it, and asks for it again then ([ADR 0121](../adr/0121-moving-from-dokploy.md)).
- If your repositories are private: the [GitHub App](github.md) installed on their owner, or your
  [Git server](git-servers.md) connected.

### Give Dokploy a domain with HTTPS

1. At your DNS provider, add an A record for a name such as `dokploy.example.com` that points to the IP address of
   Dokploy's server. Ports 80 and 443 have to be open there.
2. In Dokploy, open **Settings → Web Server**.
3. Under **Server Domain**, enter the name and your email, turn **HTTPS** on, choose **Let's Encrypt** as the
   certificate provider, and save.
4. Once Dokploy opens at `https://dokploy.example.com`, enter that in Servera.

## Steps

**+ → Move from Dokploy** (the page `/import/dokploy`) asks one thing at a time:

1. **The address and the key.**
2. **The projects.** Tick one, several or all; each becomes a project of its own here. A key that sees only one
   goes straight on.
3. **What Comes Over**: the environments, services, databases and domains of each project, all of them ticked.
   Untick what should stay behind. A project of which nothing is ticked is not made. A line in amber is something to see to yourself, and **To Look At** names what
   has no service here at all.

**Import** makes the projects, one after the other, and deploys them. If one fails, those before it stay, and
pressing Import again goes on with the rest. **Import Without Deploying**, under **⋯**, only makes them,
which is the better choice when an app must not start on an empty database: [copy the data](#copy-the-data) then,
and deploy.

### After the import

**Moving from Dokploy**, at the top left of the project's map, shows how far it is until you finish:

1. **Check** each service on its generated address.
2. **[Switch](#switch)**: the data and the domains come over.
3. **Finish…**, in the panel, once everything works. It takes the steps off the map. Dokploy keeps the
   project until you delete it there.

### Switch

**Switch…** shows what will happen, with every DNS record it changes, and asks for a key of Dokploy that can
deploy. Then ([ADR 0125](../adr/0125-switching-from-dokploy.md)):

1. You get **one command**. Run it on the server that Dokploy runs on, as root or with `sudo`, within the
   hour. Nothing stops before you do. If you lose it, **New Command…** makes another, and the first stops working.
2. The apps stop on Dokploy, their databases stay up, and all the data is sent here. Leave the command open: it
   ends with the switch, and until then it can start the apps again if the switch fails.
3. Servera points the domains here. This needs [Cloudflare connected](domains.md) in Settings; for domains
   elsewhere it shows the records to change yourself.
4. It waits for the certificates and turns Cloudflare's proxy back on where it was.

The site is down from step 2 until its domain points here: as long as the copy takes, and about a minute.
Turn **Pause the apps on Dokploy** off to go without downtime; what is written there meanwhile is then left behind.
It starts off when a domain has to be changed by hand, as the site would be down until you did.

- **What cannot work is refused before anything stops**, by the dialog or by the command:
  - *A database that is newer than the one here.* Press **Cancel**, give it a newer version here
    ([PostgreSQL](databases.md#rebuilds-another-image-major-or-sorting), [Redis](databases.md#redis-valkey-or-redis-itself), [MySQL and MariaDB](databases.md#mysql-and-mariadb-versions)), and switch again.
  - *A database that does not run there, or a volume without a folder there.* Start it on Dokploy, or delete it here.
  - *An app with the Swarm mode Global*, which Dokploy cannot stop. Docker does not change the mode of a service that
    exists, so set the app to Replicated on Dokploy, remove its service on that server with `docker service rm <name>`
    (the message names it), and deploy it there again: it is down in between. Or switch without pausing the apps.
  - *An app with several replicas or Swarm settings, or a Swarm stack, whose last deployment failed.* Move Back would
    deploy that again. Deploy it on Dokploy until it works, or switch without pausing the apps.
- **If anything fails**, or you press **Cancel** or stop the command, DNS is put back and the apps start again on
  Dokploy, with as many replicas as they had. If Servera cannot start them, as with a key that may not deploy or a
  Dokploy that does not answer, or if it went away itself for three minutes, the command starts them, and both say
  so. Dokploy may show such an app as stopped although it runs: **Move Back…** with a key that can deploy puts
  that right. An application on another server of the same Dokploy is out of the command's reach: Servera starts it
  with the settings saved on Dokploy, and if it cannot, both name it.
- **Stopping the command** ends the switch only until all the data was sent. After that Servera goes on without it.
- **What was stopped on Dokploy stays stopped.** Only in a Compose file every service starts again, also one
  you had stopped by hand.
- **What you did not import goes on running there**, and may write to a database that has moved. The switch names
  such applications and Compose files; stop them on Dokploy if they use the same data.
- **The copy may take 12 hours.** If nothing is heard from the command for five minutes while it sends, the switch
  fails.
- **Move Back…** does the same later, and asks for the key again. What was written here since stays here. An
  application with several replicas or Swarm settings, and a Swarm stack, start with the settings that are saved on
  Dokploy, also those you never deployed.
- **If all the data is here already**, you can turn the last copy off. There is no command then, and what was
  written on Dokploy since the last copy stays there.
- Turn off automatic deploys on Dokploy: a push would start the app there again.

A project without a domain of its own has no switch: copy its data instead.

### Copy the data

The switch copies the data by itself. To try the project here with its data before that, choose **⋯ → Copy the
Data First…**, which makes a command. Run it on the server that Dokploy runs on, as root or with `sudo`. It
sends every database and every volume of the environment here over HTTPS
([ADR 0123](../adr/0123-copying-data-from-dokploy.md)):

- **Nothing changes on Dokploy**: nothing is stopped there, and no port is opened.
- **It replaces what is here.** That is backed up first, also the volume of a stopped app. If a database
  fails halfway, [restore that backup](backups.md).
- **The command works once, within the hour.** It is used up when the first data arrives. After a failure,
  **Try Again…** makes a new one for the services that are missing, also those that an earlier command had
  brought and this one did not get to.
- **A connection that breaks is tried again** for about two minutes. If you stop the command, or close its
  terminal, what it was sending has failed. A new command ends the one before.
- Databases that you only imported are started for it. Apps are not, so with **Import Without Deploying** an
  app finds its data the first time it starts.
- The panel shows how far it is, and whether both sides hold as many rows. Each service's deploy log has the
  details.

What is written on Dokploy after the copy stays there, until the switch copies once more.

Dokploy's server needs `curl` and GNU `tar`, for a switch also `setsid` and `flock` (both in `util-linux`),
and room for 48 MB in `/tmp`. Servera's own server needs room for the largest database or volume, compressed;
with less than 2 GB free it takes nothing in. The server that the service runs on needs the same again, and
room for the data and the backup of what it replaces. If Servera has only one server, that server needs all of
it.

These need your eye:

- **Versions**: a database cannot come into one that is too old for it, such as Redis 8.12 into 8.2 or PostgreSQL 17
  into 16. Only that one fails then; give it a newer version here and press **Try Again…**. If Servera offers none
  that is new enough, the message says so.
- **PostgreSQL**: the database that the service is set up with comes over, with its roles. Others on the same
  server are named in the log.
- **MySQL, MariaDB, MongoDB**: all databases come over, with their accounts, passwords and rights. The
  service's own account keeps the password it has here. An account that the version here cannot take over is
  named in the log: one with MySQL's old `mysql_native_password` from 8.4 on, or any but the service's own
  in MongoDB before 5.0.
- **An app that keeps a database in its volume**, such as SQLite: a switch stops it first. For a copy
  before that, stop it on Dokploy, or the file may be half written. A stopped app's volume is copied like
  any other; a database has to run.
- **Several servers**: the command finds and stops only what runs on the server it is run on. A switch refuses,
  before anything stops, if a Compose file runs on another one: stop it on Dokploy first.
- A project that was imported with v0.1.0-rc.51 can neither copy nor switch if it has databases or volumes:
  import it again.

## How things are mapped

| Dokploy | Servera |
|---|---|
| Environment | An environment of the same name |
| Application from GitHub, GitLab, Gitea or a Git URL over HTTPS | The repository, with its branch, directory and watch paths |
| Application from an image | The image. For a private one, sign in to its registry first |
| Nixpacks, Railpack | [Railpack](builds.md) |
| Dockerfile, static | The same |
| PostgreSQL, MySQL, MariaDB, MongoDB, Redis | A [managed database](databases.md) with the same user, password and database name |
| Compose file, written in Dokploy or kept in a repository | Its services, as with a [Compose file](compose.md) |
| Domain | A custom domain, or a generated one for `*.sslip.io` |
| No domain | None: the service stays inside the project |
| Published port, external port of a database | A [TCP proxy](tcp-proxy.md) with a new address: update what connects from outside |
| Port that a Compose file binds to `127.0.0.1` or a private address | None: it stays private |
| Volume, bind mount | A [volume](volumes.md) at the same path, backed up daily. One that several services use becomes one each, and the import names them: see below |
| Replicas, CPU and memory limits, command | The same |

- **A service exists only in its own environment**, as on Dokploy. When two environments have a service
  of the same name, the second gets its environment's name: `web-staging`. A long name is cut to make room for it.
- **Private names keep working.** Dokploy's apps reach each other by names such as `shop-postgres-a1b2c3`.
  The services here answer to them too, so a `DATABASE_URL` stays as it is.
- **A volume that several services use is not shared here at first.** Each gets its own, with a copy of the data,
  and does not see what the others write from then on. Two apps of one environment can
  [share one again](volumes.md#sharing-a-volume): once the data is here, delete the second app's volume and add
  the first one's in its place.
- **`${{project.X}}` and `${{environment.X}}` are filled in** with their values. Changing one later means
  changing it in each service.
- **Build arguments and build secrets become variables**, as a build here gets every variable of its service
  ([builds](builds.md)). The running app gets them too, which what comes over says for each secret. Where the app
  has a variable of the same name with another value, the app's stays.
- **A Compose file in a repository** is read from the copy Dokploy deployed, whichever Git server it is on: one
  that was never deployed there does not come. What it builds is connected to the repository, with its
  folder, Dockerfile and build arguments, and private repositories need their Git server connected first. Each
  service is on its own from then on: a later change of the Compose file in the repository changes nothing here.
- **`env_file: .env`** gives a service the variables of the stack, as on Dokploy. Other files are named in what
  comes over.

## What is not imported

What comes over names each of these on the service it belongs to:

- backups
- schedules, by name: make their jobs again, as a service with a cron schedule for example. Those that Dokploy
  runs on a server, not in a service, are not looked at
- applications from Bitbucket, Azure DevOps, SSH addresses or an uploaded folder: connect a repository after
  the import
- build stages, and files written in Dokploy
- libSQL databases
- domains for a path, redirects, and names and passwords in front of an app: **the app is open to anyone with
  its address**, so look at these before you deploy
- published UDP ports and Swarm settings

## Over the API

- `POST /api/v1/import/dokploy/projects {url, key}` lists the projects and their environments.
- `POST /api/v1/import/dokploy/plan {url, key, projectId, environmentIds?}` shows what will be created, with
  variable *names* only, and the warnings.
- `POST /api/v1/import/dokploy {url, key, projectId, environmentIds?, withoutServices?, withoutDomains?, deploy?, workspaceId?}`
  makes the project. `"deploy": false` only creates it.
- `GET /api/v1/projects/{id}/migration` and `POST …/migration/finish` are the same as for a
  [move from Railway](import-from-railway.md). Finishing answers 409 while data comes in.
- `POST …/migration/command?environment= {serviceIds?}` makes the command that copies the data. Until all of it
  has ended, the environment's `command` in `GET …/migration` says since when and until when it is waited for.
- `GET|POST …/migration/cutover?environment=` (`{pause, skipCopy?, hashes, token}`, where `token` is the key)
  shows and starts the switch. It waits until the command of `…/migration/command` runs, which only an
  administrator of the installation can make then, and without `serviceIds`.
- `POST …/migration/move-back?environment= {token}` undoes it, or ends one that still waits or copies.
