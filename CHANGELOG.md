# Changelog

Every release has a section here; the release workflow publishes it as the release notes, and the
dashboard shows them under Settings → Updates ([ADR 0021](docs/adr/0021-upgrade-compatibility.md)).

How to write an entry:

- Under **Unreleased**, in plain words, from the user's side: what they can do now, what changed,
  what was fixed. No commit hashes or internal names.
- A fix for a security issue goes under **Security**: the dashboard then asks administrators to
  upgrade and does not let them put it aside (ADR 0069).
- **Upgrade notes** only when someone has to do something or should know something before
  upgrading (a changed default, a manual step, a deprecation). Say "Nothing to do" otherwise.
  Servera does not take a release by itself whose notes say anything else, nor a later one of the
  series: what does not have to hold it back goes in a bullet that begins with "Nothing to do".
- At release time, rename **Unreleased** to the version and date: `## v0.2.0 (2027-01-15)`.

## Unreleased

### Added

- **Docker's containers in a systemd slice of yours, from the installer.** `install.sh --cgroup-parent servera.slice`
  names the slice in Docker's settings, so that one memory limit holds for all containers together. The slice and its
  limit are yours to make ([how](docs/guides/installation.md#other-ways-to-install)).

## v1.0.0 (2027-01-02)

The first final release. Servera runs apps, databases, buckets, functions and cron jobs on servers of your own, and
keeps a way back for the day something goes wrong: a version whose pages fail does not go live, what you delete is kept
for seven days, a database goes back to any second of the past week, and an agent has to ask you.

1.0 brings no new feature. It is v0.1.0-rc.60 with the fixes below, and a promise.

Thank you to everyone who built it with us: @merttopuz, @omersrnone, @fmkoc, @batuhanozkose, @Yuj100, @hasaneks,
@AtharvVhanalkar, @shivakumar777-web, @flaviomartil, @kanalia7355, @ProstoAndriuha, @EminCimen, @Furox-Art, @ValenscoA
and @metecan. And to everyone who said what was broken, above all to those who reported it in private.

### Security

@EminCimen found both of these and reported them in private. Thank you.

- **Every server was given the storage for the copies elsewhere, and the recovery key** (high), on installations with
  more than one server. Somebody who took over one server could have read or deleted the backups of all of them. Both now
  stay on the server Servera itself runs on, and the others reach only the files of the work they have.
- **A protected wildcard domain could be opened without signing in** (high), by a member of the same installation who
  had a name under it as a domain of their own. Who may come in is now decided for the service that answers.

### Added

- **What you build on Servera keeps working.** The API, the CLI, what webhooks send, `servera.json`, `servera.ts` and
  `x-servera` in a Compose file change only in ways that keep working, through every 1.x. What has to go is announced
  in a release before it goes. [What stays the same](docs/guides/what-stays-the-same.md) has it in full, and what it
  leaves out: extensions are still a beta.

### Fixed

- **Charts asked for from a time in the future.** `since` in the future made the requests for metrics and observability
  fail without an answer. They now say what is wrong. Thanks to @batuhanozkose.
- **The log of a service that is being moved.** It closed while the data was still being copied, so an open page of the
  deployment did not show what came after.
- **The end of a range in Logs.** Typing a time that begins with 0, such as 09:30, moved the end to the day before.

### Upgrade notes

- Nothing to do. An installation that updates itself waits for you this once, since 1.0 begins a new series: press
  **Update** in Settings → Updates.
- Nothing to do with one server. With several, update them all under Settings → Updates: until then an older one makes
  its backups but sends no copies elsewhere. If you have reason not to trust one of them, also change the password at
  your storage provider ([backups](docs/guides/backups.md#copies-of-several-servers)).
- Nothing to do for domains behind sign-in. What is open on them during the update, such as a WebSocket or an upload,
  ends once.

## v0.1.0-rc.60 (2026-12-29)

### Security

Most of these were found and reported privately by @EminCimen, two of them with a fix; the rest came up while we
checked the report. All of them take an account that can already deploy or change something, except where it says
otherwise. Installations whose members all trust each other are at much less risk, but please upgrade.

- **A repository could run commands on the server while its build was planned** (critical). A package name in
  `railpack.json` or `RAILPACK_PACKAGES` could carry more than a name. Names are now only names, and the tool that
  looks them up runs in its safe mode.
- **A build variable could show files of the server in the build log** (high), among them the key of the private network
  between servers. The two variables that name a file now stay inside the repository.
- **The data browser could run commands in a PostgreSQL container** (high), with a filter that had a character no text
  can hold. Such a filter is refused.
- **A member could make a database run a command or an earlier image.** Variables that a shell takes code from, and
  a redeploy that brings back another image, are now an admin's on a database, as its image and commands were.
- **A name under another workspace's wildcard domain** could be taken by any member of the installation, and with it
  that wildcard's visitors. Only an administrator can add one now, and the apps domain itself.
- **Build steps reached services on other servers past the edge**, and so past sign-in and limits, on installations with
  several servers. On servers that had Docker settings of their own, they also reached the cloud's metadata service.
- **A server that was taken over** could change the state of deployments on other servers, or decide whether a new
  one goes live there, by reporting them as its own.
- **MySQL behind a TCP proxy with Require TLS** took unencrypted clients until the certificate had arrived.
- **A sign-in provider's email domains** now hold for accounts that were linked before they were set.
- **The sign-in cookie of a protected domain** no longer reaches a service at the same name without protection.
- **The data browser's table view** no longer opens the database's system tables, which show more to it than to a query.

### Upgrade notes

- Nothing to do for most installations. Three things that worked before no longer do: a build step that used the cloud's
  own credentials from the metadata service, a MySQL client without TLS behind a proxy that requires it, and signing in
  with an address outside the provider's email domains.

## v0.1.0-rc.59 (2026-12-28)

### Security

- **BuildKit 0.35.2.** It fixes nine published vulnerabilities, among them ones that let a build step stop the builder
  (CVE-2026-147364) and a crafted request write files outside its directory (CVE-2026-147367, CVE-2026-147368).
  Builds that run during the upgrade start over. A server without internet access needs the image
  `moby/buildkit:v0.35.2` first ([how](docs/guides/installation.md#servers-without-internet-access-or-a-public-address)).
  Thanks to @EminCimen.

### Changed

- **Settings → You says "Connect a Phone or Mac".** The code connects the Android app as well, which is on its way to
  Google Play, and Android phones and tablets have their own icons in the list.
- **Servers clean up after updates and old images by themselves.** Every version of Servera that was replaced stayed on
  the disk, and so did every image a service once ran from a registry: on a server with many updates that can be more
  than half of its images. They now go every six hours with the images Servera built. The version before stays, and so
  do each service's last three deployments and what you built or loaded on the server yourself
  ([guide](docs/guides/servers.md#disk-old-images)).
- **Free Up Space says how much.** The button beside a server's images reads "Free Up 13 GB", and is there only when
  there is something to free.

### Fixed

- **Switch moves every environment of an imported project.** It moved only the one in view, and nothing said that
  the others still led to Railway. The dialog now lists them, so you can also leave one for later, and the steps on the
  map lead to what is left before they offer to finish the move. From Dokploy, where each environment needs a command
  of its own, they lead to the next one.
- **Set Up with Cloudflare turns the proxy back on.** Records that were behind Cloudflare's proxy were left as DNS only,
  and an app that answers only what comes through Cloudflare then refused its visitors. The proxy now goes back on by
  itself once the domain is live, as in a switch. This is also so from the CLI and MCP. If Cloudflare refuses, the
  domain says why. Servera looks at once whether visitors arrive through it, and turns it off again if they do not, as
  with an SSL/TLS mode of Flexible. A domain set up before this version stays as it is: **Turn On Cloudflare Proxy…** is in its menu.
- **A project's card shows the project as it opens.** Services that are only in another environment were drawn on it too.
- **An upgrade fetches every image before it changes anything.** One that could not be fetched stopped it half way, and
  Servera went back to the version before.

### Upgrade notes

- Nothing to do on a server with internet access. Without it, also load `moby/buildkit:v0.35.2` before the upgrade, which
  names what is missing before it changes anything.

## v0.1.0-rc.58 (2026-12-27)

### Security

- **The installer checks the images it pulls.** It compares them with the list published with the release on GitHub and
  stops before anything runs when one is different, as an upgrade from the dashboard already did. Where `cosign` is
  installed, a signature that does not verify now stops it too; before, it only said so. Images from a file or from your
  own registry are taken as before. Found in a security review by ucsurf, who found nothing that could be exploited.
- **The release workflow uses its building blocks at exact commits,** so a version tag that somebody moves cannot change
  what builds and signs Servera. Also from ucsurf's review.

### Added

- **Budibase template.** Build internal tools, forms and workflows on your own data in one step,
  with a generated password for the first admin. Thanks to @AtharvVhanalkar.

### Changed

- **The `release:` line of a `Procfile` runs before a new version starts**, for apps from a repository or `servera up` too.
  Until now only a dropped folder got it, as its pre-deploy command. A pre-deploy command of your own still wins
  ([guide](docs/guides/languages.md#a-release-line-in-the-procfile)). Thanks to @merttopuz.

### Fixed

- **A domain that leads to several servers gets its certificates.** Each server orders its own, and Let's Encrypt may look
  at any of them to check an order. It mostly found one that did not know the answer, so HTTPS often failed on a domain
  with a record for every server, as Servera suggests for a domain without a subdomain. The servers now ask each other
  over their private network ([guide](docs/guides/servers.md#domains)).
- **An idle server is idle.** Servera asked Docker for the list of containers more than once a second, and with many
  services Docker spent much of its time on the answer. It now asks when something has changed. On a test server with
  117 containers, Docker used a third of the processor time it did before. Thanks to @omersrnone, who found and measured
  it.
- **An update of an extension is announced.** It was only seen by whoever opened Settings → Extensions. Now it is a
  suggestion in the list behind **All fine**, as a new version of Servera is, and a small dot marks **Settings** and
  the word in it, **Extensions** or **Updates**, that leads to an update. **Not Now** in the list takes the dot away too.
- **A domain behind Cloudflare's proxy is Live when it leads here.** It said "Behind Cloudflare proxy" and asked for the
  record to be DNS only, even when it worked. Servera now asks through Cloudflare whether one of your servers answers, so
  the proxy can stay on ([guide](docs/guides/domains.md#what-the-states-mean)). Thanks to @omersrnone.

### Upgrade notes

- If the `Procfile` of an app that Railpack builds has a `release:` line, its next deployment runs that command before the
  new version starts, and fails when the command fails. It does not where the service has a pre-deploy
  command of its own, or a start command other than the `web:` line. If you do not want it, set the pre-deploy command to
  `true`. The command does not see the service's volume: a database that is a file there is migrated in the start command.
  It begins once the server's agent is updated.

## v0.1.0-rc.57 (2026-12-25)

### Security

- **What an app hears about a visitor comes from Servera alone.** The edge replaces or takes out the headers that apps read
  for the visitor's address and the way a request came, so that a visitor cannot claim them
  ([guide](docs/guides/domains.md#what-your-app-learns-about-a-visitor)).
- **Before Deploy, less of a `.env` leaves your computer.** Of a folder you drop, or run `servera up` in, only the names of the
  variables go to your installation, and values that cannot be a secret. Some connection strings were taken for the path
  of a database file or for the name of a database, and went with them. Thanks to @merttopuz.

### Added

- **Build servers that are there only while you build.** An extension can add a build server when a build waits and let it
  go afterwards. You choose for which projects, how many at a time and how many an hour
  ([guide](docs/guides/builds.md#one-that-is-there-only-while-you-build)).
- **Temporary Build Servers, an extension that does it** at Hetzner or Amazon Lightsail, written by @omersrnone. It
  [orders a server](https://github.com/servera-build/extension-temporary-build-servers) when a build waits and deletes it
  before it costs another hour. You pay the provider for it. Install it from *Settings → Extensions*.
- **A guide for Next.js with Postgres**, from the repository to your own domain: migrations with Drizzle or Prisma, a health
  check, variables of the build and what usually goes wrong ([guide](docs/guides/nextjs.md)). Thanks to @merttopuz.
- **A guide for Django with Postgres and a worker**, from the repository to your own domain: static files, migrations, Celery
  and a job every night, and what differs for FastAPI ([guide](docs/guides/django.md)). Thanks to @merttopuz.
- **A guide for moving from Heroku:** what each piece of an app there becomes here, and the move itself, with its data
  and its domain ([guide](docs/guides/import-from-heroku.md)). Thanks to @merttopuz.
- **A guide for Laravel with MySQL**, from the repository to your own domain: migrations, a queue worker, the scheduler and
  files in a bucket ([guide](docs/guides/laravel.md)). Thanks to @merttopuz.

### Changed

- **A worker that ended without an error says why it was not started again**, and a button leads to its restart policy. It
  said only "Exit code 0." before ([guide](docs/guides/troubleshooting.md#the-app-stops-later)). Thanks to @merttopuz.
- **The guide says what a restart and sleep do to Servera on a Windows PC** ([guide](docs/guides/your-own-computer.md)).
  Thanks to @Yuj100.

### Fixed

- **Behind Cloudflare or a tunnel, apps see each visitor's own address.** `X-Forwarded-For` ended with Cloudflare's or the
  tunnel's, so apps that count sign-ins or requests by address took many visitors for one. So did the dashboard. Now the
  visitor's address is the only one there, and in `X-Real-IP` too.
- **Visitors who come straight over IPv6 have their own address.** They all had the address of a Docker network, so a rate limit
  took them for one visitor and neither apps nor the HTTP logs could tell them apart. Limits now count an IPv6 visitor by the
  network around the address, as one visitor has many addresses there
  ([guide](docs/guides/domains.md#what-your-app-learns-about-a-visitor)).
- **Buckets work on a server whose kernel has no IPv6.** Their storage did not start there.
- **Importing a Postgres from Heroku.** Heroku keeps a schema of its own in each database, which its customers may not read,
  and the import ended there. It now leaves that schema behind, with what calls it and Heroku's roles.
- **A memory limit on Servera's containers counts.** Where you limit them together, for example with `MemoryMax=` on
  their systemd slice, the dashboard shows that limit as the server's memory. The warning that memory runs short, the
  room for a copy of a database and the choice of a server for a new service go by it too. Before, all of them looked at
  the whole machine, so apps were stopped at the limit without a warning. Without a limit nothing changes
  ([guide](docs/guides/servers.md#a-memory-limit-for-servera)). Thanks to @Yuj100.

### Upgrade notes

- Run `servera upgrade` on each computer where you use the command line, and take Servera for Mac 1.17: they have the
  change to a `.env` too.
- Behind Cloudflare or a tunnel, `X-Forwarded-For` now holds one address instead of two. An app that takes the second from
  the end has to take the last. With another CDN in front, `True-Client-IP` now holds the CDN's address, as `X-Forwarded-For`
  did before.
- On a server with a public IPv6 address, open connections over IPv6 close once, shortly after the upgrade, and
  Docker has the server pass IPv6 packets on. Leave that on: a `net.ipv6.conf.all.forwarding=0` in `/etc/sysctl.d` keeps
  these visitors out, for up to an hour. If you closed ports 80 and 443 for IPv6 in `ufw`, that no longer keeps visitors from
  the edge, as with IPv4: close them at your provider's firewall, or remove the `AAAA` record. With Docker 28 or older none
  of this changes.

## v0.1.0-rc.56 (2026-12-25)

### Added

- **Neighbours, our third extension.** Nothing on a server can tell you that the server itself is down; another Servera
  can. [Neighbours](https://github.com/servera-build/extension-neighbours) lets two of them watch each other, a friend's
  and yours or two of your own. The other side is told when your server is gone, and you are when one of your public
  addresses does not open from outside. No service of ours is in between. Install it on both sides from
  *Settings → Extensions*.
- **Arguments for an image without a shell:** `startArgs` in `servera.ts`, `servera.json` and the API is a program and
  its arguments, which run as they are ([guide](docs/guides/config-as-code.md#a-command-without-a-shell)).
  Thanks to @merttopuz.

### Changed

- **Your servers reach less of each other.** Over the private network a server opens to the others only the ports
  that Servera uses between them. Every port was open before, also past the server's own firewall, so somebody who
  broke into one server could try SSH and everything else on the others
  ([guide](docs/guides/servers.md#services-on-different-servers)). Thanks to @omersrnone.

### Fixed

- **A Compose file's command on an image without a shell.** Written as a list (`command: ["--port", "8080"]`), it
  runs as Docker runs it, without one, and so does the command of a `docker run` line that you paste. Before, such a
  service never started. A start command that you type, or that a file writes as text, runs in a shell as before, and
  so do the services you have ([guide](docs/guides/compose.md#what-becomes-what)). Thanks to @merttopuz.
- **An empty `entrypoint` beside a `command` in a Compose file** (`entrypoint: []`) takes the image's own away, as in
  Docker. Before, the `command` still ran through it. Without a `command`, the import now says that the image's own
  still runs.
- Deleting a project, an environment or a database with a lot of data works again from the iPhone and Mac
  apps and behind a proxy such as Cloudflare. Its last backup took longer than they wait for an answer, and
  the deletion ended there. It now goes on by itself.
- On a phone, the "⋯" of an extension's page is beside its headline instead of alone below it.
- Moving everything off a server never goes to another one than you chose, when that one goes offline while the
  question is open.
- **A disk that has stopped filling up is no longer said to be full in a few days.** The forecast waits for three
  days of measurements, looks at whether the disk still filled over the last day, and counts the slower pace. You
  can put it aside with **Not Now**; that a disk is almost full still shows
  ([guide](docs/guides/needs.md#what-is-watched)). Thanks to @omersrnone.
- **A `.gitignore` line counts in upper and in lower case on a Mac and on Windows,** as for Git there. Before, a
  folder you dropped or sent with `servera up` could take `secrets.json` along where the line says `Secrets.json`,
  although Git never showed you that file ([guide](docs/guides/drop-a-folder.md#what-stays-on-your-computer)).
- **What an extension says is always told with its name.** In an open project, "Needs You" left the name of the
  extension out, so its line looked like one of Servera's own. The short message at the end of a press names it too
  when you have gone on to another page.
- **Errors and Tripwire 0.1.1:** after a backup of Servera was put back, their pages show how it is now instead of how
  it was then. The update is offered on their pages.

### Upgrade notes

- If you reach something of your own at a server's private address (`10.127.0.N`), such as SSH or a monitoring
  agent, that stops with this version. Use the server's public or local address.

## v0.1.0-rc.55 (2026-12-25)

### Security

- With several workspaces on one installation, a private image stays with the workspace that can pull it.
  Another workspace needs credentials of its own for the registry.
  [Guide](docs/guides/images.md#private-registries).

### Added

- **Lost tables on MySQL and MariaDB.** When tables disappear from a MySQL or MariaDB database, or are emptied,
  Servera now notices within about two minutes, as it does for Postgres. **Open Them Again** makes a copy from
  right before, and **Bring Them Back…** copies them into the live database. It works by itself where
  point-in-time recovery is on, in the dashboard, the iPhone and Mac apps, with `servera db` and for agents.
  [Guide](docs/guides/lost-tables.md). Thanks to @omersrnone.
- **What stays the same from 1.0 on:** a page says what you can build on (the API, webhooks, the CLI and your
  configuration files), what may be added at any time, and what is not promised
  ([guide](docs/guides/what-stays-the-same.md)). A few things that could not be changed later change now, below.
- `servera.ts` takes `waitForCI` beside a repository and `autoUpdate` beside an image. Both were passed over
  before, although `servera config pull` wrote them.

### Changed

- **API: restoring a backup, restoring to a moment and importing a database answer at once,** with `202`, as
  backups already did, so a proxy no longer gives up on a restore that takes hours. `wait=true` holds the
  request to the end ([guide](docs/guides/backups.md#restoring-over-the-api)).
- **API: a `limit` above the maximum gives the maximum.** It gave the small default, so
  `servera deployment list --limit 200` showed 30 deployments, and now shows 100.
- **`servera config plan` and `apply` refuse a key they do not know** in `servera.json` or `servera.ts` instead of
  passing over it, and say where it stands and which key may be meant
  ([guide](docs/guides/config-as-code.md#keys-the-cli-does-not-know)).
- Leaving `autoDeploy` out of `servera.ts` leaves automatic deploys as they are, as in `servera.json`. The next
  `servera config apply` used to switch them on again after somebody had switched them off in the dashboard. A
  service that gets its repository from the file still starts with them on.
- `servera config plan --json` prints an object with `project`, `environment`, `actions` and `deploys`, where it
  printed a bare list, or `null` when nothing would change
  ([guide](docs/guides/config-as-code.md#the-plan-as-json)).
- With `--json`, the CLI ends with 1 where it does without it: a test restore that failed, DNS that is still yours
  to set up, a webhook that was not delivered. A nightly job never heard that a backup does not restore
  ([guide](docs/guides/cli.md#exit-codes)).
- `servera upgrade` and `servera version` offer a pre-release only to a CLI that is one itself, as the dashboard does.
- The CLI tells your installation its version and system, and keeps settings in its file that a newer CLI wrote.

### Fixed

- `servera config init` and `pull --format ts` wrote a function from a repository as an ordinary build of it, and
  a bucket as an empty app. They leave both out now, with a comment for each, and `apply` keeps them as they are.
- Importing a Compose file says which `x-servera` keys this Servera does not know, and shows the preview first
  instead of importing at once.
- `servera functions new` and `functions push` with `--json` print only JSON; their messages go to stderr.
- Restoring a MySQL or MariaDB database to a moment could fail with "file exists" when it began in the second in
  which the minute's copy of the binary log was made. The two wait for each other now.
- A server that lost power while it copied a MySQL or MariaDB database's binary log copied no more of it, and
  point-in-time recovery stopped there. The file is copied again now.
- Turning on point-in-time recovery for a MariaDB older than 10.6 kept it from starting, because it does not know
  one of the options. It gets one that every version knows.

### Upgrade notes

Nothing to do for the installation itself. For scripts and files of your own:

- **Restores and imports over the API** answer before they are done. Add `wait=true` to wait as before, or follow
  `restore` in `GET /services/{id}/recovery` until it has `finishedAt`; if `restore` is gone, Servera restarted
  before the end, and the restore has to be asked for again. A CLI older than rc.42 and a Mac app older than 1.5
  would call a restore done when it has only begun: update them.
- **`servera.json` and `servera.ts`** with a stray or misspelled key are refused: run `servera config plan` once with
  the new CLI. In `servera.ts`, remove `type` from a `source`, and take a function out of the file. If
  you want automatic deploys switched on by the file, write `autoDeploy: true`.
- **`servera config plan --json`** has its list under `actions`.
- **Scripts with `--json`** that stop on an error: `backup drill`, `domain dns`, `webhook test`, `status`,
  `db missing`, `db reopen` and `db bring-back` end with 1 when what they were asked for failed. The JSON is still
  printed.

## v0.1.0-rc.54 (2026-12-25)

### Added

- **Extensions, as a beta.** An extension is a small app that adds a page of its own to Servera and does only what you let it: see
  your services, read their logs without the secrets, tell you in **Needs You**, or add variables of its own. *Settings → Extensions*
  installs one from a list or an address, and before that says what it may do, what it runs and whether we have read its code. An
  update says what is different, and *Go Back* takes the version before ([guide](docs/guides/extensions.md)).
- **Two extensions of our own to begin with,** both reviewed and in the list. [Errors](https://github.com/servera-build/extension-errors)
  shows which errors in your logs are new since the last deploy, with the first trace of each.
  [Tripwire](https://github.com/servera-build/extension-tripwire) puts a fake key into your services and tells you when a
  thief tries it.
- **Write an extension of your own,** in any language: a Compose file and a program that calls Servera
  ([guide](docs/guides/extensions.md#write-one), [example](examples/extension)). What it can call may still change while this is a beta.
- **OpenClaw template.** A personal AI assistant in one step, on the model provider you choose. It asks for a
  generated token from the first minute, and lets a browser in once you approve it
  ([guide](docs/guides/template-sign-in.md)).
- **Where the apps are:** the dialog that connects an iPhone or a Mac links the App Store and the Mac app.
- **A guide for a deploy that does not go live.** It goes from the sentence the failed deployment shows to
  what mends it ([guide](docs/guides/troubleshooting.md)).
- **Servera on a Windows PC:** a guide for WSL2, checked on Windows 11 Home. The PC becomes a whole Servera of its
  own, or one more server of an installation ([guide](docs/guides/your-own-computer.md#a-windows-pc-with-wsl2)).
- **More than one administrator:** *Settings → People → Administrators* lists who administers the installation,
  and adds and removes administrators ([guide](docs/guides/workspaces.md#administrators)). Adding somebody takes
  your password or a passkey. One administrator who can sign in without an identity provider always remains. On the server,
  `servera-server account make-admin <email>` does it for somebody with an account.
- **A passkey confirms, too.** Updating Servera, moving its address, adding an administrator and every other step that
  asked for your password and code now asks for your passkey instead, if you have one; *Use Password Instead* is
  below. Changing your password or email address, adding a passkey and turning two-step sign-in off still
  take the password ([guide](docs/guides/account-security.md#passkeys)).
- **A new alert: *Administrators changed*.** Channels and phones that are told of the servers are told when
  somebody becomes an administrator, or is one no longer.

### Changed

- **Automatic takeover of a PostgreSQL database is out of beta.** Its last test, 12 hours of power cuts and
  network cuts on three servers, ended with 28 takeovers, 37 seconds in the median, and no confirmed write
  lost ([measured](docs/guides/high-availability.md#measured)). It stays off until you turn it on.
- **Servera itself takes less memory:** about 45 MB less on a small installation. Its background work no longer
  wakes all at once, so its database keeps 7 connections open instead of 17.
- **An identity provider can deactivate an administrator through SCIM**, as long as another one can sign in
  without a provider. They are no longer an administrator then, and activating them again does not make them one.

### Fixed

- **A volume that moves to another server keeps its folder's owner,** and so do its backups. An app that does not run as root
  could change its files after a move, or after a backup was restored into a new volume, but make no new one (`Permission denied`).
  A volume that was moved before stays as it is, also after a deploy: [one command](docs/guides/volumes.md#permission-denied-after-a-move)
  on its server mends it.

### Upgrade notes

- Nothing to do. Upgrade all servers: one whose agent is still v0.1.0-rc.51 or older cannot restore a volume backup
  made by this version.

## v0.1.0-rc.53 (2026-12-24)

### Security

Update soon if you run previews of pull requests from forks, if people you do not fully trust are members
of a project, or if people sign in through an identity provider. Reported by @omersrnone.
Thank you!

- **A preview of a fork's pull request builds the commit an admin approved.** Only an admin can change the
  repository or the branch its services are built from ([guide](docs/guides/previews.md)).
- **How long backups are kept has bounds.** *Keep for* is at most 3650 days, and what was saved before is
  brought inside that. One service's setting does not affect the clean-up of others. The time limit of a
  health check and the waiting times of a function have an upper bound too.
- **A sign-in through an identity provider is bound to the dashboard's own address.** Over HTTPS the
  browser takes the cookie for that, with OpenID, GitHub and SAML, only from the dashboard, as it does the
  session's.

### Added

- **Switch from Dokploy with one command.** **Switch…** on the map of a project moved from Dokploy gives you one
  command for its server. It stops the apps there and sends the databases and the files of the volumes here
  over HTTPS; Servera then points the domains here, and **Move Back…** undoes it. If it fails, the apps start
  again there as they were, by the command itself where Servera cannot reach Dokploy. A database that is too new
  for the one here, or does not run there, is refused before anything stops. What you did not import is named, as
  it goes on running there ([guide](docs/guides/import-from-dokploy.md#switch)).
- **Buckets inside the private network.** `${{Uploads.PRIVATE_ENDPOINT}}` leads to a bucket from every service
  of the installation without going over its public address, and stays the same when you change its domain.
  `ENDPOINT` stays as it is, and presigned links still need it
  ([guide](docs/guides/buckets.md#inside-the-private-network)).
- **Open Notebook template.** A research notebook in the style of NotebookLM in one step, with its
  SurrealDB: it summarizes your sources, chats with them and makes podcasts of them, on the model
  providers you choose. It asks for a generated password from the first minute.

### Changed

- The switch from Dokploy brings the data itself, so copying it before is a choice now: **⋯ → Copy the Data
  First…** on the map, to try the project here ([guide](docs/guides/import-from-dokploy.md#copy-the-data)).

### Fixed

- **A schedule that never comes due no longer runs every minute.** A cron job or a backup with a schedule
  that matches no date, such as `0 0 30 2 *` (30 February), ran every minute. It never runs now, so it
  works as a way to switch a job off. Its runs show no next run, and its backups do not count as late.
- A Redis that comes from a Compose file, Railway or Dokploy no longer gets an older version than it was:
  `redis:8` and `redis:latest` became 8.2, which cannot read the data of 8.12. An image of a PostgreSQL
  extension that does not name the server's version is no longer taken for that version of PostgreSQL.
- A service whose data is moving to another server, or is still being restored, could be started without it
  by a redeploy, a rollback, a deploy of one commit, `servera up`, a push or a new database password. All of
  them wait for the data now, as Deploy did, and a move does not begin while a deployment is under way. A
  push during a move is deployed after it.
- A Postgres that was redeployed after an extension was added in its settings started without the library
  that extension needs.
- The CLI no longer writes `SERVERA_URL` and `SERVERA_TOKEN` into its config file: they count for one run, and
  the sign-in that was saved stays. If you used them on a machine others can read, look into
  `~/.config/servera/config.json` there and revoke a token you find.
- `servera config apply` no longer stops halfway at a new database that lists its volume. A volume that cannot
  be made is named before anything changes.
- `servera config apply` deploys a changed image, repository, branch or build from its source. It started the
  old image again, and the next plan showed nothing to do. The plan says how each service is deployed.
- `servera config apply` no longer deploys a service again for an empty value in the file, such as
  `"rootDir": ""`, that changes nothing. When the server refuses a deployment, it says why.
- `servera config apply` makes a Redis where the file names one. It made a Valkey.
- An installation built from source that moved to a published version could make no new databases or
  functions: it went on looking for their images on its own servers. They come from the registry now, the
  edge too, and going back to the version before brings the old settings back.
- **GitHub's repositories show up on a new installation.** The first workspace was given no account, so a GitHub
  that was connected showed no repository, and with one workspace nothing in Settings could change it. It uses
  every account now, also on installations made without it. An account connected from another workspace is given
  to that one.
- Builds failed until somebody started `servera-buildkit` when Docker could not start it as the server came up,
  which happens in the Ubuntu of WSL2. The next build starts it now.
- When an update brings a new edge, its image is there before the old one stops. Up to now public requests
  were refused for as long as it was fetched.
- **The installer says at the start when port 8080 is taken.** A first server needs that port on the server
  itself, and the installer found out only after it had installed Docker and downloaded Servera. It now stops
  before it changes anything and names the program that has the port. In WSL2 on Windows, where a container
  of Docker Desktop can have it, it says so.
- **`servera.ts` works on Windows.** The command line refused every `servera.ts` there with "may import only
  local files", whatever the file imported ([guide](docs/guides/config-as-code.md)).

Made with @omersrnone (the switch from Dokploy, buckets inside the private network, schedules, and most of
the reports), @Yuj100 (port 8080, `servera.ts` on Windows, the builder in WSL2) and @merttopuz (Open Notebook).
Thank you!

### Upgrade notes

- A project with databases or volumes that you moved from Dokploy with v0.1.0-rc.51 can neither copy its data
  nor switch: import it again for that, or point its domains here yourself.
- Once after the update, the edge joins the private network of each environment again: requests that are
  under way at that moment can break.
- `PRIVATE_ENDPOINT` works on a server once its agent runs this version too.

## v0.1.0-rc.52 (2026-12-24)

### Security

Update soon if people of several workspaces share your installation, or if they sign in through an
identity provider.

- **An address counts as somebody's only once it is proven.** Open invitations, and the sign-in and groups
  of an identity provider, went by an account's address, though an invitation's link shows nothing about
  whose address it is when the inviter passes it on. The link in the invitation's email proves it now, and
  so do a code mailed there and a provider's sign-in.

### Added

- **Copy the data over from Dokploy.** A project moved from Dokploy has a **Copy the data** step on its map. It
  makes one command to run on Dokploy's server, which sends the databases and the files of the volumes here
  over HTTPS. Nothing is stopped there, what is here is backed up first, and both sides are counted. A
  connection that breaks is tried again ([guide](docs/guides/import-from-dokploy.md#copy-the-data)).
- **A project saved as a template.** *Save as Template…* in a project's settings saves its services,
  settings, databases and references for everyone in the workspace; it then stands under **+ → Template**.
  Secrets are never saved: each new project gets its own, or is asked for them. Data and custom domains
  are left out. Also `servera templates save`, `servera add -t` and the MCP server's `save-template`
  ([guide](docs/guides/project-templates.md)).

### Fixed

- Workspaces that a provider gives by its SCIM groups stay when somebody signs in and the provider sends no
  groups along.
- With two or more highly available databases on one server, automatic takeover (beta) could move one of them
  for nothing after that server had been cut off or restarted. No data was lost.

### Upgrade notes

- Someone who joined with a link you sent them yourself does not see further invitations in the workspace
  menu: send them each link. Before an identity provider signs them in, they sign in with their password
  once and choose **Connect** in Settings → You.
- A project you moved from Dokploy with v0.1.0-rc.51 has no **Copy the data** step: import it again to get one.
- A server takes the data in only once its agent runs this version too.

## v0.1.0-rc.51 (2026-12-24)

### Security

Update soon if you use templates, Compose files or projects moved from Railway. Reported by Mert Topuz
(@merttopuz). Thank you!

- **A service that publishes nothing stays private.** When it answered HTTP, such a service of a template,
  a Compose file or a project moved from Railway got a public address with its first deployment, although
  nothing had asked for one. Some of them, such as a browser or a model server, have no sign-in. It stays
  inside its project now, and so does its copy in a new environment
  ([guide](docs/guides/domains.md#a-generated-domain)).
- **A port bound to its own server stays private.** A Compose file's port on `127.0.0.1` or a private address
  got a public address when the file was imported. It stays inside the project now, and the preview says so.

### Added

- **A choice of MongoDB versions.** A new MongoDB runs 9.0, or 8.3, 8.0 or 7.0 if you type it
  (`mongo({ version: "8.0" })` in config as code). Settings → Version offers the newer releases an
  existing one can move to. The deploy backs it up first, and you can go back until you press **Finish…**
  ([guide](docs/guides/databases.md#mongodb-versions)).
- **A menu for each project.** A right-click on a project's card, or a finger held on it, opens the project, here
  or in a new tab, adds it to the favorites or goes to its settings, and its owner can delete it.
- **See what uses a server.** A server's page lists what takes its CPU, memory or disk, whichever you choose
  above the list, each with its share of the server. Beside your services it now has every other container
  there, Servera's own too, and for the disk also images, the build cache and what containers wrote outside
  their volumes ([guide](docs/guides/servers.md#what-uses-a-server)).
- **Change the email address you sign in with.** **Settings → You → Email** takes a new one for your password.
  A code sent to the new address confirms it; without an email server only an administrator of the
  installation can change theirs ([guide](docs/guides/account-security.md#your-email-address)).
- **Move a project from Dokploy.** + → Move from Dokploy takes the address of your Dokploy and an API key,
  shows what comes over and what does not, and makes the project: its environments, services, databases,
  Compose files, variables and domains. Dokploy is only read and your apps go on running there. Databases and
  volumes start empty: copying their data and the guided switch are not there yet. Schedules are named and do
  not come over. Only an administrator of the
  installation can start it ([guide](docs/guides/import-from-dokploy.md)).
- **Several projects in one move.** Moving from Railway or Dokploy, tick the projects that come, and in each its
  environments, services and domains. They are imported one after the other.
- **Logs, full screen in the terminal.** `servera logs -i` opens a service's logs, or a whole project's,
  as the dashboard's Logs page has them: `/` searches, `space` pauses, `o` leaves only errors,
  `e` goes to the error before, and Enter shows a line with what its service wrote around it
  ([guide](docs/guides/cli.md#full-screen)).

### Changed

- **MongoDB's data is checked before another image replaces it.** A deployment whose image cannot open
  the data is refused and the database keeps running, and one that changes the release series is backed up
  first, also when a tag such as `mongo:8` moved.
- **A MongoDB imported from Railway keeps its release series** instead of becoming MongoDB 8.
- **The Immich, Matomo, Navidrome and Trilium templates set the first password out of sight.** On the
  first start it was in the arguments of the command that sets it, where other processes in the
  container could read it, as was Matomo's database password. Nothing to do for services you have.
  Navidrome's admin can have a name or password with quotes in it now.
- **An empty project asks for its name.** A dialog has one filled in: press Enter to take it, or type
  your own. ([guide](docs/guides/new-project.md))

### Fixed

- **Messages in the corner close by themselves again.** After a right click on one, or a touch that turned
  into scrolling, it stayed until it was pressed. The one with **Put Back** stays 10 seconds instead of 20;
  Recently Deleted has the same way back afterwards.
- **A preview's MongoDB starts from its backup.** The backup brought the base environment's accounts along
  and replaced the preview's own password: the restore failed half-way, without some indexes, and the
  preview's apps could not sign in. The preview's database keeps its own account now, and the others
  are not copied ([guide](docs/guides/previews.md#starting-databases-from-a-backup)). The database's
  server has to run this version too.
- **MongoDB's data comes over whole, and the password stays.** **Import Data…**, the copy during a move
  from Railway, and a restore into a new MongoDB broke off before the indexes were made, with
  "requires authentication", even when both passwords were the same. With another password, or a
  backup from before the password was reset, the database then answered to the old one only. Its own
  account stays as it is now, and the other accounts come along
  ([guide](docs/guides/import-from-railway.md#mongodb)).
- **Connection URLs stay right when a template's database gets another name.** In a project that has a
  `postgres` or `redis` already, the template's own is called `postgres-2` or `redis-2`. That name also
  went into other parts of the apps' URLs, such as `postgres-2://`, so Miniflux, Outline, Twenty and
  others could not connect. Only the host changes now, for imported Compose files too. Services you
  have already keep their variables: correct the URL there, or add the template again. For Redis the
  password was left out too: `redis://default:${{redis-2.REDIS_PASSWORD}}@redis-2:6379`.
- **Trilium starts on ARM servers.** Servera read how an image starts from its version for Intel and AMD
  processors, also where the server has an ARM one, and Trilium's start with different files.
- **Volumes of apps moved from Railway are backed up every day**, like those of any new app.
- **A database from a Compose file keeps its CPU, memory and shared memory limits.**
- **One stuck container no longer holds up its whole server.** While Docker did not answer for it, the server
  reported nothing and took no new deployments.
- **Free Up Space shows the new size of the images** right after it is done.
- **An import that is stopped half-way does not start over.** Going back while projects are imported, or
  entering a new token after one failed, offers only those that are not here yet and keeps what you left out.
  Select All takes the projects your search shows, and Enter ticks the only one.
- **A service with a very long name can be there twice.** Adding a folder or a Compose file with a name of 48
  characters that was taken never ended.

### Upgrade notes

- **Look at the addresses Servera opened by itself.** The upgrade closes none, since something may use
  them. [The list of what needs you](docs/guides/needs.md) names each one, and the service's page has
  **Keep** and **Remove**. An address of a project you made from a folder or a repository with a Compose
  file is not in that list: look at its services' Networking settings.
- Volumes of apps you moved from Railway earlier have no backups: turn them on under the volume's Backups.
- New MongoDB databases run 9.0 instead of 8. Those that exist keep their image: nothing to do.

## v0.1.0-rc.50 (2026-12-24)

### Security

Update soon if people you do not fully trust are members of a project with a database. Reported by
Ugur Celik (@ucsurf). Thank you!

- **A read-only query can only read.** In a database's Query tab and in the MCP tools, a query
  without **Allow Writes** now runs in PostgreSQL, MySQL, MariaDB and MongoDB as a login of its
  own, `servera_reader`, which has the right to read data and statistics and no other. The database
  itself holds it to that, whatever the query says. Servera makes the login with the first query, in
  the databases you have too. Redis and Valkey run only the commands they mark as reading, and a few
  that only tell something. Some queries therefore need Allow Writes now: your own functions, triggers
  and events in MySQL and MariaDB, large objects in PostgreSQL, `EXPLAIN` of a statement that writes,
  and `PUBLISH` in Redis. In PostgreSQL, constraints, triggers and grants are read from `pg_catalog`
  instead of `information_schema`; a query that asks there is told where to look
  ([guide](docs/guides/databases.md)).

### Added

- **Build on a server of its own.** A build no longer has to take processor and memory from what runs on
  your server. Choose **Use as Build Server** in the menu of another server, at any provider or at home, and
  turn on **Build on a build server** in a service's Source settings: it is built there, and the finished
  image is copied to the server it runs on ([guide](docs/guides/builds.md#on-a-build-server)).

### Changed

- With the GitHub App, a server that fetches a repository gets a token that can only read code. It used to get
  the one Servera reports deployments with.

### Fixed

- **Automatic takeover works between servers that are far apart.** With 400 ms or more for a round
  trip between them, the servers could not agree on anything: the database was stopped, and its
  standby not started, until the link was faster again. No write was lost.
- **A database no longer waits minutes for a standby it hardly reaches.** On a link that loses much of
  what is sent, the standby stayed connected without keeping up, and commits waited up to two minutes
  for it. Now they stop waiting after about 10 seconds, as for a standby that is gone, and wait again
  once it keeps up. This is for every PostgreSQL with a standby, with automatic takeover or without.
- **The agent asks its own server's database whether the standby follows**, never the one that the
  database's name leads to, which after a takeover is on another server.
- **A cron job's deployment says that it is live.** Its "Deployed" notification and webhook never came, and
  the commit on GitHub, GitLab or Gitea stood at "Building".
- **Which URL? takes web addresses only.** `ftp://…` was read as `https://ftp://…`. Headers pasted with the
  line ends of Windows are coloured like any others.
- **A PostgreSQL import brings the source's roles whatever its superuser is called.** From PostgreSQL 16
  on, one role being a member of another stopped the import when the two databases' users had different
  names.
- **A mistake in a Compose file is named as what it is** when a variable of the file has no value yet: it
  used to ask for the value.
- **Activity no longer names the image that sends a cron job's request.** It is Servera's own.

### Upgrade notes

- Nothing to do. You will see a user `servera_reader` in your databases; if you remove it, the next
  read-only query makes it again.

## v0.1.0-rc.49 (2026-12-24)

### Added

- **Cron jobs that call a URL.** + → Cron Job takes a URL: say when, and Servera sends the request,
  without a function or an image. It is a `GET` unless the menu beside the URL says otherwise. Headers, a
  body, retries and a timeout are in the service's settings, and tokens can stay in its variables. Each
  run shows the answer, and **View Log** leads to the beginning of a long one. In a pull request preview
  it is sent only with Run Now. `servera add --url … --cron …` and the MCP tool `create-service` make one
  too, in the environment you name or are linked to ([guide](docs/guides/cron-jobs.md#requests)).
- **A schedule from the start, from a terminal too.** `servera add` with `--cron`, and `create-service`
  with `cronSchedule`, put a repository or an image on a schedule, deployed in that one environment.
- **Huginn template.** Agents that watch websites, feeds and APIs and act on what they find, in one
  step: Huginn with its workers on a Postgres of its own. Its admin gets a generated password, and
  its sign-up page asks for a generated invitation code.
- **code-server template.** VS Code in the browser in one step, with a terminal and a home folder
  that stays, to write and run code from any machine. It asks for a generated password.
- **Docling Serve template.** PDF, Office and HTML files turned into Markdown or JSON for LLMs in one
  step, for Dify, Langflow, n8n or your own code, with a page to try it on. Every conversion asks for
  a generated key.
- **PhotoPrism template.** A photo library with search, faces and places in one step, for the photos
  you upload from the browser or over WebDAV, on a MariaDB of its own. Its admin gets a generated
  password.
- **Cap template.** A CAPTCHA of your own that checks visitors with a proof of work instead of
  pictures, in one step: Cap with its Valkey, and its dashboard behind a generated key.

### Changed

- **Code is coloured wherever you write or read it.** Commands, headers, request bodies, SAML metadata and
  Mongo filters have the colours of the Compose editor, and so do variable values, the output of cron
  runs, the changes before a deploy and the commands to copy. A reference stands out in a value, and
  one that leads nowhere is underlined. **Edit as Text** for variables has its colours back.
- **`servera config apply` deploys a new kind of source.** When a file turned an image into a repository,
  or the other way round, the old one was deployed again. The new one is now.
- **A function an agent starts as a cron job runs in one environment.** `create-function` with the `cron`
  starter deployed it in every environment, and the job did its work in each.

### Fixed

- **A very long line no longer ends the output.** After a line of more than 1 MiB, a cron run, a
  pre-deploy command and a deployment's live logs showed nothing more.
- **Cron jobs and pre-deploy commands reach a database on another server.** On a server where nothing
  else of their environment ran, they could not find its other services by name, and failed with
  "could not resolve host" or the like. Such a server now knows them before the command starts.
- **A Compose file is imported whole or not at all.** When a service had a setting Servera refuses,
  such as an image ID as its image, the import ended in "Servera could not do this" and left the
  services before it behind. Every service is checked first now, and the answer names the one and why.
  Reported by Eren Çakar (@sudoeren).

## v0.1.0-rc.47 (2026-12-23)

### Security

Two weaknesses of medium severity, both reported by Eren Çakar (@sudoeren). Both need an account on
the installation.

- **An import from Railway checks its domains.** A custom domain that came with a project was stored
  without the checks of one added by hand, so a member could hold names under the installation's own
  domain. It is left out now, and the import says why. Domains of earlier imports are not touched.
- **No token outlives the one that made it.** A token with an end could make another one without. It
  now gives no more time than it has left itself. `servera token create` and the activity log say
  when a new one ends. Tokens that exist already are not touched.

## v0.1.0-rc.46 (2026-12-23)

### Security

Update soon if people you do not fully trust have an account on your Servera. All five weaknesses were
found and reported by Eren Çakar ([@sudoeren](https://github.com/sudoeren)). Thank you!

- **Importing a Compose file opens no other file.** A member could have a Compose file read files on
  the server Servera runs on, and with them Servera's own secrets. Files named by `label_file`, or by
  `extends` with a `file`, are left out now, and the import says so.
- **A server obeys only its own Servera.** While Servera restarted, a service named like one of its own
  containers could be taken for it, by its servers and for visits to the dashboard, which could give its
  owner the whole server. Those names are refused now, a server finds Servera's containers without going
  by name, and Servera proves itself before the server says or does anything.
  ([details](docs/adr/0117-the-agent-knows-its-control-plane.md))
- **A service runs no image that another one built.** Naming its ID, or adding a digest to its name, was
  enough.
- **A build cache belongs to one service.** A Dockerfile could be written so that it used another
  service's cache mounts, and so changed what that one builds. The layers of build commands are kept
  apart too.
- **A deactivated account is out at once.** It could still open Team only domains for up to a week, and
  a shell it had open stayed open. Both end now, also with signing out and with a password reset. A
  connection that a page of such a domain already has open lasts until it is closed.
- **An upload to a service has to be a `.tar.gz`.** Anything else is refused at once.

**After the update,** if you share your installation with people you do not fully trust, replace its
secrets with the new command below, and make your API tokens again.

### Changed

- **Team only domains ask for a sign-in as often as the dashboard does.** For people who sign in through
  an identity provider that is every day instead of every week. Signing out of the dashboard also ends
  their sign-in on those domains.
- **A service whose image is an image ID needs a name.** With `sha256:…`, or the digits `docker images`
  prints, as its image it keeps running, but cannot be deployed, and none of its settings can be saved,
  until its image is a name such as `nginx:1.29`.
- **The first build of each service takes longer.** Every cache mount of a Dockerfile starts empty, and
  every build command runs once more.
- **Servera's own names are taken.** A new alias such as `servera-server` is refused. An older service
  with such a name answers at `<name>.servera.internal` only. If the upgrade names one and nobody you
  know made it, read
  [A service with one of Servera's names](docs/guides/upgrading.md#a-service-with-one-of-serveras-names).
- **Moving to a mirror is decided on each server.** Name it in `SERVERA_UPGRADE_REGISTRY` there before you
  upgrade from the dashboard ([Private images](docs/guides/upgrading.md#private-images)).
- **Servers that reach Servera over `http://`** should get a new token after the update, unless you trust
  the network between them ([guide](docs/guides/upgrading.md#upgrade-the-other-servers)).
- **A Compose file's port ranges** may name 65,536 ports together.

### Added

- **New secrets for the installation.** After a lost laptop with a copy of `.env`, or when an
  administrator leaves, `sudo /opt/servera/rotate-secrets.sh` on the server Servera runs on replaces
  the secret key, with everything that is encrypted with it, the password of Servera's database, the
  server's token and the storage's tokens. It can sign everyone out too. Your apps keep running, and
  the dashboard is away for about a minute. What is left for you to change, it lists at the end.
  ([guide](docs/guides/disaster-recovery.md#replacing-the-installations-secrets))
- **IT-Tools template.** A toolbox for developers in one step: encoders, converters, generators,
  network calculators and more. Every tool runs in the browser, so there is no account, and nothing
  typed into it reaches your server.
- **Hasura template.** Instant GraphQL and REST APIs over a Postgres database, with permissions and a
  web console, in one step: Hasura's open-source engine on a Postgres of its own. The console and
  the API ask for a generated admin secret from the first start.
- **OpenList template.** Your cloud drives in one file list and over WebDAV: S3, Google Drive,
  OneDrive and many more, a Servera bucket among them. Its admin is created with a generated
  password before it serves, so its setup page is never open to strangers.
- **RSSHub template.** RSS feeds for thousands of sites that do not offer one, to read in the Miniflux
  or FreshRSS template, in one step: RSSHub with its cache, and a browser inside for the sites that
  need one. Feeds ask for a generated key, so strangers cannot use your instance.

### Fixed

- **Twenty template: the invite link is off however the first start ends.** When the container
  stopped at one moment of its first start, the workspace's public invite link stayed on, and anyone
  who had the link could join. The link is now turned off before the workspace becomes active. For a
  Twenty you already have, look under Settings → Members: the link should be on only if you turned
  it on.

## v0.1.0-rc.45 (2026-12-23)

Servera can move to another server, and from your own computer to one, with its address.

### Upgrade notes

Nothing to do.

### Added

- **Move Servera to another server.** The dashboard, its accounts, secrets and buckets no longer
  stay on the server you installed first: **Move Servera Here…** in another server's menu takes them
  there. Your apps keep running and every address keeps working. The dashboard is away for a moment,
  some 15 seconds in our tests plus the time the last copy takes. If anything fails before the new
  server takes over, Servera goes on where it was.
  ([guide](docs/guides/servers.md#moving-servera-to-another-server))
- **From your own computer to a server.** An installation on your computer or behind a Cloudflare
  Tunnel can add a server by its public address, with nothing opened on your router. Servera moves
  there, your projects follow, and your free `servera.run` name stays the same. A private
  installation is open to everyone at that name from then on. On a Mac this needs the newest Servera
  for Mac. ([guide](docs/guides/your-own-computer.md#from-your-computer-to-a-server))
- **Empty a server in one go.** **Move Services…** takes the services with data along too, one after
  the other, and shows how far it is. What cannot move keeps running, with the reason beside it.
  ([guide](docs/guides/servers.md#emptying-a-server))
- **What still leads to the old server.** After a move its page lists the names that still lead
  there, with the record each one needs. With a Cloudflare token, Servera can change those at
  Cloudflare for you. Once nothing needs the server any more, the page offers to remove it.

### Fixed

- **`http://` addresses under a free name.** On an installation that uses only its `servera.run`
  name they showed "nothing is here", also for apps that run. They go on to `https://` now.
- **A server that restarts while Servera is away** gets its connections to the other servers back at
  once. Before, it had none until Servera was back.
- **Two updates at the same time.** An update started by hand on a server no longer runs beside
  another one.
- **A move between servers that do not reach each other** no longer stops a service with data. It says
  which server's firewall has to let in UDP 51820.
- **A certificate that is not renewing** at an address Servera gave you was listed as an address that
  does not answer.

## v0.1.0-rc.44 (2026-12-23)

Connecting GitHub works again on new installations.

### Upgrade notes

Nothing to do. A GitHub App you have connected already keeps working as it is.

### Fixed

- **Connecting GitHub.** GitHub refused to create the app with "Invalid GitHub App configuration …
  Default permission records resource is not included in the list", on every installation that
  connected GitHub for the first time since v0.1.0-rc.17. If you use GitHub for signing in, the app needs
  one permission added on GitHub; the steps are where you add it, and in the
  [guide](docs/guides/sign-in.md#github).

## v0.1.0-rc.43 (2026-12-23)

What runs on your own computer can open to everyone, at an address you already have.

### Upgrade notes

Nothing to do.

### Added

- **Publish what runs on your own computer.** A private installation (**Use This Mac** in Servera for Mac)
  has a **Publish…** button in Settings → Domains and at every app's addresses. It opens the dashboard and
  all apps to everyone at the free name you have, such as `k7f3q.servera.run`: no domain, no server and
  nothing to open on your router, only a free Cloudflare account. A domain of yours at Cloudflare works
  too. Visitors come through your own account, and nothing passes through ours. **Stop Publishing…** puts
  everything back. ([guide](docs/guides/your-own-computer.md#publish-it))
- **Immich template.** A photo and video library with backup from your phone, albums, sharing,
  faces, places and smart search, in one step: Immich with its machine learning service on
  Postgres with pgvector and Redis. Its admin is created with a generated password before Immich
  serves, so its sign-up page is never open to strangers.
- **AFFiNE template.** Docs, whiteboards and databases in one workspace, a Notion and Miro
  alternative, in one step: AFFiNE on Postgres with pgvector, Redis and a bucket for its uploads,
  with its admin created with a generated password before it serves, so its setup page is never
  open to strangers.
- **Twenty template.** An open-source CRM with custom objects, workflows and an API, in one step:
  Twenty and its worker on Postgres and Redis, with its files in a bucket. Its server admin and
  workspace are created with a generated password before it serves, so no stranger can sign up
  first.

### Changed

- **A private installation says what its `servera.run` name is.** It looked like an address that is open
  already. You see the address that opens on this computer, and which one opens when you publish.

### Fixed

- **Buckets answer in an installation behind a Cloudflare Tunnel.** Their address had no record, and links
  to pages and files said `http://` where they are `https://`.
- **Renaming a service no longer breaks what refers to it.** `${{api.PORT}}` in another service's
  variables kept the old name, and its next deployment got an empty value. References now follow the
  new name everywhere in the project, and nothing has to be deployed for it. References that were left
  behind by an earlier rename are marked in amber on the Variables page: press the button beside them.
- **No false alarm about your addresses after an upgrade.** The list of what needs you could say that
  addresses do not answer any more, though they did: one check made while Servera was still starting
  was enough. An address is now looked at again every minute, and named once it has not answered for
  five.
- **Visitors are not refused while the agent starts.** When an upgrade also restarts the edge, the
  first https visit to an address could be refused for a few seconds. It now waits for the agent
  instead, which leaves the moment in which the agent's container is replaced.

## v0.1.0-rc.42 (2026-12-22)

A new dashboard, a check of every new version before it goes live, one list of everything that needs
you, and a way back for a week from every delete.

### Upgrade notes

- **What you delete keeps its space on the disk for a week.** If a disk is nearly full, set
  `SERVERA_KEEP_DELETED` in `/opt/servera/.env` before you update: `24h` keeps a day, `0s` nothing.
  ([guide](docs/guides/deleted.md#how-long))
- **Only a project admin can lower what backups keep, or change what a database runs.** A script or
  an agent that did it with a member's token needs one that an admin makes, with **Full**.
- **The tokens you have stay as they are, and do not ask first.** To have your agent ask, sign its command
  line in again (`servera login`), or choose **Ask First** in its menu under **Agents and Tokens**. A new
  token made in the dashboard starts with **Deploy**; what it was until now is **Same as yours**.
- **A new notification channel is told only of problems.** The deployments that go well come with
  **Everything**. The channels you have stay as they are.
- **An app from an image that declares its data folder gets a volume there** with its next deployment, when
  it never had one. The volume is empty. What the container holds now is not in it: copy out what you need
  first (`servera service files download`).
- **Updating restarts the edge once on each server**, for its new image.

### Added

- **Drop a folder, and it is online.** Drag a project's folder or a `.zip` anywhere onto the dashboard, or
  choose **+ → Folder**. Servera says what it is, makes the database it needs with its tables, its
  secrets and its address, and asks only for what nobody else can know. Everything is made, or nothing.
  A folder's `.env`, keys and `node_modules` stay on your computer; the same folder again is a new version.
  `servera up` in a directory that is not linked and the `deploy-directory` tool do the same.
  ([guide](docs/guides/drop-a-folder.md))
- **A new dashboard, with one thing on screen at a time.** A project's card opens into its map, a
  service's card into its page, and Back or Escape takes you out again. What is well is quiet, a row
  keeps the rest in its menu, and Search (⌘K) finds every setting. The Mac and the iPhone app have the
  same pages in the same words, and a first visit loads a third of what it did.
- **The first visitor of every deploy is Servera.** Before a new version goes live, Servera opens the
  pages your visitors open, on it and on the version that is running, and compares. When one that worked
  is broken, or shows a secret, visitors keep the version they had, and you read which page it is and
  what the app printed. **Deploy Anyway** is there when you know better.
  ([guide](docs/guides/first-visitor.md))
- **Ask first.** What would lose data or open it to strangers waits for your yes when an agent or a script
  asks for it: deleting a database, a volume or a project, restoring over data, SQL that writes, opening a
  database to the internet, keeping fewer backups. The question comes to your phone and the dashboard, with
  what Servera measured, and the command goes on by itself after you allow it. A yes can be taken back.
  ([guide](docs/guides/ask-first.md), which also says what it does not stop)
- **An agent on one project.** Signing in with `servera login` in a project's folder can be for an agent that
  sees only that project, for 30 days. The Activity Log says which agent did what, and who answered it.
- **Put back what was deleted.** Projects, environments, services and volumes are kept for a week,
  with their data, domains and ports, so deleting no longer asks you to type a name. **Put Back** is in
  the message after a delete, and later under **Recently Deleted** on the Projects page, in
  `servera put-back` and for agents. ([guide](docs/guides/deleted.md))
- **Undo for dropped tables.** A `DROP SCHEMA` in the wrong window, a migration tool pointed at production, a
  `TRUNCATE`: Servera notices within about two minutes, says when it happened and what else ran then, and opens
  the tables again in a copy beside the database, as they were right before. From there they go back into the
  live database, all or nothing. For Postgres with point-in-time recovery, without anything installed in it.
  `servera db missing` lists them, and agents can see and open them too. ([guide](docs/guides/lost-tables.md))
- **One answer to "is everything fine?"** One list has what needs a person: a service that is down, a
  domain that does not open, a disk that will be full on Thursday, a backup that failed. Each row leads
  to where it is mended, and leaves by itself. `servera status` shows it in any folder.
  ([guide](docs/guides/needs.md))
- **Sign in with a passkey.** A fingerprint, a face or a PIN instead of the password and the code: the browser
  suggests it in the email field. Add one in Settings → You. Your password stays.
  ([guide](docs/guides/account-security.md#passkeys))
- **Projects you recognise by their shape.** A project's card is a small picture of its map. On the map,
  a light travels around a service that builds, with the time beside it, and a card shows the requests
  of the last hour as a pale shape.
- **One + starts everything.** It takes a repository's link, an image's name, a `docker run` line, a
  Compose file or a word such as "wordpress", and opens with ⇧⌘K too.
  ([guide](docs/guides/new-project.md))
- **A private installation.** `install.sh --private` installs Servera for one computer: apps open there
  under `.localhost`, and nothing is reachable from outside until you publish. Servera for Mac runs your
  projects on the Mac itself with it.
  ([guide](docs/guides/your-own-computer.md#servera-on-a-mac-without-a-server))
- **Servera can update itself.** Settings → Updates → **Update automatically** gives it days and hours. In
  them it installs the fixes of the version you run, with a backup first, and waits for a build, a
  backup or a move. A release that asks something of you waits for you.
  ([guide](docs/guides/upgrading.md#let-servera-update-itself))
- **Your visitors see a page, not an empty window.** When an app does not answer, the visitor's browser
  says so in one sentence, without Servera's name, and opens the app as soon as it answers. Crawlers and
  monitors are told when to come back. ([guide](docs/guides/domains.md#when-the-app-does-not-answer))
- **Stop a cron run that hangs.** While a job runs, **Run Now** is **Stop Run**; `servera cron stop` does the
  same. The schedule goes on. ([guide](docs/guides/cron-jobs.md))
- **A cron job in your own time.** **+ → Cron Job** reads `weekdays at 8` by your own clock, and asks
  for the command when what runs is an image. ([guide](docs/guides/cron-jobs.md))
- **Alerts can be edited.** One without a name is called by what it watches for ("CPU above 80%"), and a
  service says so when nobody would hear its alerts. `servera alert` is the new name of
  `servera monitor`, which still works. ([guide](docs/guides/alerts.md))
- **A database can run another image.** Your own build with other extensions, for example: it is in the
  menu of its image, in the database's Settings under Advanced.
  ([guide](docs/guides/databases.md#custom-images))
- **Who to sign in as after deploying a template.** The service's Overview has the first user, the page and
  the password to copy. ([guide](docs/guides/template-sign-in.md))
- **A terminal you can use on a phone.** A row above the keyboard has Escape, Tab, Control and the arrows.
  A screen reader can read its lines, and a service that sleeps stays awake while it is open.
- **An image brings its volume along.** An image that says where it keeps its data, such as Uptime Kuma,
  gets a volume there with its next deployment, backed up like any other. Until now every deployment
  emptied it. ([guide](docs/guides/volumes.md))
- **A name after a command** is the service it is about: `servera restart api`, also for `down`,
  `redeploy`, `service delete` and `project delete`. The first characters of an ID are enough.
- `servera backup download` writes a backup's file, and takes a broken connection up where it broke.
- `--skip-final-backup`, and `skipFinalBackup` for agents: delete a database that can no longer be backed
  up, as the dashboard can.
- **A new token for a Git server**, before the old one expires: **Replace Token…** in its menu under
  Settings → Sources. Its webhooks and workspaces stay. ([guide](docs/guides/git-servers.md))
- **Remove the email server** at the foot of its dialog, once no channel sends emails.
  ([guide](docs/guides/alerts.md#the-email-server))

### Changed

- **Settings have one form.** Servera's own have seven panes, a project's look the same, and a service's
  are one page. A field saves when you leave it, and old links lead to where things are now.
- **What waits for a deploy is one pill.** It is the same on the map and in a service: "2 changes",
  Review, Deploy. Review shows what runs now beside what will, and puts back a single change.
  ([guide](docs/guides/changes.md))
- **The map answers a mouse, a finger and the keyboard.** A right-click, or a finger held down, opens what
  can be done to a service. The arrow keys go from card to card, and Enter opens one.
- **A service that answers is Online, whatever came after.** When its last deployment failed it says
  "Online · last deployment failed", and one you stopped says Stopped, not Down. A crashed preview no
  longer makes its project look broken, and a project with a stopped service says "2 of 6 online".
- **A deployment is called by what it changed.** Where the code is the same it says "Port 9999" or
  "GREETING added". A failure is red only until something newer is live, and one that is queued says
  what it waits for. ([guide](docs/guides/deployments.md))
- **Logs are the lines and little else.** They are as wide as the window, and the same in a project and
  in a service. They follow by themselves and stay where you read. A line opens beside them with what
  came before and after it, and **Download…** takes the whole search. ([guide](docs/guides/logs.md))
- **Observability is now Health, and draws itself.** Requests, response time, CPU and memory have a line
  per service, with what fails above them and who changed what below. What you arranged there is kept.
  ([guide](docs/guides/observability.md))
- **Domains are checked every ten minutes.** It was every six hours. One without a DNS record is no longer
  said to work, and one that lost its record is told apart from one you have not set up yet. New
  addresses carry the name a project has now. ([guide](docs/guides/domains.md))
- **Agents, terminals and tokens are one list.** It is under Settings → You → Agents and Tokens, with when
  each was last used. **Copy Prompt** sets up any agent in one paste. ([guide](docs/guides/agents.md))
- **People and their invitations are one list.** How they sign in and the Activity Log are under it. An
  invitation that could not be mailed says so. ([guide](docs/guides/workspaces.md))
- **The pages you come in by ask for less.** They say what is wrong at the field it is about, and show
  the password while you type it. If you lost it, the page has the command that opens the account again.
- **An email server and a webhook are tried before they are saved.** An answer such as "Google refused
  the sign-in" says what to do.
- **`servera redeploy` waits until the deployment is live.** It exits with 1 when it is not, and
  `--detach` returns at once. The agent tools that deploy wait too, for up to 50 seconds.
- `servera templates` lists what the dashboard offers, apps and databases, with the command that adds it.
  Its `--json` has other field names than before; every other command keeps the ones it had.
- **The command line, the messages and the guides speak as the dashboard does.** A deployment is Live, not
  `active`, a server is no node, and a failure says "It was not running on its server" instead of what
  Docker answered. Old command names still work.

### Fixed

- **A PostgreSQL database that took no writes after a rebuild or an upgrade broke off.** When the connection to
  its server dropped or Servera restarted meanwhile, the database stayed read-only for good and was said to run
  as before. It takes writes again as soon as it can be reached, and until then it says that it does not.
  ([guide](docs/guides/databases.md#rebuilds-another-image-major-or-sorting))
- **A test restore that was broken off said that the backup could not be restored.** When the connection to its
  server dropped or the agent restarted, a good backup was called broken, and the next test came a week later.
  Nothing is said of it now, and it is tried again within the hour.
- **A service that stayed down after a move broke off.** When its server was away for more than five minutes,
  nothing started it again, and the move said that it ran. It starts now as soon as that server is back. The
  same goes for what was stopped for a deployment that failed.
- **A service that did not start on the server it was moved to stayed down** when Servera had restarted
  meanwhile. It goes back to the server it came from, as it does without a restart.
  ([guide](docs/guides/servers.md))
- **Finish could delete the data a rebuilt PostgreSQL database was about to start on,** when Put Back had been
  tried and had failed. It is refused then, until the old data is put back.
  ([guide](docs/guides/databases.md#rebuilds-another-image-major-or-sorting))
- **A takeover that broke off could not be completed.** When the connection dropped just after the standby was
  promoted, trying again failed with "recovery is not in progress", and the database stayed down.
  ([guide](docs/guides/high-availability.md))
- **A server that was cut off for a moment no longer holds up the others.** A job sent to it at that moment
  reached nobody and was waited for: up to ten minutes for the archive that recovery to a moment needs, for
  every database, and a build stood still. It is now sent again as soon as the server is back.
- **With seven tabs open, nothing loaded any more.** Every tab kept a connection for its live updates, and
  a browser has six for one address. Now only the tab you look at keeps one.
- **An open page showed everything as fine** while Servera did not answer. It says so within a second or
  two, and catches up when Servera is back.
- **Two services whose names begin with the same 20 characters**, such as two databases restored beside the
  same one, took each other's private address over and over, and neither could be reached for long.
- **No visitor's request is lost to a deploy.** Each time the edge loaded its routes, with every deploy
  and every domain, a busy server dropped a few requests that had just arrived.
- **The command line stopped, restarted or deleted the wrong service.** A name after a command that did not
  expect one was ignored, and the linked service was meant. It is taken as the name now, or refused.
- **A program that prints a zero byte no longer leaves things unfinished:** a deployment that never ended, a
  cron run that ran for ever, and logs of other services that were lost with the line.
- **`servera logs` marks what the dashboard marks,** as an error or a warning, and keeps a stack trace whole
  when another service wrote in between. `--json` says the level of each line.
- **An app that closes well stayed down after its server was restarted,** when its restart policy was On
  failure: Docker starts only what ended with an error. It comes back with its server now. A job that had done
  its work is no longer called crashed after a restart, and a web app that ended by itself is no longer called
  online.
- **A function answered 502 for minutes after an update of its server,** until another service's image had
  been pulled, and one that slept meanwhile did not wake.
- **A restore could fill the server's disk**, and with it stop every database there; so could the weekly test
  restore. Now one that does not fit is refused, and one that turns out larger is stopped in time.
- **A large backup made from the command line** was broken off after ten minutes, or when a proxy gave up
  waiting, and one that failed was said to be "Backed up". Backups, restores and test restores now go on
  by themselves, and the command says how they ended.
- **A restore could run more than once.** The dashboard kept its request open until the data was back, and a
  browser sends a request again by itself when its connection breaks: the backup was put back a second time,
  over what had been written since. It is now asked for once and followed to its end, an import too.
- **A deployment was called Live a moment before its address led to it,** so Open could still show the
  version before.
- **A build that finds the disk full says so,** and leads to the servers, instead of "closed pipe".
- **Two services of a project with one name.** The command line and agents took the first. A name that is
  taken is refused, and between two that share one already you are asked which.
- **A container that Docker could not start** made its deployment wait for minutes and then blamed the
  app's health. It fails at once and says what Docker said.
- **Live while the address still showed the version before.** A deployment is Live once its address leads to
  it, so what you open then is the new version.
- **A server that kept what was so before.** When two things changed at the same moment, a server could be told
  the older state last, and an address went on leading to the version before until something else changed.
- **An app without an address** when it needed a while before it answered for the first time.
- **An app that listens on another port** than its address leads to says so on its Overview, with the port it
  does listen on, and **Use Port 3000** mends it.
- **Put This One Back** takes back the variables and the saved settings too, so the next deploy does not
  undo it. It asks first when changes wait.
- **A cron schedule** applies with a deploy, as every other setting does.
- **Two people in one function's code** no longer overwrite each other: whoever saves second sees both.
- **Deploy** waits for a field that is still being saved.
- **A bucket said Online while its storage did not answer.** It says that it cannot be reached, or that the
  storage no longer has it, and the list of what needs you leads to it. ([guide](docs/guides/buckets.md))
- **Shared variables that a service receives** are named in the service's own list too, in its last row.
- **A bucket that could not be created** says why, instead of Creating for ever.
- **A cancelled or skipped deployment** no longer hides why the one before it failed, or how to start a stopped service.
- **An image's update window** no longer stays behind when the service gets another source.
- **A database that stayed down after its server restarted.** While it was stopped, another service
  could be given its address, and it then never started again ("Address already in use"). It now
  takes a new one by itself.
- **The installer stopping at its first question on Ubuntu 26.04.** With `curl … | sudo bash`, Ubuntu's
  new `sudo` froze it after the first answer.
- **Healthy lines in red.** Whatever a program wrote to its error output counted as an error. A line now
  has the level it gives itself, and plain lines that are already kept are corrected once.
  ([guide](docs/guides/logs.md#levels))
- **Moves between servers that failed or hung.** A dropped folder with a volume can be moved, a failed
  move can be tried again, and Postgres keeps its start options. A move, build or backup no longer
  waits for hours when the connection dropped, and one whose target has no room is refused before
  anything stops.
- **Deployments that failed without a reason.** A wrong port, a tag that does not exist, Docker Hub's
  pull limit and a full disk are each said in a sentence. One that was cancelled or overtaken is not listed as failed,
  one that needs no build does not wait behind builds, and those beyond the first hundred can be
  reached.
- **Changes that nobody was told of.** Setting the overlap to 0, letting a function scale to zero and adding
  a volume to a running service now wait for a deploy like any other change, and can be discarded.
- **Settings that undid each other.** When two people change one service at the same moment, both changes
  stay, and adding an extension to a PostgreSQL database no longer turns its connection pooling off.
- **Pages that hung while Servera or the network was away.** The dashboard says that it cannot reach
  Servera and opens the page when it is back. What you press without a network is refused at once,
  not done hours later.
- **Zeros that were not measured.** Figures nobody knows are a dash, charts leave a gap, and requests are
  no longer counted from 0 again when a server's agent restarts.
- **Environments with the same name, or that could not be deleted.** A name that is taken is refused, and an
  environment whose database cannot be backed up asks once more and goes.
- **Images of deleted services that stayed on the server for good.** They go with the service now, and removing
  a server says which backups go with it.
- **An update check that failed, but read as up to date.** It says that it failed.
- **A service that stayed down after its server was lost,** because a deployment on its way at that moment
  failed. The version before runs again on the servers that are left then.
- **A deployment that stayed on Starting for good** when Servera's own database was away for a moment.
- **Back Up Now for Servera itself** goes on when the page is closed, and is on the list when it failed.
- **An app that stayed frozen or stopped after a volume's backup or restore,** when Servera on its server was
  stopped or the power went meanwhile. It goes on by itself now, with what its volume held before or with all
  of the backup.
- **A volume restored a second time, or deployed to, while a restore of it was at work** could end up with a
  part of the old files and a part of the new. Both wait for the restore now.
- **An app that is paused for its volume's backup** stayed paused while the backup was uploaded
  off-site. It goes on as soon as the copy is made.
- **A cron run or a pre-deploy command that was still at work when Servera restarted,** or lost its server for
  some minutes, was killed half-way and started again from the beginning. It works to its end now: a run that
  comes due meanwhile is skipped, and a deploy waits for it.
- **A cron run that a restart of Servera lost sight of** pointed to a log that does not have its end. It says
  that nobody knows how it ended.
- **An update waits for a cron run**, which it would have broken off, and two presses start only one update.
- **A server that did not follow an update** was counted like one that did. Its reason is there while the
  others go on.

## v0.1.0-rc.41 (2026-12-21)

The network between servers comes up on Ubuntu 26.04 with a new Docker.

### Fixed

- **The network between servers on Ubuntu 26.04 with a new Docker.** From Docker 29.10.2 on, Ubuntu's
  AppArmor rules also apply inside containers and kept Servera from setting its WireGuard key: a new
  installation, or one whose Docker was updated, could not connect a second server.

### Changed

- The installer says when a free name is given to a machine behind a router, where it opens from
  outside only with TCP 80 and 443 forwarded.

## v0.1.0-rc.40 (2026-12-21)

A server without a domain gets a free name.

### Added

- **A free name for a server without a domain.** Press Enter at the installer's first question (or
  pass `--free-name`) and the server gets a name under `servera.run`, such as `k7f3q.servera.run`:
  the dashboard there, apps at `<service>-<project>.k7f3q.servera.run`, one certificate for all of
  them. It renews itself and follows the server's address; Settings → Domains moves to a domain of
  your own whenever you like.

### Upgrade notes

- The edge image goes to `2.11.9-3` (the acme-dns module): upgrading restarts the edge on each
  server once.

## v0.1.0-rc.39 (2026-12-21)

WebSockets stay open through deploys, and the next release is always offered.

### Fixed

- **No Upgrade button while a server lagged behind.** When the last upgrade left one of the other
  servers on the old version, Settings → Updates showed only "Not every server runs" and offered no
  way to the next release. The next release now shows with its Upgrade button, which moves the
  server left behind too.
- **WebSockets cut by every deploy.** Changing any route (a deploy, a domain added, a server going
  offline) reloads the edge, and Caddy closed every WebSocket through it: other servers' agents, the
  dashboard's live logs and your apps' own connections. They now stay open. A connection ends only
  when its own address loses access (the domain is removed, moved to another service or put behind
  sign-in), and then server-sent events and long requests end too, which before ran on.

### Upgrade notes

- The edge image goes to `2.11.9-2`: upgrading restarts the edge on each server once, which drops
  open connections for a few seconds.

## v0.1.0-rc.38 (2026-12-21)

The installation's domains can move, from the dashboard or the installer.

### Added

- **Moving to another domain.** Settings → Domains changes the dashboard's address and the domain apps
  get their names under. The new names are checked until they answer here, then one step switches:
  every app address follows, the old names keep answering until you retire them, other servers
  reconnect at the new address on their own, and a list says what still names the old addresses.
  Move Back undoes it until then. Running the installer with other domains starts the same move.

### Fixed

- **Other servers reconnecting slowly after a deploy.** A deploy reloads the edge's routes, which
  closes every WebSocket through it; a server's agent then waited longer after each one, up to half
  a minute. It now comes back at once when the other side closed the connection on purpose.
- **A server's upgrade failing on a passing network hiccup.** A server whose network or DNS was
  not working for a moment, such as a laptop that had just woken or changed Wi-Fi, gave up at once
  with "no such host". It now tries again for about a minute and a half, and says plainly that it
  could not look up the registry and why that may be.
- **"Not every server runs" staying after they all did.** When a server left behind by an upgrade
  was upgraded afterwards (Upgrade Servers, or `upgrade.sh --agent-only`), Settings → Updates kept
  the warning. It now goes once every server runs the version.
- **`servera domain status` mixing two views.** It printed the installation's verdict and this
  computer's own DNS lookup as one list, so a new domain the installation saw live could read as
  broken while the computer's resolver still remembered it did not exist. The two are now shown
  apart, with a note when only this computer has not caught up.

## v0.1.0-rc.37 (2026-12-21)

The CLI looks like the dashboard in a terminal, and the installers open with the mark.

### Added

- **The CLI's screens.** In a terminal, tables line up whatever their colours, states read as a dot
  and a word, choices (`servera link`, environments, databases) are lists to move through and
  filter with `/`, and `servera up` shows its steps in place with the build's last lines, then where
  the service is live. Piped, with `--json` or `--ci`, the output is the plain text it was.
  `NO_COLOR` is respected; `SERVERA_THEME=light|dark` sets the palette.
- **`servera status` says where each service runs** when the installation has more than one server,
  and `servera node list` how each server is reached and its size.
- **`servera service move`** moves a service, and its data, to another server, with its steps and
  the copy's progress.
- **The installers open with the mark.** The server installer shows the dashboard's mark as a dot
  field beside what it is about to do, then one line per step with how long it took; what the
  commands print goes to `/var/log/servera-install.log`, and a failing step shows its last lines.
  It ends with the link that creates the owner account. The CLI installer has the same look.
- **Readable logs.** `servera logs` shows each line's time, marks errors and warnings read from the
  line itself, splits JSON lines into message and fields, and in a project with several services
  shows all of them together instead of asking for one. `--http` lines up its columns.

### Upgrade notes

- Nothing to do. Scripts that read the CLI's output keep getting plain text; `servera status`
  gains a SERVER column when there is more than one server.

## v0.1.0-rc.36 (2026-12-21)

`servera upgrade` no longer installs an older CLI.

### Fixed

- **`servera upgrade` going back.** Against an installation older than the CLI, it installed the
  installation's version, older, which may lack the upgrade command itself. It now upgrades only;
  going back takes `--version`, and `servera version` says when the CLI is the newer one.

### Upgrade notes

- Nothing to do.

## v0.1.0-rc.35 (2026-12-21)

Services can be created on the server you choose, such as your Mac, and the CLI shows when it is
behind and updates itself with `servera upgrade`.

### Added

- **A server from the start.** A service or a template's services can be created on a server you
  choose, such as your Mac: `servera add … --server <name>`, the MCP tools' `server`, or `nodeId` in
  the API. Ask an agent to set something up "on my Mac" and it runs there from its first deploy,
  never on another server first.
- **`servera upgrade`.** The CLI, and the MCP server it runs, updates itself to the version your
  installation runs, checked against the release's checksums. `servera version` shows both
  versions, other commands say once a day when the CLI is behind, and the MCP `whoami` tool tells
  agents. A CLI older than this release is installed once more with the installer first.

### Upgrade notes

- Nothing to do. Run `servera upgrade` (or the installer once, for an older CLI) to get the new CLI.

## v0.1.0-rc.34 (2026-12-21)

A move shows its steps: checking the target, backing up, stopping, and copying the data as it goes,
in the dashboard and the apps.

### Changed

- **A move shows its steps.** Moving a database or another service with a volume answers at once
  and goes on in the background, on its deployment, now in the status Moving: checking the target,
  backing up, stopping, and copying the data with how much of it is across, in the dashboard and
  the Mac and iPhone apps. Before, the Move button spun for minutes with no word of what happened.
  A service cannot be deployed while it moves.

### Upgrade notes

- Nothing to do. The copy's progress shows once the servers' agents are upgraded too.

## v0.1.0-rc.33 (2026-12-21)

Moving a database can no longer leave it stopped: the target is checked first, an old image of
Servera's own moves onto this release's, and a move that does not start goes back by itself.

### Fixed

- **Moving a database to a server that cannot run its image.** A move now asks the target for the
  image before it stops anything, and refuses with the reason when the target cannot run it. A
  database created while an installation was built from source runs an image only its first server
  has; moved to another server, or to a Mac, it now moves onto this release's image of the same
  PostgreSQL major, as Settings → Database → Update does. Before, it stopped, copied its data and
  then could not start, and stayed down.
- **A move that does not start goes back by itself.** If a service fails to start on its new server
  after its data was copied, it runs again on its old server with the data it had there, and
  moving it back by hand no longer needs it to be running.
- **Images on servers of different processors.** An image Servera built is copied only to servers
  of the same processor (a Mac is `arm64`, most VPSs `amd64`); elsewhere the same code is built
  again. An image with no build for a server's processor says so before it starts.

### Upgrade notes

- Nothing to do. The servers' agents report an image's processor once they are upgraded too.

## v0.1.0-rc.32 (2026-12-21)

Your own Mac can be a server in one click, previews can start their databases from a backup, six
new templates, and servers join pre-release installations again.

### Added

- **A Mac as a server, in one click.** In Servera for Mac 1.3, Servers → This Mac → Use This Mac
  makes the Mac a server of your installation, behind your router: choose its CPUs, memory and
  disk, and the app runs a small Linux VM for it, starts it when you log in and keeps the Mac awake
  while it serves. Move services to it; they answer on your domains through your public servers.

- **Previews can start their databases from a backup.** Under Settings → Previews, a project admin
  chooses, for each database of the base environment, a backup that new previews of pull requests
  from the same repository restore before their apps deploy, so migrations and reviews run on
  realistic data. Pull requests from forks always start empty, and the choice is in the audit log.

- **Apache Superset template.** Dashboards, charts and SQL exploration over your databases, in one
  step: Superset with its Postgres and Valkey, and its admin created with a generated password
  before it serves, so no one else can sign in first.

- **Outline template.** A team wiki and knowledge base with real-time editing, in one step:
  Outline on Postgres, Redis and a bucket for its files, signing in through your OpenID Connect
  provider (the Pocket ID or Keycloak template) or with emailed links. Its workspace is created
  before it serves, so no stranger can claim it.

- **Chatwoot template.** A shared inbox for website live chat, email and social messages, with a
  help center, in one step: Chatwoot and Sidekiq on Postgres and Redis, with attachments in a
  bucket, set up with its super admin's password generated, so its onboarding page is never open
  to strangers.

- **LibreChat template.** A ChatGPT-style chat for OpenAI, Anthropic, Google and many more
  providers at once, in one step: LibreChat on MongoDB with Meilisearch for search and its files in
  a bucket, set up with its admin's password generated and sign-up off, so no stranger can make an
  account.

- **Langfuse template.** LLM observability for the AI apps you run, with traces, evaluations,
  prompt management and costs, in one step: Langfuse with its worker, ClickHouse, Postgres and
  Redis, its files in a bucket, and its first user, organisation, project and API keys made from
  generated secrets, with sign-up off.

- **Penpot template.** Design and prototype as a team, in one step: Penpot with its exporter on
  Postgres and Valkey, with its files in a bucket, and its first profile's password generated, so
  no stranger can register or sign in first.

### Fixed

- **Adding a server to a pre-release installation.** The join command now names the installation's
  version. Without it the installer pulled `latest`, which only a stable release has, so a server
  added to a pre-release installation stopped at "cannot pull" before it joined.

### Upgrade notes

- Nothing to do.

## v0.1.0-rc.31 (2026-12-20)

A computer at home can be a server, or the whole installation through a Cloudflare Tunnel, and old
backups are pruned again.

### Added

- **changedetection.io template.** Watch web pages for changes and get notified by email, ntfy or
  a webhook, in one step: changedetection.io with a headless browser for pages that need
  JavaScript, and its sign-in password generated, so no one can read or change your watches.

- **Servers behind a router.** A computer at home or in an office (a mini PC, a Raspberry Pi, a box
  with a GPU, an Ubuntu VM on a Mac) joins your installation with nothing opened on its router:
  Servers → Add Server → Behind a router. It runs only the services you move to it, reached on their
  domains through your public servers; they wait for it while it is off instead of moving.

- **An installation with no public server.** `install.sh --tunnel` installs Servera on one machine
  at home, behind any router, with nothing opened: a Cloudflare Tunnel carries its traffic. Servera
  creates the tunnel and keeps a record for the dashboard and every domain in your Cloudflare zone.
  HTTP only; the apps domain must be a Cloudflare zone.

- **Servera on your own computer.** A guide for running it in an Ubuntu VM on a Mac (checked with
  Lima on Apple Silicon), a Windows PC or another Linux.

- **The Servers page shows a broken private network.** A server that has not reached another over
  the encrypted network for five minutes says which, so blocked UDP or a wrong join shows at once.

### Fixed

- **Scheduled backups past their retention are removed again.** Since v0.1.0-rc.4 every pruning
  run failed before removing anything, so old scheduled backups stayed on disk and off-site. A
  service's newest successful backup now always stays, however old, so backups that keep failing
  never leave a database with none.

- **A domain whose server is offline says so.** When every server running a service has been gone
  for a while, its domain answers at once with "503: the server running this service is offline"
  (and `Retry-After`), instead of trying for six seconds and returning an empty 502, or a 404 once
  the server was disconnected.

- **A server with history can be removed.** Removing a server that had run deployments failed with
  an internal error; its past deployments and the services' last place now forget it instead.

- **The installer prints the right address.** An installation with `--tls none` or a `.localhost`
  dashboard is shown as `http://`, not `https://`.

- **An image pull survives a short drop of the connection.** A deploy no longer fails with "agent
  disconnected" when its server's connection to the control plane drops for a moment while the
  image is pulled: the pull goes on and the deploy finishes once the server is back.

### Changed

- **Server notifications name the project.** "shop / web (production)" rather than "web
  (production)", since services of different projects often share a name.

### Upgrade notes

- **Old scheduled backups are removed after the upgrade.** Pruning has not worked since
  v0.1.0-rc.4, so the first run after upgrading removes every scheduled backup older than its
  service's retention (14 days unless set under the database's Backups), on the server and
  off-site. Each database keeps its newest successful backup either way. To keep older ones, take a
  manual backup or download them before upgrading: manual backups are never pruned.

## v0.1.0-rc.30 (2026-12-20)

Umami and Gitea start with their admin protected, and paired apps show their device's name.

### Fixed

- **Paired apps by their device's name.** Settings → Profile & security lists each paired app's
  device as "iPhone 17 Pro" or "Mac Studio (2025)" rather than "iPhone18,1" or "Mac15,14".

- **Umami and Gitea start with their admin protected.** Umami no longer starts with the account
  `admin` / `umami` that anyone could use: before it serves, `admin` gets the generated
  `UMAMI_ADMIN_PASSWORD`, and its image is pinned to Umami 3. Gitea's installer, which belonged to
  whoever opened the domain first, is locked: the administrator `gitadmin` is created with the
  generated `GITEA_ADMIN_PASSWORD`, and sign-up is closed. Existing installs keep the passwords they
  have.

## v0.1.0-rc.29 (2026-12-20)

People can show their own picture, a Plane template, and uploads build from the root directory.

### Added

- **Your own picture.** Upload one under Settings → Profile & security, on the dashboard or in the
  iPhone and Mac apps; it shows in place of your initials wherever you appear.

- **A service's root directory applies to uploads too.** A deploy from `servera up` or from a
  folder dropped on the Mac app builds from the service's root directory, so an app in a workspace
  builds with the whole workspace around it.

- **Plane template.** Project management with work items, cycles, modules, pages and views, in one
  step: Plane on Postgres, Redis and RabbitMQ, with its files in a bucket, set up with its instance
  admin's password generated, so its God mode is never open to strangers.

### Fixed

- **Moving from Railway says what its last step does.** A project with no custom domain has no
  traffic to switch: the step now reads "Stop Railway and copy a last time", and a project with no
  database either skips it and goes straight to removing the project on Railway.

- **Activity charts never stand empty.** A service that has nothing measured in the range yet now
  shows a flat line under CPU and Memory instead of an empty space.

- **A new domain shows as live soon after its certificate arrives.** A domain that already points
  here is looked at again every minute in its first hour, instead of every ten minutes, so
  "Waiting for certificate" gives way to the domain working within a minute or two.

### Changed

- **Only shared variables waiting to deploy.** When the only changes on the canvas are shared
  variables, the bar now says so: which ones, that every service gets them on its next deploy, and
  a link to Shared Variables beside Review. Discard All, which leaves shared variables as they
  are, is not offered then, and after a discard that leaves them the message says they stay.

## v0.1.0-rc.28 (2026-12-18)

A service can run as another user, in another directory, with more shared memory.

### Added

- **User, working directory and shared memory.** Settings → Deploy can run a service as another
  user (`1000:1000`, `node`), start it in another directory, and give it more than 64 MB of shared
  memory, which headless browsers need for large pages. A Compose file's `user`, `working_dir` and
  `shm_size` now carry over instead of being listed as not carried. The pre-deploy command and cron
  runs use the same settings.

### Upgrade notes

- Nothing to do. A server's agent applies the new settings once it is upgraded too.

## v0.1.0-rc.27 (2026-12-18)

Ten AI templates, Dify among them, and an S3 server in a Compose file now becomes a bucket.

### Added

- **Infisical template.** A secrets manager for teams and their apps, with environments, versioning
  and rotation, in one step: Infisical on Postgres and Redis, set up with its super admin's
  password generated, so its setup page is never open to strangers.
- **Snipe-IT template.** IT asset management for hardware, software licences, accessories and
  consumables, and who has them checked out, in one step: Snipe-IT on MariaDB 11.8, set up with its
  first superuser's password generated, so its setup wizard is never open.
- **Node-RED template.** Low-code automation that wires devices, APIs and online services
  together as flows, in one step: Node-RED with its flows on a volume and its editor behind a
  sign-in with a generated password from the first start.
- **Apache Answer template.** Q&A for a team or a community, with questions, answers, tags, votes
  and reputation, in one step: Apache Answer on Postgres, installed with its first admin's password
  generated, so its install wizard is never open.
- **AnythingLLM template.** Chat with your documents and run agents on the LLM provider you
  choose, in one step: AnythingLLM with its built-in vector database on a volume, locked with a
  generated instance password from the first minute.
- **Langflow template.** Build AI agents, RAG pipelines and MCP servers visually and serve them as
  an API, in one step: Langflow on Postgres, with its superuser's password generated and public
  sign-up off, so no page is open to strangers. It takes over from Flowise.
- **LiteLLM template.** One OpenAI-compatible gateway to 100+ LLM providers, with virtual keys,
  budgets and spend tracking, in one step: LiteLLM on Postgres, with its master key and admin
  password generated, so its API and admin UI are closed from the first start.
- **Qdrant template.** A vector database and similarity search engine for embeddings, with a REST
  API and a web dashboard, in one step: Qdrant with its storage and snapshots on volumes, locked
  with a generated API key from the first start.
- **Phoenix template.** Tracing, evaluation and prompt management for LLM apps and agents on
  OpenTelemetry, in one step: Phoenix on Postgres, with sign-in on and its admin's first password
  generated, so neither its pages nor its trace endpoint are open to strangers.
- **SearXNG template.** A private metasearch engine, and the web search for your AI apps, in one
  step: SearXNG with JSON results on and its limiter on Redis, so the internet gets a search page
  but not a free search API, while apps in the project query it privately.
- **Crawl4AI template.** Web pages turned into clean, LLM-ready Markdown over an API and MCP, in
  one step: Crawl4AI with its headless browser, closed behind a generated API token.
- **LightRAG template.** Retrieval-augmented generation over a knowledge graph built from your
  documents, in one step: LightRAG with its web UI and its graph on volumes, behind a generated
  admin password and API key.
- **LocalAI template.** An OpenAI-compatible API that runs open models on your server's CPU, in
  one step: LocalAI with its models on a volume and its API and web UI behind a generated key.
- **Karakeep template.** A bookmark manager for links, notes and images that tags and summarises
  them with AI, in one step: Karakeep with its headless Chrome for crawling and Meilisearch for
  search, set up with its admin's password generated, so its sign-up page is never open.
- **Dify template.** Build LLM apps, agents, workflows and RAG pipelines on the models you choose,
  in one step: Dify on Postgres 18 with pgvector and Redis, with its files in a bucket, installed
  with its admin's password generated, so its install page is never open.
- **MinIO in a Compose file becomes a bucket.** An app's Compose file that ships MinIO, Silo or
  RustFS now imports with a Servera bucket in its place, backed up off-site like any bucket. The
  app is given the bucket's endpoint, key, name and region, and the `minio/mc` service that only
  created the bucket is left out. Templates can now ship apps that keep their files in S3. Such a
  bucket lets browsers upload with presigned URLs (CORS), which its **Bucket** tab can turn off
  ([guide](docs/guides/buckets.md#from-a-compose-file),
  [ADR 0080](docs/adr/0080-s3-servers-in-compose-files-become-buckets.md)).

### Changed

- **Faster, lighter live service logs.** Streaming a service's live logs now wakes up as soon as
  new lines are stored instead of polling the database every second, cutting steady-state database
  queries while a log stream is open and reducing delivery delay.
- **Lower database write load from active sessions.** Signed-in sessions now record activity at
  most once per minute instead of updating the database on every request, while still enforcing
  session expiry, revocation, and disabled accounts immediately.
- **Smoother Logs view with thousands of lines.** The project Logs page now avoids re-rendering
  unchanged rows when live lines arrive or selection changes, and lets the browser skip off-screen
  row layout while keeping find-in-page, multi-line selection, and permalinks working.

### Removed

- **The Flowise template is retired.** Flowise stopped in August 2026 and its repository is
  archived, so the template is no longer offered; the Langflow template does the same work.
  Services made from it keep running and keep their mark. A template now retires with
  `retired: <why>` in its `x-servera` ([templates guide](templates/README.md#x-servera)).

## v0.1.0-rc.26 (2026-12-18)

The iPhone and Mac apps can reach every setting, and off-site WAL stays within the recovery window.

### Added

- **The apps reach every setting.** Your password, two-step sign-in, backups and their recovery
  key, sign-in providers and upgrades could be changed only in the dashboard. The iPhone and Mac
  apps can now change them too, after asking for your password and code; a confirmation lasts ten
  minutes on that app only. Script API tokens still cannot
  ([guide](docs/guides/phones.md#settings-that-ask-for-your-password),
  [ADR 0079](docs/adr/0079-paired-apps-confirm-the-password.md)).
- **Connect an App.** Account → Phones is now **Apps**, for the iPhone and the Mac. Its dialog also
  gives the pairing link: **Open on This Mac**, or **Copy Link** for another Mac, so an account that
  signs in through an identity provider can pair a Mac.

### Fixed

- **Off-site WAL keeps to the recovery window.** Archived WAL shipped off-site was never deleted,
  so it grew without end. It now follows the server's archive: WAL older than the recovery window,
  a rebuilt database's former clusters, and the whole archive when point-in-time recovery is turned
  off are deleted off-site too ([ADR 0047](docs/adr/0047-wal-archive-size-and-pitr-setting.md)).
- **A service shows its custom domain.** Its card, its panel and its Overview showed the domain
  added first, which is the generated one, even once a custom domain was live. A custom domain that
  serves now comes first; one still waiting for its DNS comes after the generated domain.

### Upgrade notes

- Off-site WAL is pruned by each server's agent, so it starts once every agent runs this version:
  the one-click upgrade carries them all; **Upgrade Servers** catches any left behind. An agent
  deletes up to 2000 files a round, so a large backlog goes over the next rounds. Databases with
  point-in-time recovery turned off have their off-site WAL deleted once the new version starts.

## v0.1.0-rc.25 (2026-12-18)

Eight more templates, and a monorepo push deploys only the services whose folder it changed.

### Added

- **Odoo template.** Open-source business apps, from CRM, sales and invoicing to inventory,
  projects and a website, in one step: Odoo 20 on Postgres, installed with its admin's password
  generated and its database manager off, so no setup page is ever open.
- **Redmine template.** Project management with issue tracking, Gantt charts, time tracking and
  wikis, in one step: Redmine on Postgres, with its default configuration loaded and its published
  `admin` password replaced with a generated one before it first serves.
- **Trilium Notes template.** A personal knowledge base of notes in a tree, with rich text, code,
  canvas and mind map notes and desktop apps that sync with it, in one step: Trilium Notes with its
  document on a volume, set up with its password generated, so its setup page is never open.
- **Kanboard template.** A simple Kanban board for projects and tasks, with swimlanes, subtasks
  and automatic actions, in one step: Kanboard on Postgres, with its published default login
  replaced with a generated password before it first serves.
- **Planka template.** Kanban boards for projects and teams, with real-time updates, in one step:
  Planka on Postgres, with its first admin's password generated and no sign-up page.
- **DocuSeal template.** Create, fill and sign documents online, with signing links by email, in
  one step: DocuSeal on Postgres, set up with its admin's password generated, so its setup page
  is never open.
- **Navidrome template.** A music server that streams your own collection to the browser and to
  Subsonic-compatible apps, in one step: Navidrome with its music and data on volumes, and its
  first admin created with a generated password before it first serves.
- **Leantime template.** Project management for non-project-managers, with tasks as lists, boards
  and timelines, goals and time tracking, in one step: Leantime on MySQL, installed with its
  owner's password generated, so its install page is never open to strangers.

- **The root directory and watch path settings offer the repository's folders.** Focus either
  field and it lists the folders at the branch's head, and for watch paths the file types under
  each (`/apps/api/**`, `/apps/api/**/*.ts`), filtered as you type, from GitHub, GitLab, Gitea or
  Forgejo.

### Changed

- **A push deploys a service with a root directory only when it changes that directory.** A build
  reads nothing outside its root directory, so a monorepo push no longer rebuilds every service in
  it. Watch paths, when set, still decide; `/**` deploys on every push as before
  ([ADR 0078](docs/adr/0078-root-directory-watch-scope.md)).

### Fixed

- **Watch paths on Gitea and Forgejo.** The 30-second check could not list a push's files there and
  deployed it, so a push the webhook had rightly skipped was deployed half a minute later. It now
  asks the compare API, and never deploys a commit the webhook skipped.

## v0.1.0-rc.24 (2026-12-17)

A deploy started on the phone follows on its Lock Screen, and the phone approves `servera login`.

### Added

- **Approve `servera login` on your phone**: in the iPhone app, Settings → CLI Sign-in, type the
  code the CLI shows and confirm with Face ID. The CLI's token expires no later than the phone's.
- **A deploy started on the phone follows as a Live Activity**, on the Lock Screen and in the
  Dynamic Island, from building to live, for phones with notifications on. Only the phase and when
  it began pass through the relay ([ADR 0077](docs/adr/0077-phone-notifications.md)).

### Fixed

- **`upgrade.sh --check`, and `upgrade.sh` without `--version`, find the newest release on a release
  candidate.** They looked only for a final release, and none is published yet; they now read the
  same list of releases as the dashboard.

### Upgrade notes

- The fix arrives with the upgrade: from v0.1.0-rc.23 or earlier, upgrade from the dashboard or
  pass `--version` once.

## v0.1.0-rc.23 (2026-12-17)

Paired phones receive notifications, readable only on the phone.

### Added

- **Phone notifications**: the iPhone app turns them on per installation under Settings → Phone
  notifications, and each phone picks its events (by default the critical ones and warnings).
  Project events reach only people with a role in the project's workspace; server events only
  administrators. Each notification is sealed on the installation for that phone and passes
  through the project's relay sealed, so neither the relay nor Apple can read it
  ([guide](docs/guides/phones.md#notifications), [ADR 0077](docs/adr/0077-phone-notifications.md)).
  The dashboard's list of phones says which ones have notifications on.

### Fixed

- **A server's disk no longer fills with copies of a database that changed servers.** Each takeover
  kept the old server's copy and nothing removed them; now only the newest copy of each database
  stays on a server, and older ones are deleted after a takeover and in the hourly clean-up.
- **Automatic takeover**: a database on the control plane's own server, after that server lost
  power or was cut off for a while, comes back with its server instead of being taken over to its
  standby the moment the other servers answer again. After it starts, or after losing the voters'
  majority, the control plane now gives the database's server 15 seconds to be heard first.

### Upgrade notes

- Phone notifications go out over HTTPS to `relay.servera.build`. An installation whose servers may
  not reach the internet needs that host allowed on port 443 for them; nothing else changes.

## v0.1.0-rc.22 (2026-12-16)

Pair the new iPhone and iPad app with your account.

### Added

- **Phones**: pair the iPhone and iPad app, in beta on TestFlight, from a QR code under Account →
  Phones ([guide](docs/guides/phones.md), [ADR 0075](docs/adr/0075-iphone-app-and-push-relay.md)).
  The phone gets a device token of its own, listed, unpaired and signed out with the account.

### Upgrade notes

Nothing to do.

## v0.1.0-rc.21 (2026-12-16)

Servera moved to the `servera-build` organization, and an upgrade that changes the edge no longer
leaves apps unanswered for seconds.

### Upgrade notes

- **Servera moved to the `servera-build` organization** on GitHub
  ([ADR 0074](docs/adr/0074-github-organization.md)). Its images now come from
  `ghcr.io/servera-build/servera-*`; the old ones stay where they were, so databases and functions
  that run them keep working.
- **The dashboard's Upgrade button and `curl -fsSL https://get.servera.build | sudo bash` upgrade as
  before.** Running `/opt/servera/upgrade.sh` yourself, add `--registry ghcr.io/servera-build/servera`
  this once: the script you have still looks in the old registry. On worker nodes the same.
- The upgrade points `SERVERA_POSTGRES_IMAGE`, `SERVERA_FUNCTION_IMAGE` and `SERVERA_EDGE_IMAGE` in
  `/opt/servera/.env` at the new registry when they named the old one, so new databases and
  functions find this release's images. The edge restarts once for its new image name.

### Changed

- **The end of a database's support and of a certificate have the same form as every other date**,
  whatever the browser's language.

### Fixed

- **An upgrade that changes the edge no longer leaves apps unanswered for several seconds.** The
  new edge started on Servera's own network only and reached no app until the new control plane
  had told the agent to join it to theirs: 9 s on staging from rc.19 to rc.20, the panel itself
  answering again after 2. The upgrade now joins it to them at once, and the agent does the same
  whenever the edge starts again, so a restarted edge no longer waits up to 30 s either.
- **An action that fails says so once** in a service's and a project's settings, in previews and
  webhooks, and in a database's high availability; many showed the same error twice.
- **Discarding the changes of several services names every service that failed**, not only the first.

## v0.1.0-rc.20 (2026-12-16)

Draining a server no longer drops a request, and repositories and branches are picked the same
way everywhere in the dashboard.

### Upgrade notes

- Nothing to do.

### Changed

- **Repositories are picked the same way everywhere**: adding a service, a function, a new
  project and a service's settings open one searchable list, with loading rows shaped like the
  repositories, and a pasted address offered as it is. A branch is always picked from the
  repository's own branches, its default one first, never typed.
- The project's Add palette looks like New Project's: a quiet highlight and larger icons with no
  tile behind them. A Git repository is shown by GitHub's and GitLab's marks, an image by Docker's.
- **The charts' times and a release's date have the same form as every other**, whatever the
  browser's language.

### Fixed

- Upgrading from a release before v0.1.0-rc.19 no longer leaves public addresses unanswered for
  ten seconds when the edge changes: the old edge is stopped with one second's grace, as edges
  created since rc.19 already are. Measured on staging, the rc.18 → rc.19 upgrade still took the
  ten seconds.
- Moving a service's replicas off a server (a drain, or a deploy that places them elsewhere) no
  longer fails a request now and then: a server kept accepting the other servers' edges for its
  old replicas only until the new deployment went live, not until every edge had switched to it.
  A domain with its own target port now reaches replicas on other servers too.
- **An action that fails says so once.** In Settings, New Project, functions and Observability, many
  buttons showed the same error twice.
- **Copying your recovery codes says Copied only once they are on the clipboard.** It said so even
  when the browser had refused.
- **Copying a new project's prompt for an agent says so when the browser refuses it**; it ended in
  silence before.

## v0.1.0-rc.19 (2026-12-16)

An internal security review before 1.0 found and fixed several ways past Servera's boundaries
(below, and [ADR 0072](docs/adr/0072-internal-security-review.md)): upgrade soon. It also brings
SAML, group mapping and SCIM.

### Upgrade notes

- **Administrators and accounts with two-step sign-in** that already sign in through an identity
  provider keep doing so. New ones are no longer linked by their e-mail address: they sign in with
  their password once and choose **Connect** next to the provider in Settings → Account.
- **Sign-in providers and the sign-in policy** are changed from the dashboard only; a script that
  changed them with an API token gets 403.
- **Database commands**: a member who sets a database's health check, pre-deploy command or cron
  schedule now gets 403; an admin of the project does it.
- **The data browser's read-only mode** runs only reading statements and queries. `DO`, `CALL`,
  mongosh JavaScript beyond a query and Valkey's `CONFIG`/`ACL` changes need Allow Writes.
- **`SERVERA_ALLOW_PRIVATE_DESTINATIONS`** covers webhooks, notification channels, Git polling and
  the release feed. Compose files fetched by URL and registries on a private network are no longer
  reached through it.
- **Tokens made while signed in through an identity provider**, `servera login` included, expire
  within 30 days; sign in again when one does.

### Added

- **A demo of the first deploy**, in the README: a fresh server, one command, the owner account, a
  template, and the app live.
- **A documentation site**, [docs.servera.build](https://docs.servera.build): the guides,
  the architecture and every decision, searchable, built from `docs/` on every change.
- **Control-plane PostgreSQL major upgrades**: when a release moves the control plane's database
  to a newer PostgreSQL, `upgrade.sh` moves the data with a dump and restore, counts every
  table's rows on both sides, and keeps the old major's files as the way back.
- **SAML 2.0 sign-in**: ADFS, OneLogin, Shibboleth and any SAML identity provider, from its
  metadata; only signed answers to Servera's own requests are taken.
- **Groups give workspaces**: map a provider's groups to workspaces and roles; memberships follow
  the groups at each sign-in, and a provider can let in only people of its groups.
- **SCIM 2.0 provisioning**: the identity provider adds people and deactivates them the moment they
  leave; a deactivated account cannot sign in and its tokens stop working. Pushed groups feed the
  same mapping.

### Fixed

- Generating a domain for a service that already has its generated domain (given on its own when
  its first deployment answers) returns that domain instead of an "already exists" error.
- An upgrade that replaces the edge no longer leaves public addresses unanswered for up to ten
  seconds while open connections (WebSockets, streams) are waited on: the edge is given one second
  to stop, and is back in about a second and a half.

### Security

- Protected domains: the sign-in link's host is checked as a hostname, so a crafted name cannot
  send a sign-in grant to another site.
- Sign-in redirects refuse paths a browser reads as another host (`/\t/evil.example`).
- Signing in, signing out, setup and accepting an invitation refuse another site's request
  (login CSRF).
- Functions: a symbolic link in the repository can no longer make the agent read a file outside
  the checkout.
- Sign-in providers can be changed from the dashboard only, not with an API token. A provider no
  longer opens an account with two-step sign-in, or an administrator's, by its address: its owner
  connects the provider in Settings → Account. Tokens made in a provider's session expire within
  30 days.
- Resetting a password or two-step sign-in on the server revokes the account's API tokens.
- A database's health check, pre-deploy command and cron schedule are an admin's, like its image
  and start command. The data browser's read-only mode runs only reading statements and queries
  (`DO`, `CALL`, mongosh's JavaScript beyond a query, and Valkey's `CONFIG SET` are refused).
- A server reports only on the deployments placed on it: a stolen node token can no longer mark
  other servers' deployments crashed, take their traffic or write logs into other projects. Mesh
  keys are checked and unique.
- Pre-deploy commands and cron runs get the same limits as the service's containers (no
  `NET_RAW`, a process limit, the CPU limit).
- `SERVERA_ALLOW_PRIVATE_DESTINATIONS` no longer opens the private network to compose file URLs
  or registries; redirects from `https` to `http` are refused. Unsigned webhooks are refused before
  their body is read.

## v0.1.0-rc.18 (2026-12-16)

### Added

- **Install with one command**: `curl -fsSL https://get.servera.build | sudo bash` finds the
  newest release, checks its installer against the release's checksums and runs it; the installer
  asks its questions on the terminal even through the pipe ([installation](docs/guides/installation.md#install)).
- **Functions.** A service can be a few files of code instead of a repository or an image, on Bun,
  Node or Python: **Add → A Function** starts one as an HTTP API, a webhook receiver or a cron job,
  and its **Code** tab edits it, deploys it with ⌘S and sends it test requests. There is no build:
  the files are prepared once on the server that runs them, packages included, and run read-only
  with no network needed to start. `servera functions new/list/pull/push --watch/invoke`, the MCP
  tools `create-function`, `get-function-source-code`, `update-function-source-code` and
  `invoke-function`, and the Railway import (its functions come over with their code) work with them
  ([guide](docs/guides/functions.md), [ADR 0067](docs/adr/0067-functions.md)).
- **Functions scale to zero.** A new function that answers requests runs nothing while nobody calls
  it: its server's agent fronts it with a gateway that starts an instance for the first request and
  holds that request until it answers (about 0.2 s on Bun, 0.7 s on Python), pauses an idle instance
  after a minute (it then answers in about 10 ms) and stops it after 15, and starts more, up to a
  maximum, when the running ones are busy. Its private name wakes it too. Settings → Source → **Scale
  to zero** sets or turns it off; the Overview shows what runs and its last requests
  ([guide](docs/guides/functions.md#scaling-to-zero), [ADR 0067](docs/adr/0067-functions.md)).
- **Deno, Go and PHP functions, and functions from a repository.** Functions run on Deno 2.9, Go
  1.27 (built once into a static binary; write `Handle` and Servera writes `main`) and PHP 8.4 on
  FrankenPHP too. A function's files can be a folder of a Git repository: each deployment fetches
  it at its commit and a push deploys it again ([guide](docs/guides/functions.md#from-a-repository)).
- **One click upgrades every server.** Settings → Updates → **Upgrade** now takes Servera and then
  each other server to the new release, carried on by the new version itself, so the page may
  close. The page shows one list of steps, waits quietly while Servera restarts (your session
  stays), and ends with a short celebration on the new version ([guide](docs/guides/upgrading.md#upgrade-from-the-dashboard),
  ADR 0070).
- **An update notice on Projects.** Administrators see a newer release at the top of Projects, with
  its headlines and **Update**; **Not now** puts it aside until the next release. Two releases behind,
  or a security fix, cannot be put aside. After an upgrade, Projects says so once with **What's
  New**, and Settings → Updates keeps the notes of the version you run
  ([guide](docs/guides/upgrading.md#is-there-a-new-version), ADR 0069).
- **A domain for every web service by itself.** An app whose first deployment answers HTTP gets its
  generated domain when it goes live; workers, cron jobs and anything that answers nothing do not, and
  a domain you remove is not given back ([domains](docs/guides/domains.md)).

### Changed

- **Railway's names only in projects imported from Railway.** New projects no longer get the
  `RAILWAY_*` variables and `<name>.railway.internal` private names; only `SERVERA_*` and
  `.servera.internal`. Projects imported from Railway keep them (ADR 0068).
- **Deploys go live sooner.** A new container's health is checked every 100 ms for its first
  10 seconds rather than every 2, and the agent reports it at once: a function's save is live in
  about 2 seconds instead of 6, and every service's deploy finishes a few seconds earlier.
- **An empty Projects page has one way in**: **New Project**, which opens the screen that starts
  every kind of project, Railway imports included.
- **Log times are written like every other time in the dashboard**, the day before the month and a
  24-hour clock: `4 Mar 2026, 17:05:09`. Exported lines keep their ISO 8601 times.
- **What waits for a deploy is shown in the dashboard's own style**: the canvas's bar and a
  service's banner sit on the dashboard's surfaces, with blue only for the state and Deploy, and
  name the services and changes in plain text.

### Fixed

- **Copying a page of logs says so when the browser refuses it**; it ended in silence before.
- **The Upgrade button shows right after Check Now.** It stayed hidden, with "Servera is up to date"
  under the newer release, until the page was reloaded.
- **A restarted Servera knows whether it is up to date**, instead of "Not checked yet" for a minute;
  and a new release is seen within the hour instead of six.
- **The build cache no longer fills the disk.** BuildKit kept what every build made until its cache
  reached 80% of the disk, so a server with a few Node.js apps held tens of gigabytes of it after a
  day of deploys. Each server now keeps it to 20 GB, and to less when the disk has under 10 GB free;
  `SERVERA_BUILD_CACHE_LIMITS` in `/opt/servera/.env` changes the limits
  ([guide](docs/guides/builds.md#build-cache)).
- **A service's banner of changes goes once a deploy starts**, whether it was started from the
  canvas's bar, the command palette or a push; it stayed until the page was reloaded.

### Upgrade notes

- A project that was not imported from Railway loses the `RAILWAY_*` variables at each service's
  next deploy, and the `.railway.internal` names at once. An app moved by hand that reads them must
  use `SERVERA_*` and `.servera.internal`, which hold the same values.
- Functions run only on servers whose agent is of this release, and go to one when there is one:
  with none, a function's deployment fails and says to upgrade them (Settings → Updates). A function
  scales to zero only on such a server; elsewhere it runs all the time.
- The builder restarts during the upgrade and cleans its cache down to 20 GB at once. The next build
  of a service whose cache was cleaned takes longer.

## v0.1.0-rc.17 (2026-12-15)

### Added

- **Sign in with your identity provider.** Settings → Sign-in adds Google, Microsoft Entra, Okta,
  Keycloak or any OpenID Connect provider, and GitHub through the installation's app. People with an
  invitation, or of a domain you allow, sign in with the account they already have. The dialog says
  where to register Servera with each provider and works out the issuer itself. An invitation for
  someone who already has an account joins its workspace at their next provider sign-in, and waits
  in the workspace menu with **Join** until then. A session through a provider lasts a day, and
  passwords can be left to administrators ([guide](docs/guides/sign-in.md),
  [ADR 0065](docs/adr/0065-sign-in-with-an-identity-provider.md)).
- **Deployments on GitHub.** Each deployment shows on its commit and pull request as a check,
  Building then Live or Failed, with a link to it in Servera. A service with a domain is also one of
  the repository's deployments, with **View deployment** on its pull request; a closed preview goes
  inactive. Project → Settings → **Build logs on GitHub** adds a failed build's last 50 lines to its
  check, for private repositories only, with known secrets masked
  ([guide](docs/guides/github.md#on-github), [ADR 0064](docs/adr/0064-github-deployments.md)).
- **The GitHub App for organizations too.** Creating it asks whether other accounts may install it,
  and an existing app made private gets **Allow Other Accounts**, so one app reaches your
  organizations. An account that installs it on its own waits for **Approve** before workspaces
  with every account use it ([guide](docs/guides/github.md#set-up-one-click)).
- **Previews sleep while nobody looks at them.** A preview's app with a domain that had no visit for
  30 minutes stops and frees its memory; the next visit wakes it in seconds and lands where it was
  going. Project → Settings → Previews → **Sleep after** chooses how long, or never
  ([guide](docs/guides/previews.md#sleeping), [ADR 0066](docs/adr/0066-sleeping-previews.md)).
- **Feature flag templates.** Unleash and Flagsmith, each with its Postgres, from the Template palette.
- **What a database supports, in the API.** A database service's `database` says its engine, and
  whether it takes an import from a URL and point-in-time recovery, so a client need not know each
  template ([guide](docs/guides/api-tokens.md#api-reference)).
- **The outbound address, said.** A server's page notes that its apps reach the internet from its
  public address, and the [guide to several servers](docs/guides/servers.md#outbound-address) says how to
  keep one for an API that accepts only known addresses.

### Fixed

- **An upgrade that changes the edge keeps sites down for about a second, not ten.** The edge was
  started only once the control plane had stopped, and the control plane waited for open dashboard
  streams to end; it now ends them after two seconds, and the edge restarts on its own, first.
- **Copying MySQL, MariaDB and Redis data from Railway.** The import offered **Copy the database data
  too** only when the project also had a Postgres, MongoDB or Valkey database.
- **A standby refuses an import or a point-in-time restore** through the API with a clear reason: its
  data is its database's.
- **Wait for CI leaves out Servera's own checks**, so one service never waits for another's
  deployment of the same commit.

### Upgrade notes

- A GitHub App created by an earlier release keeps reporting commit statuses until it may create
  checks and deployments: Settings → Git → **Update Permissions** opens its permissions on GitHub;
  set Checks and Deployments to Read and write, then accept them for each account it is installed on.
- Previews' apps now sleep after 30 minutes without a visit, once every server's agent is of this
  release. To keep them running, set Project → Settings → Previews → Sleep after to Never.
- Sign-in with GitHub through an app created by an earlier release needs, in the app's settings on
  GitHub, the callback URL Settings → Sign-in shows and **Email addresses: Read-only**.

## v0.1.0-rc.16 (2026-12-15)

### Added

- **Connection pooling for Postgres.** Settings → Database → **Connection Pooling** puts PgBouncer in
  front of the database at once, without a deploy or a restart. Apps that use `DATABASE_POOL_URL`
  share a few PostgreSQL connections among thousands of clients; prepared statements work
  ([guide](docs/guides/databases.md#connection-pooling), [ADR 0062](docs/adr/0062-connection-pooling.md)).
- **Rate limits per domain.** The gauge beside a domain sets how many requests one visitor may make
  per second, minute or hour; beyond it the edge answers `429`. Behind Cloudflare's proxy each
  visitor is counted by their own address ([guide](docs/guides/domains.md#rate-limits),
  [ADR 0063](docs/adr/0063-rate-limits-and-the-edge-image.md)).
- **Wildcard domains.** A custom domain can be `*.example.com`: every name one label under it reaches
  the service, each with its own certificate on its first visit, for a product that gives each
  customer an address ([guide](docs/guides/domains.md#wildcards), [ADR 0061](docs/adr/0061-wildcard-domains.md)).
- **Previews for pull requests from forks, once approved.** A project admin reads a fork's pull
  request and runs its preview with **Run Preview…**: it builds exactly that commit, a newer one
  waits for **Run New Commit…**, and pushes to the fork deploy nothing by themselves
  ([guide](docs/guides/previews.md#which-pull-requests), [ADR 0059](docs/adr/0059-approving-pull-requests-from-forks.md)).
- **Domains for the team only.** The lock beside a domain puts it behind Servera's sign-in: only
  people who can see the project get through, which suits previews, staging and internal tools. It
  applies at once, and people removed from the workspace are shut out within a minute
  ([guide](docs/guides/domains.md#only-the-team), [ADR 0058](docs/adr/0058-domains-behind-sign-in.md)).
- **Sync one environment from another.** The environment picker's **Sync production From…** lists
  every setting and variable that differs from another environment, suggests what to copy (not the
  branch, scale or a different secret) and copies what you tick. Nothing is deployed: the copies wait
  for review and deploy; sealed values are never copied ([guide](docs/guides/changes.md#sync-from-another-environment),
  [ADR 0057](docs/adr/0057-environment-sync.md)).
- **Review changes before deploying.** **Review**, on the canvas bar or a service's bar, lists every
  change waiting: each setting with its running and saved value, each variable by name, who made it
  and when. Put back one change, leave a service out, add a note, and deploy them together; the
  Activity popover keeps each deploy with its note and what it changed, and deployments show the
  note ([guide](docs/guides/changes.md), [ADR 0056](docs/adr/0056-change-sets.md)). Services deployed
  together go live in the order their references need: web, which uses api's address, waits for api.
- **Cron run history.** A cron service's Overview lists its runs: scheduled or by whom, how each
  ended, how long it took and the end of its output, with when the next is due. A failed run sends
  the new Cron run failed alert ([guide](docs/guides/cron-jobs.md), [ADR 0055](docs/adr/0055-cron-runs.md)).
- **Audit log.** Settings → Audit log lists every change made in the workspace, newest first, by whom
  and to what, with filters by category and person; the installation's administrator can add the
  installation's own entries ([guide](docs/guides/workspaces.md#activity-log), [ADR 0054](docs/adr/0054-audit-log.md)).
- **Automatic image updates.** Under a service's image, **Update automatically** takes a newer image of
  its tag by itself inside the days and hours you choose; a database is checked first, as with Update.
  Each new image is tried once ([images guide](docs/guides/images.md#update-automatically),
  [ADR 0053](docs/adr/0053-automatic-image-updates.md)).
- **Keep checking after deploy.** A health check can now also be a command, and with Keep checking
  on, every replica is checked every 20 seconds after it goes live: one that stops answering is
  restarted as the restart policy allows, or marked unresponsive with a Crashed alert
  ([guide](docs/guides/health-checks.md), [ADR 0052](docs/adr/0052-liveness-checks.md)).
- **Sealed variables.** Seal a variable from its menu: deployments keep getting it, but nobody reads
  it again in the dashboard, the CLI, the MCP tools or the API, not even through a variable that
  references it, and copies of the environment and pull request previews leave it out. Sealing cannot
  be undone; the value can still be replaced. `servera variable set --seal` seals from the CLI
  ([ADR 0051](docs/adr/0051-sealed-variables.md)).
- **Private container registries.** Settings → Registries keeps credentials for GitHub, Docker Hub,
  GitLab or your own registry, for all of it or one namespace; a service whose image comes from there
  pulls with them, on every server, for deploys, cron runs and pre-deploy commands. Saving signs in
  first and says what is wrong; the token is stored encrypted and never shown again. A refused pull
  says whether to add credentials or check the saved ones, and the update check now sees private
  images' new releases ([ADR 0050](docs/adr/0050-private-registries.md)).
- **Telegram without looking up a chat ID.** Paste the bot's token and Servera shows which bot it is
  and the chats it is in; message the bot or add it to a group, and pick the chat. A group that
  becomes a supergroup keeps getting alerts.
- **Edit a notification channel.** Its menu has Edit: change the URL, bot token, chat, address, name
  or what it gets. A URL or token left empty keeps the saved one.
- **Setup steps for each kind of channel**, with links to where Slack, Discord and Telegram hand out
  their URL or token.
- **Phones and tablets.** The dashboard fits a phone, an unfolded phone and a tablet as well as a
  laptop: no zoom when a field takes focus, nothing scrolling sideways, a tab bar at the bottom of
  a project and a full-screen inspector on a phone, and a layout that follows a folding phone as it
  opens, closes or turns ([ADR 0049](docs/adr/0049-phones-and-tablets.md)).
- **The whole HTTP API in the API reference.** `/api/v1/openapi.json` now also describes sign-in,
  accounts, API tokens, servers, domains, imports, Git providers and the installation's settings.
  Only the live streams and the terminal are left out.
- **Workspace management in the API reference.** Look up how to manage members, invitations, logos
  and Git access, and move projects between workspaces in `/api/v1/openapi.json`.
- **Project logos.** Project → Settings → General takes a logo (any image, cropped to a square), shown
  next to the project's name on Projects, in the project switcher and in search. A project without
  one shows the Servera mark as an outline instead of its first letter.

### Changed

- **Overlap and draining are two settings.** Settings → Deploy has **Overlap** (how long the previous
  deployment keeps running after the switch) and **Draining** (between SIGTERM and SIGKILL), as
  Railway does; `overlapSeconds` is imported from Railway and `railway.json`. Left empty, the overlap
  is the draining time, as before ([guide](docs/guides/health-checks.md#switching-to-the-new-deployment),
  [ADR 0060](docs/adr/0060-overlap-and-draining.md)).

- **Secondary text is easier to read.** The two greys for secondary text (dates, commit details,
  hints) now pass WCAG AA contrast on every surface, in both themes. Past deployments are no longer
  faded on top of that: their titles read like the rest, the grey dot says they are past.
- **Adding or editing a channel sends a test message first.** A channel that cannot be reached is
  not saved by mistake; the dialog says why, and Save Anyway keeps it regardless.
- **Failed notifications say what went wrong in plain words**, with what to do (the bot cannot see
  the chat, the webhook was deleted, the email server refused the sign-in…), instead of the
  receiver's raw reply. The reply is still there under *What it answered*.
- **The project and environment switchers put the check on the right**, so the project's logo leads
  each row.
- **Settings → Git and Project → Settings → General, in the new form**: titled sections without
  cards; GitHub, its installations and the other Git servers as rows that say in words whether they
  deploy on push or check every 30 seconds.
- **Settings, as one system.** Every pane opens with its title and a line on what it is for; its
  settings are rows (what it is on the left, its control on the right) and its lists are rows
  divided by hairlines, without cards. General shows the logo, the name (saved as you leave the
  field), who is in the workspace and what deleting it needs; Profile & security changes the
  password in a dialog; long session lists and expired tokens fold under "Show more". The panes are
  named for what they hold: Git providers, Profile & security.
- **Dialogs, menus and palettes, one family.** A hairline and a deep shadow lift them off a dimmed,
  blurred page; dialogs have a smaller, clearer title, a line on what they are for and a footer bar
  for their actions, pinned when the body scrolls; one without a field no longer opens with a ring
  on its first button. The light theme dims the page more behind them.
- **Cloudflare lists the domains in use first**, each opening onto its subdomains as a tree, and
  the rest below. A delivery error from a channel shows its first line, not the HTML page it came in.
- **Servers and Agents, in the same form as Settings**: the page's title and what it is for, a
  status line, titled sections and rows divided by hairlines. Agents trades its landing-page opening
  for the prompt, the setup steps, the token and the AGENTS.md in one column, and who is signed in,
  the guardrails and what an agent can do beside them.
- **A workspace without a logo shows just its name** in the bar and the workspace menu. Where a
  logo is set (workspace settings, a project's General settings), an empty one is a dashed square
  with a picture to add, not a placeholder.

### Fixed

- **An app waits for its database when the database is redeployed**, not only when both are new: the
  wait looked at the running deployment and missed the one on its way.
- **Deploy shows at once that it started.** Changes stopped showing as waiting only when the new
  deployment went live, so after Deploy the bar and the blue card stayed as if nothing had happened.
  They clear the moment Deploy is pressed, and the card shows the new deployment building while the
  running one keeps serving; if it fails, its changes wait again.
- **The GitHub guide no longer says the app installs on organizations as it is.** Servera creates
  its GitHub App private, which GitHub installs only on the account that owns it; the guide says how
  to make it public first.
- **A failed check in the notification dialog no longer breaks the page** in browsers whose scrolling
  returns a promise.

- **The project canvas has its margin back**: since the canvas library's version 13 its fit padding
  was read as pixels, and the cards touched the canvas's edges.
- **A removed server's alerts close with it.** Its "offline" or "lost" alert stayed open under
  Settings → Notifications after the server was removed; removing it now deletes them, and those
  left by earlier versions are cleared. The pane no longer shows the alert's emoji beside its dot.

### Upgrade notes

- A domain made Team only is served only by servers whose agent is of this release: on a server
  still running an older agent it answers 404 rather than open to anyone, until that agent is
  upgraded too (Settings → Updates lists each server's agent version).
- Likewise, the names under a wildcard domain get their certificates, a database gets its connection
  pooler and a domain its rate limit only from servers whose agent is of this release.
- The edge is now Servera's own image (Caddy with the rate limit module), so this upgrade restarts it
  once on each server: public requests are refused for about ten seconds, while the control plane
  restarts too. Later upgrades restart it only when the edge itself changes, and on its own. An
  installation that builds from source builds it too.
- The access logs of a domain behind Cloudflare's proxy now show the visitor's address instead of
  Cloudflare's.

## v0.1.0-rc.15 (2026-12-14)

### Added

- **Run the database tests locally** with `scripts/test-db.sh`. Each test applies the migrations
  to a fresh Postgres database, without starting the development stack.
- **Projects in the API reference.** Look up how to manage environments, query logs and metrics,
  and configure previews and webhooks in `/api/v1/openapi.json`.
- **Download the API reference** from `/api/v1/openapi.json` on your installation. It matches
  the version you run and covers services, deployments and database operations.
- **HedgeDoc template.** Collaborative Markdown notes edited together in real time, in one step:
  HedgeDoc on Postgres, closed to anonymous notes and sign-ups until you open them.
- **Actual Budget template.** Personal budgeting with envelope budgets, synced across your
  devices, in one step: Actual's sync server with its data on a volume.
- **Stirling-PDF template.** Merge, split, convert, sign and edit PDF files in the browser, in
  one step, with sign-in on and the first admin's password generated.
- **Mealie template.** A recipe manager and meal planner with shopping lists, in one step: Mealie
  on Postgres, with sign-up off and the first admin's password generated.
- **BookStack template.** Documentation organised as shelves, books and pages, in one step:
  BookStack on MariaDB 11.8, with its first admin's password generated.
- **Pocket ID template.** Lightweight, passkey-only OpenID Connect single sign-on, in one step:
  Pocket ID on Postgres with its data and cache on volumes.
- **Wallabag template.** Save web pages to read later without clutter, in one step: Wallabag on
  Postgres with its saved images on a volume, sign-up off, and its published default login
  replaced with a generated password before it first serves.
- **Joplin Server template.** Sync for the Joplin notes apps, with sharing and multiple users, in
  one step: Joplin Server on Postgres, with sign-up off and the first admin's password generated.
- **Audiobookshelf template.** Your audiobooks and podcasts, with apps that keep your listening
  progress in sync, in one step: Audiobookshelf with its libraries on volumes and its root user's
  password generated.
- **Matomo template.** Web analytics that keeps the data on your own server, with goals and
  ecommerce reports, and funnels or heatmaps through plugins, in one step: Matomo on MariaDB 11.8,
  installed with its superuser's password generated, so its setup wizard is never open.
- **Baserow template.** A no-code database and Airtable alternative, in one step: Baserow on
  Postgres and Redis, with its first admin's password generated and sign-up off.
- **Vikunja template.** Tasks and projects as lists, boards, Gantt charts and tables, in one step:
  Vikunja on Postgres, with sign-up off until you open it.

### Changed

- **A new entrance.** Signing in, two-step sign-in, the first setup, invitations and the CLI's
  sign-in are two halves: the Servera mark rising as a field of dots with one line on the left,
  the form on its own on the right; on a narrow screen the dots rise behind the form.
- **General, Members, Account and API Tokens, redesigned.** No cards: titled sections with the
  details in their (i), rows with their state in words.
  - **General**: the logo and the name on one line (click the logo to change it); deleting the
    workspace says what stands in the way and asks for its name.
  - **Members**: **Invite People** opens a dialog with the roles as choices and the link at the end;
    removing a member is confirmed first, as leaving is.
  - **Account**: a new **Profile** changes your name (`PATCH /me`); two-step sign-in, the password
    and the sessions follow.
  - **API Tokens**: **Create Token** opens a dialog and new tokens expire in 90 days unless chosen
    otherwise; the list marks tokens that expire soon or have expired (those last), and shows a
    deleted project as such; `servera login` sign-ins are one line per machine, with **Revoke All**.
- **The notices on Projects, in the new form.** "Finish setting up" lists only the steps left, with
  the finished ones in one line; the off-site backups notice is one line, "Backups stay on this
  server only", whose **Add Destination** opens Settings → Backups. Neither is a card any more.
- **Servers, redesigned, and a page for each server.** The Servers tab opens with whether every
  server is well, or the problem that matters most (offline, a disk problem, waiting to join, not
  taking new services), then the servers as meter rows, problems first. A server's page shows its
  facts, usage over 1 hour, 24 hours or 7 days, the services running on it (each with its CPU,
  memory and state, a link to the service), the volumes kept on it and its disks; a server waiting
  to join gets a new join command there. Adding a server now waits with you for the machine to
  connect. `GET /nodes/{id}/services` returns what runs on a server; `GET /nodes` adds each server's
  services, volumes and whether Servera runs on it.
- **Upgrading asks for the two-step code too.** With two-step sign-in on, Upgrade and Upgrade
  Servers ask for a current code (or a recovery code) as well as the password, as turning two-step
  sign-in off does; wrong attempts count toward the account's limit (20 in 15 minutes) like the
  rest. Before, a stolen session with the password was enough, and the password could be tried
  without limit.
- **Settings → Updates, redesigned.** One line says where the installation stands (up to date, a
  release available, upgrading, the last upgrade failed) with the action that fits: Check Now,
  Upgrade or Try Again. The release notes fold to their start; every server is listed with its
  agent's version, so an agent left behind shows before it matters; the last upgrade stays visible
  with its log, not only for a day.
- **Settings → Notifications, redesigned.** It opens with whether problems reach anyone (no
  channel, every channel paused, a channel that failed, with its error). Channels are rows with
  their mark, what they get and how their last message went; a menu pauses or resumes one, switches
  it between everything and server alerts only, or deletes it (now asked first). Adding a channel
  and the email server moved into dialogs; a webhook's signing secret is shown once in the dialog.
- **Settings → Cloudflare lists where each domain is used.** Under each domain the token can edit
  are the custom domains in it, with the project and service that answer on each and where its DNS
  stands (live, set up by Servera, waiting for DNS, points elsewhere); a row opens the service.
- **Settings → Backups, redesigned.** One line says whether backups are copied off this server,
  when last, and what they cover. **Add Destination** starts from the provider (Hetzner Storage
  Box, Backblaze B2, Cloudflare R2, Amazon S3, Wasabi, or any SFTP or S3-compatible storage) and asks
  only for what it needs; for SFTP, Servera reads the host key and shows its fingerprint to trust,
  instead of asking for `ssh-keyscan`'s output. The recovery key comes as a **recovery kit** file
  with where `SERVERA_SECRET_KEY` is and how to restore, and the page remembers when it was saved.
- **A one-time code is entered in six boxes**, three and three, when signing in with two-step
  sign-in and when turning it on: each digit moves to the next box, pasting fills them all, the
  phone's and the browser's code autofill work, the sixth digit signs in, and a refused code
  turns the boxes red.
- **The dashboard's text sizes and corner radii follow one scale** (#85): nine text sizes and five
  radii instead of 21 and 17, so the same kind of text has the same size everywhere. Most screens
  look the same; secondary text that was 12.5 px is 12 px, and buttons and fields share a 10 px
  corner.

### Fixed

- **Settings the guides describe now take effect.** `SERVERA_UPDATE_CHECK`, `SERVERA_LOG_RETENTION`,
  `SERVERA_VOLUME_GC_GRACE`, `SERVERA_IMAGE_GC_MIN_AGE`, `SERVERA_PUBLIC_IPS`, `SERVERA_DNS_RESOLVERS`,
  `SERVERA_TCP_PROXY_DOMAIN` and `SERVERA_TCP_PROXY_PORTS` set in `/opt/servera/.env` never reached the
  control plane: its compose file did not pass them, so it ran with the defaults. A test now keeps
  every documented setting in the compose file.
- **The migration panel no longer breaks when a MySQL or MariaDB copy finishes.** The copy's
  summary had no entry for MySQL's row counts, so the panel failed to show the finished copy.
- **A registry's passing refusal no longer fails a deployment.** Pulling an image that a registry
  refused for a moment (its rate limit, an error on its side, a dropped connection) failed the
  deployment at once; the pull is now tried again for about a minute and a half, and the deploy
  log says so. A missing image or tag, or a refused login, still fails at once.
- **A one-shot service that finishes quickly no longer fails its deployment.** A service that
  runs once and exits (a template's admin setup) took the port its image exposes, and when it
  finished within its first five seconds, before it counted as running, the deployment was marked
  failed although the job had succeeded. A clean exit of a service that is not restarted is now a
  finished job unless something waits for its port.
- **Turning automatic takeover off, removing a standby or promoting it is no longer refused with
  "a takeover of this database is under way"** when no takeover runs. Servera reads each
  database's takeover state every two seconds; a change that arrived during that read was refused.
  It now waits for the read, and is refused only while a takeover really runs.
- **A service built from GitHub shows GitHub's mark again** on the projects page, in search and
  in variable references. Since GitLab, Gitea and Forgejo were added, these places knew only that
  the source was a repository, not where it lives, and drew a plain branch.
- **A template's or Compose file's service is reached by its Compose name** (#89), as the
  templates' README says, even when `x-servera` gives it another name. It was reached by the slug
  of that name (`firefly-iii` instead of `firefly`), so another service that called it by its
  Compose name could not find it. Paperless-ngx and Wiki.js are now `paperless` and `wikijs` on
  the private network. Services that already exist keep their names.

### Upgrade notes

- A script that starts an upgrade through the API (`POST /api/v1/system/upgrade` or
  `/system/upgrade/nodes`) must now send `code` as well as `password` when the account has two-step
  sign-in on: a current code from the app, or a recovery code.
- Tokens created in the dashboard now expire after 90 days unless you choose otherwise. Existing
  tokens, and tokens made with `servera token create`, are unchanged.

## v0.1.0-rc.14 (2026-12-13)

### Added

- **A database service can be deleted without its final backup** when that backup fails (a
  database that crashes on start, for example), as a project already could: the delete stops,
  says why, and offers **Delete Without Backup**. Earlier backups are kept.
- **Shlink template.** A URL shortener with visit stats and a REST API, in one step: Shlink on
  Postgres, managed from its web client with a generated API key.
- **Firefly III template.** A personal finance manager for budgets, bills and recurring
  transactions, in one step: Firefly III on Postgres, with a small cron service for its daily jobs.
- **Static as a builder.** Settings → Build → **Static** serves a folder of HTML, CSS and JS as it
  is, with Caddy and no build step, even in a repository Railpack would build as another language.
  Pick the folder (left empty, `public` if there is one, otherwise the root directory), and turn on
  **Single-page app** to answer unknown paths with `index.html`
  (`builder: "static"`, `staticDir`, `spaFallback` in `servera.ts`)
  ([builds](docs/guides/builds.md#static-sites)).
- **A terminal in the dashboard.** A service's Terminal tab opens a shell in its running container,
  and a database's also opens its client (`psql`, `mysql`, `valkey-cli`, `mongosh`): the same
  sessions as `servera ssh` and `servera connect`, with the same rules. Any member can open a shell
  in an app; a database's shell and client need a project admin, and the tab is not shown to others
  there. Every session is written to the audit log ([CLI guide](docs/guides/cli.md#shells-and-commands)).

### Changed

- **Variables are edited in place.** A reference shows as what it points at (the service's icon
  and the variable), a value is edited on its row, a new variable is added from the row at the
  top, and pasting a `.env` adds every line at once.
- **Confirmation dialogs are plainer.** The question, what happens, then Cancel and the action
  on the right, without the large symbol over the title; a warning sign appears only when
  something went wrong. The action is red only when something is lost for good (a delete,
  turning off point-in-time recovery); a restore, which takes a safety backup first, a password
  reset or a roll back use the primary colour. A database's final backup that fails before a delete is its own step,
  with the error behind "Why it failed".

### Fixed

- **A delete asks for the name again after Cancel.** Cancel kept the name typed into the
  dialog, so the delete opened again was already confirmed. Escape and a click outside cleared
  it already.
- **Images that start s6-overlay from their command now start.** An image whose entrypoint
  script hands over to `/init` (serversideup's PHP images, Firefly III) ran under Docker's init and
  stopped right after starting; it now runs as its own init, as Paperless-ngx's already did.
- **A new service's private name works on every server as soon as the service is created.** On
  an installation with several servers, apps on a server other than the one that runs a new
  database could be told "no such host" for its name (`cache.railway.internal`) for several
  seconds after it was created, and some resolvers keep that answer. The name now resolves on
  every server of the environment before the service's first container starts.
- **Deleting a MySQL or MariaDB database while it is restored to a point in time ends the
  restore at once.** The restore waited 10 minutes for the deleted database to start before it
  gave up.

## v0.1.0-rc.13 (2026-12-12)

### Added

- **Point-in-time recovery is a setting** of a Postgres database (Backups → Point-in-time recovery):
  how far back it reaches (7 days by default, up to 30) and **Turn Off**, which deletes its archive
  and keeps the daily backups. It starts off in preview environments. The card shows how much space
  the archive takes ([backups](docs/guides/backups.md#the-recovery-window-and-turning-it-off)).
- **API errors that scripts tell apart carry a `code`**, which stays the same when the message is
  reworded. The first is `final_backup_failed`: deleting a project or a database stopped because
  a final backup failed, and nothing was deleted ([errors](docs/guides/api-tokens.md#errors)).

### Changed

- **A service's Backups tab leads with restoring to a point in time**: a picker that offers only
  the days and times inside the recovery window, with presets, then the backups that restore in
  place. Base backups are no longer listed; they are the restore points recovery mentions.
- **A service's Overview is facts in rows** instead of a sentence that grew with each one: the
  status with what runs, then its addresses, where it runs and its disk, one row each. Activity is
  four numbers with a small trend; hovering one shows the value and time, with its peak and limit
  marked.
- **Deployments read as a timeline grouped by day**, with the live deployment leading and a
  deployment on its way above it. Only states that need attention get a word; actions appear on
  hover.
- **Dates read day before month, with a 24-hour clock**, as the logs already did: a date's full
  time reads "4 Mar 2026, 17:05:09" instead of "Mar 4, 2026, 5:05:09 PM", and recent times
  "3 min ago" instead of "3 min. ago".

### Fixed

- **Deleting a service that had crashed now stops counting it on its server**, also when its
  whole project is deleted. Its deployment was left crashed, so the server could not be removed
  ("the node still runs services") and the service's image was never cleaned up.
- **A busy Postgres database no longer fills its server's disk with WAL.** A database written to
  every minute, however little, archived a 16 MB file a minute, 24 GB a day, and kept them for 15
  days. The archive is now compressed, which makes those files a few dozen kilobytes, and kept for
  the recovery window. Existing archives are compressed and trimmed by the upgraded agent, without a
  restart.

### Upgrade notes

- With more than one server, run **Upgrade Servers** after upgrading: an agent that compresses the
  WAL archive is needed on every server before point-in-time recovery can read the compressed files.
- Archives older than the recovery window (7 days unless you change it) are deleted within a few
  minutes of the upgrade.

## v0.1.0-rc.12 (2026-12-12)

### Added

- **Ten more templates, 33 in all, every one from a contributor:** Wiki.js, Docmost, Activepieces,
  Ghostfolio, Flowise, Linkwarden, Excalidraw, FreshRSS, Gotify and ntfy. Where the app makes its
  admin on the first visit or sign-up, the guide says to do it right after deploying
  ([signing in](docs/guides/new-project.md#signing-in)).
- **GitLab, Gitea and Forgejo** connect like GitHub (Settings → Git → Add Git Server): with an
  access token, their repositories show in the repository picker, private ones build, every push
  deploys through a webhook Servera adds itself, and each deployment's result shows beside the
  commit. A server on your own network may use plain HTTP. With several workspaces, each uses the
  servers the administrator gives it ([guide](docs/guides/git-servers.md)).
- **Previews and Wait for CI on GitLab, Gitea and Forgejo.** Each open merge request (GitLab) or
  pull request (Gitea, Forgejo) gets a preview environment with a comment linking it, as on
  GitHub, and Wait for CI reads the commit's pipeline jobs and statuses before a push deploys.

### Changed

- **A web app with no public address says so on its overview**, with **Generate Domain** right
  there; before, the button was only in Settings → Networking.
- **Shorter generated domains for one-service projects**: a service named as its project gets
  `<project>.<base domain>` instead of `<project>-<project>.<base domain>`. Existing domains keep
  their names.
- `/projects` opens the projects list instead of "page not found".
- **A failed deployment says why in the app's own words**: the line of its last output that names
  the error (`Error: connect ECONNREFUSED…`, `ModuleNotFoundError…`) is part of the failure, on the
  service's card, its overview and the notifications. A build that cannot be detected, or a
  service out of memory, also offers a button to the setting that fixes it.
- On an older deployment, **Redeploy** and **Roll Back to This** say how they differ: its code with
  today's settings, or its code and settings as they were.
- **Cron jobs from the dashboard**: Add → **A Cron Job** sets up a repository or an image with its
  schedule in one step, and a cron job's overview shows it as **Scheduled**, says when it runs and
  has **Run Now**, which only the CLI had before.
- **Palettes match whole words**: typing "cron" no longer lists Grafana and Directus because their
  letters appear in that order.
- Settings → GitHub is now **Settings → Git**, and "From GitHub" in the new-project and service
  palettes is "Git Repository": a repository's address from any host is accepted there.

### Fixed

- **A push no longer skips Wait for CI** when Wait for CI was switched on moments before: the
  poller deployed it with the settings it had read at the start of its round.
- **Deleting a service, an environment or a project drops its pushes waiting for CI.** Before,
  once CI passed, Servera still tried to deploy the push and marked the commit failed on the Git
  host ("service not found").
- **The search (⌘K) scrolls again** over the projects page: the dialog's scroll lock cancelled the
  list's own wheel and touch scrolling.
- **Import data from URL is offered for MySQL, MariaDB and Redis databases too.** The Backups tab
  showed it for Postgres and MongoDB only, though the import takes all five. On MongoDB it now names
  Railway's `MONGO_PUBLIC_URL` instead of `DATABASE_PUBLIC_URL`.
- **Choosing a workspace's GitHub accounts reads as a choice.** The New Workspace dialog lists the
  accounts as checkboxes with their kind and reach, Settings → Git shows workspaces against
  accounts as a table, and an avatar no longer outgrows its row.
- **Saving service settings keeps Postgres extensions and private hostnames.** After redeploying,
  Postgres still loads its configured extensions and apps can still reach the service by its
  imported Railway name.
- **A token that cannot be created says so once.** Settings → API Tokens showed the error in its
  form and as a notification too, and a project's Tokens showed the notification twice.

### Upgrade notes

- With more than one server, run **Upgrade Servers** after upgrading so every server's agent can
  build a connected GitLab, Gitea or Forgejo server's private repositories.

## v0.1.0-rc.11 (2026-12-11)

### Added

- **Fourteen more templates, 23 in all:** Vaultwarden, NocoDB and Grafana from contributors, and
  Forgejo, Nextcloud, Mattermost, listmonk, Paperless-ngx, Keycloak, Miniflux, Healthchecks,
  Open WebUI with Ollama, Meilisearch and Memos. Each creates its first admin with a generated
  password where the app allows it, so no setup page is left open
  ([signing in](docs/guides/new-project.md#signing-in)).
- **Workspaces.** The workspace's name in the bar is a menu: switch workspaces, make one, rename or
  delete one, give one a logo, and move a project between them from its settings. Someone with one
  workspace sees only its name, as before ([guide](docs/guides/workspaces.md), [ADR 0042](docs/adr/0042-workspaces.md)).
- **Invite people to a workspace.** Owners and admins invite an email address with a role; the
  invitation is a link (emailed too when SMTP is set up) that makes the account or adds the
  workspace to it. Members, roles and pending invitations are in workspace settings, and everyone
  has their own account settings ([guide](docs/guides/workspaces.md#members-and-invitations),
  [ADR 0043](docs/adr/0043-workspace-members-and-invitations.md)).
- **The template palette has categories.** Templates are grouped by category, and a menu beside the
  search shows one.

### Changed

- **Workspaces are kept apart.** Only the administrator creates workspaces; GitHub accounts are given
  to workspaces (Settings → GitHub), so a member of one never reaches another's private
  repositories; a service cannot run another service's build; names under the installation's domain
  are generated; server details and metrics are the administrator's; a database's shell, image and
  start command need an admin; live events and invitations stay within their workspace
  ([ADR 0042](docs/adr/0042-workspaces.md#amendment-isolation-between-workspaces-2026-12-11)).
- **The installation's administrator is a person, not a workspace's owner.** Servers and the
  installation's settings belong to whoever set Servera up (and, on an upgrade, to whoever owns a
  workspace today), so making a workspace never hands them out. Project slugs are now unique across
  the installation, as generated domains are made of them.
- **A server is sent what to run only when it changed.** The control plane used to send every server
  its full desired state every 15 seconds; it now sends it when something differs, and to several
  servers at once, so one slow server no longer holds the others' updates back.

### Fixed

- **Images that bring their own init start.** Images built on s6-overlay (Paperless-ngx, the
  linuxserver.io images) stop at once unless their `/init` is the first process; Servera now leaves
  out Docker's init for an image whose entrypoint is `/init`.
- **An image without a build for the server's processor says so.** Deploying an x86-64-only image on
  an ARM server failed with the registry's platform string; it now names the processor and what to
  do.
- **Settings no longer shifts sideways between panes.** A pane taller than the window (Backups,
  Account) showed a scrollbar the short ones did not, which narrowed the page and moved it a few
  pixels; the scrollbar's space is now kept on every pane.

### Upgrade notes

- **The person who owns your workspace today administers the installation after the upgrade**, as
  before; nothing to do. From now on only the administrator creates workspaces.
- **Every existing workspace keeps using every GitHub account** of the App and
  `SERVERA_GITHUB_TOKEN`. Once you have several workspaces, say which accounts each may use in
  Settings → GitHub → Workspaces.
- Custom hostnames under the installation's own domain can now be chosen by the administrator only;
  domains already set up keep working.
- A database's shell (`servera ssh` into a database), image and start command now need the admin
  role in the workspace; members keep deploying and changing everything else.
- With several servers, run Upgrade Servers: the change that starts s6-overlay images is in the
  agent.

## v0.1.0-rc.10 (2026-12-11)

### Added

- **A preview per pull request.** Project → Settings → Previews gives each open pull request an
  environment of its own: its branch runs with empty databases under new passwords and its own
  domains, pushes to it deploy, its commit statuses link to the preview (and, with the GitHub
  App's Pull requests: write permission, one comment lists every service's link), and it is
  deleted when the pull request closes. Pull requests from forks get none. A limit (5 by default)
  bounds how many run at once.
- **Import a Docker Compose file.** Paste one, upload it, fetch it from a URL or drop it on a
  project's canvas, and each service becomes a Servera service, with its database turned into a
  managed one (backups, point-in-time recovery) carrying the file's credentials. A preview draws
  the services as the canvas will look before anything is created: click a card for what it
  becomes, which variables were changed to keep connections working, and what is not carried over.
  The file's `${VARIABLES}` are asked for, with random secrets on request. Also
  `servera compose import` and the `import-compose` MCP tool.
- **Databases reached from outside are encrypted.** A database's TCP proxy now speaks TLS the way
  each database starts it (Postgres, MySQL, MariaDB, Redis and MongoDB), with a certificate for the
  proxy's host name that clients can verify: Let's Encrypt's, also for a server addressed by its IP.
  The `*_PUBLIC_URL` connection strings ask for TLS (`sslmode=require`, `rediss://`, `tls=true`),
  and node-postgres, which checks the certificate, connects with them as they are. Nothing about the
  database changes and nothing restarts.
- **Require TLS**, per proxy, refuses clients that do not encrypt, with an error that says how to
  connect. New proxies require it; the dashboard, `servera tcp-proxy update` and the
  `update-tcp-proxy` MCP tool turn it on or off.
- **Redis itself**, next to Valkey: the Database palette offers **Redis** (Redis's official image,
  8.2 by default, 8.12 on request) beside **Redis (Valkey)**, which stays the default. Redis 8 has
  time series and vector sets built in, which Valkey does not have; both get the same variables,
  backups, browser, Health view and TLS proxy. Also `servera add -d redis-official`, and
  `redis({ engine: "redis" })` in `servera.ts`.
- **WordPress template.** Websites and blogs with themes and plugins, in one step: WordPress with
  its files on a volume, and MySQL 8.4.
- **GlitchTip template.** Error tracking that works with Sentry's SDKs, with uptime monitoring, in
  one step: GlitchTip with its Postgres (started with the lock pool GlitchTip needs) and Redis.
- **Templates from the CLI and agents.** `servera add -t n8n` creates a template's app with its
  databases (`servera add -t list` lists them), and the MCP template tools find and deploy app
  templates as well as databases.
- **Compose files can name a service's own domain:** `${SERVERA_PUBLIC_DOMAIN}` (and
  `${SERVERA_PRIVATE_DOMAIN}`) becomes the service's own reference instead of a variable to fill
  in, a service's `x-servera: { name: … }` names its card, and a Postgres `command` of
  `-c name=value` options becomes the managed database's start options.

### Changed

- **Templates are Compose files** in `templates/<key>/`, each with its icon: adding one needs no Go,
  and CI runs every template end to end on each change and every night. A template creates what
  importing its file would; the eight templates create the same services as before, their
  databases now named after the app (`n8n` rather than `app`).
- A Railway project's Redis is imported as Redis of the same series (it was Valkey), so data that
  only Redis can read copies across.
- **The control plane does far less work to tell each server what to run.** Every 15 seconds, and
  after every change, it read and decrypted every running deployment's variables once per server;
  it now reads the cluster's state once per round and keeps deployments' variables, which never
  change, decrypted in a bounded cache.

### Fixed

- **Deleting frees the disk.** The data of a deleted volume, and of the volumes of a deleted
  service, environment or project, stayed on its server forever. It is now removed a day after the
  deletion (the day leaves time to copy it out by hand), and so is the copy a moved service leaves
  on its old server.
- **An app no longer fails its first deploy because its database was still starting.** An app
  whose variables reference a database that is being deployed at the same time (a template, a
  Compose import, deploying everything) waits for it to go live, up to ten minutes, before it
  starts and before its pre-deploy command.
- **A deploy by hand shows its commit author's avatar.** Only a push named the author's GitHub
  account; Servera now asks GitHub whose account a commit's address belongs to, and fills in the
  running deployments that lacked it.
- **A lost server's alert closes when it comes back**, also after the control plane restarted while
  it was away, and a later loss of the same server lists its own services instead of the first
  loss's.

### Upgrade notes

- Pull request previews are off until a project turns them on. A GitHub App created before this
  release can read pull requests but not comment on them: grant **Pull requests: Read and write**
  in its settings on GitHub for the comment (the commit statuses carry the links either way).
- **Volumes deleted more than a day ago are removed within an hour of the upgrade**, on every
  server, and their space comes back. If you deleted something you still need, copy it out first
  (Volumes guide → Deleting a volume).
- Database proxies that exist already keep letting plaintext clients in, so nothing that connects
  today stops. Turn on Require TLS for each (service → Settings → Public network, marked with an
  open lock) once its clients connect with TLS; turning it on moves an unedited `*_PUBLIC_URL` to
  the TLS form.
- With several servers, run Upgrade Servers: TLS and removing deleted volumes are in the agent, and a
  server keeps its deleted volumes until its agent is upgraded. Each database proxy restarts once
  when its agent is upgraded, which drops connections open through it.
- A server addressed by its IP gets a six-day Let's Encrypt certificate for that IP, renewed by its
  edge, which needs port 80 or 443 reachable as it does for HTTPS.

## v0.1.0-rc.9 (2026-12-11)

### Added

- **Two-step sign-in.** Settings → Account turns on a code from an authenticator app after the
  password, with ten recovery codes shown once; signing in asks for the code, and six digits sign in
  without a click. The setup checklist and the first steps after installing ask the owner to turn it
  on. API tokens are not asked for a code.
- **Your account:** change the password (other browsers are signed out), see every browser signed in
  as you and sign any of them out.
- **Locked out?** `servera-server account reset-two-step <email>` and `reset-password <email>`, run on
  the control plane's server, open the account again.
- **Point-in-time recovery for MySQL and MariaDB.** A database can be restored to any second since
  its oldest backup into a new database, as Postgres can: the binary log is copied out every minute
  (and off-site when that is set up), each backup records its place in the log, and a restore loads
  the newest backup before the chosen time and replays the log up to it. New MariaDB databases start
  with the binary log on; an older one turns it on from Backups → Point-in-time recovery.
- **Backups of app volumes.** An app's volume (uploads, an n8n or Gitea data directory, a SQLite
  file) is backed up like a database: on a schedule, encrypted off-site when that is set up, kept a
  number of days, and restored from its sheet's new Backups tab (what it holds is backed up first,
  and the app stops and starts again around the restore). New volumes are backed up every day and
  kept 7 days; existing ones stay off until turned on. A backup can copy the files while the app runs
  (and names any that changed during the copy) or pause the app so every file is copied whole.
- **The Database tab for MySQL, MariaDB and MongoDB.** Their data can be browsed and edited like
  Postgres's and Redis's: tables with filters, sorting and staged row changes for MySQL and MariaDB;
  collections of every database for MongoDB, with documents filtered the way the shell does it,
  shown as cards with a tree that opens and closes and colours values by kind, in the shell's
  notation, and inserted, edited or deleted as Extended JSON. Query runs SQL or a mongosh
  expression, read-only unless writes are allowed, and Health lists what needs attention (long
  queries with Cancel Query, connections near the limit, tables without a primary key), the server's
  numbers and the largest tables or collections.

### Fixed

- Built with Go 1.27.5, which fixes six vulnerabilities in Go's HTTP, HTTP/2, JSON and multipart
  code that let a client exhaust a server's CPU or memory, or mix up connections behind an HTTPS
  proxy.
- A terminal opened on a replica that runs on another server reaches it, instead of failing to find
  its container; a replica number that does not exist is refused.
- Excluding a field in log search (`-@route:/health`) no longer hides every line without that field,
  plain-text lines included.
- The Postgres browser runs a statement wrapped in block comments instead of calling it empty, and
  understands Postgres's nested comments.
- Deleting old logs once an hour no longer holds up the logs arriving meanwhile, which could drop
  some of them.
- Apps started from a template show their own mark on the canvas, on project cards and in search,
  instead of Docker's.
- The edge cuts off a client that sends its request headers slowly to hold connections open
  (slowloris): headers must arrive within 15 seconds, and idle connections close after two minutes.
- A dialog's close button no longer sits on a plate, like the service sheet's.
- The installer waits for the server's own package updates to finish instead of failing on their
  lock, which a new server often hits in its first minutes.
- After an agent reconnected, a service's logs could skip up to a second of lines.
- Requests to a service on a wildcard domain (`*.example.com`) now appear in its HTTP logs and
  metrics.
- A server's status is read in parallel, faster with many containers, and the agent no longer keeps
  data about containers and services that are gone.
- In a choice of two options shown as cards, the one not chosen now reads as an option, with a radio
  mark and an edge, in both themes.

### Upgrade notes

- A MySQL or MariaDB database becomes restorable to a point in time from its next backup (the daily
  one, or Back Up Now). An existing MariaDB needs its binary log turned on first (a restart).
- With several servers, run Upgrade Servers (Settings → Updates) after upgrading: volume backups and
  the edge's new timeouts are in the agent, and a server with an older agent says so when a backup
  of a volume on it is asked for.
- Turn on two-step sign-in (Settings → Account): this release adds it, off until each person turns
  it on.


## v0.1.0-rc.8 (2026-12-10)

### Added

- **Wait for CI.** A service that deploys on push can wait for the commit's GitHub checks: Settings →
  Source → Branch → Wait for CI. The deployment shows as Waiting with the check it waits for,
  deploys when every check passes, and is Skipped, with the check that failed, when one fails; the
  running deployment keeps running. Off unless you turn it on.

### Changed

- **A roomier service sheet.** Settings open wider, with a table of contents beside them that follows
  the scroll (a row of chips when the sheet is narrow), larger titles and more space between
  settings.
- **Extensions:** the Database settings list the installed extensions only; **Add Extension** opens a
  dialog with a search (it matches categories too), the categories down the side with how many each
  has, the popular ones first, and stays open while you install several.
- **Image:** a database's image is one card, its name and what it is, with a newer image or build
  shown under it in blue with **Update**, for Servera's PostgreSQL image and for images from a
  registry alike.
- **Source:** the repository is chosen from the ones the GitHub App can read, searched as you type
  (or typed as owner/name for a public one), and the branch from the repository's branches; both
  were typed by hand. The repository reads as a card with Change and Disconnect, and the branch
  shares one with deploying on push, turned on and off there.
- **Escape** closes an open menu or picker before the sheet under it.
- **The service sheet's header** has no Deploy button: pending changes are deployed from the bar
  that lists them, the live deployment is redeployed from Overview, and the newest commit or image is
  deployed from the live deployment's menu (Deploy Latest Commit, Deploy Latest Image). A bucket not
  created yet has its own Create Bucket. Close is a larger cross with no plate.
- **Overview:** the addresses read like Networking's (whether the private name answers yet and the
  short names it also answers to; a TCP proxy as `host:port → :port`), and Recent deploys are the
  same cards as Deployments, with the reason a deployment failed. An idle service's CPU axis no
  longer reads 0% on every line.
- **Deployments:** each deployment in History is a card of its own. A deployment from GitHub shows
  its commit's author, with their avatar and GitHub's mark (from the push, or from a GitHub private
  commit address); one from an image shows the service's logo. Icons no longer sit on a plate, in
  the service sheet's header and everywhere else.
- **A volume's own sheet.** The strip under a service's card opens its volume: its usage over an
  hour, 6 hours, a day or a week, the server's disk it grows into, where it is mounted, which
  server keeps it, and, for an app's volume, Delete. Settings → Storage opens it too.
- **Networking:** a TCP proxy reads `host:port → :5432`, with copy and remove; a database adds one with
  a button instead of a switch. The private name says whether it answers yet and the short names it
  also answers to.

### Fixed

- A database on an older release's build of Servera's PostgreSQL image now shows in the project's
  attention list and on its card, as a newer image from a registry already did; it only showed on the
  database's own settings.
- With a custom (cron) backup schedule, the retention field's "days" slid down beside the cron field.
- With a service open, panning the canvas to look at other services was undone every few seconds:
  the canvas refreshed and centred the open service again. It is centred when opened, and again
  when you click it.

### Upgrade notes

- Upgrade with Settings → Updates → Upgrade, then, with several servers, Upgrade Servers: a server
  whose agent is older builds as before, but its deployments from GitHub show no commit author.
- To use Wait for CI with a GitHub App created before this release, add the **Checks: Read-only**
  permission and the **Check suite** and **Status** events to the app on GitHub, then accept the new
  permission on its installation (docs/guides/github.md). Apps created from now on ask for them.

## v0.1.0-rc.7 (2026-12-10)

### Added

- **High availability for Postgres.** With a second server, a database can have a standby that
  follows it, in sync: every commit waits for it, and stops waiting within about 10 seconds if the
  standby's server goes away. If the database's server is lost, one confirmed click makes the
  standby the database under the same name, address and variables, with no acknowledged commit lost;
  the lost server never starts the old database again, and its data is kept; a base backup is taken
  on the new server at once, so point-in-time recovery works from the takeover on, and, with off-site
  storage, to every time before it too (the standby keeps the WAL the database has not shipped yet).
  The standby follows the database's image, settings and extensions: an update reaches the standby
  first, and a database whose standby cannot run it keeps running as it was. Settings → Database →
  High availability.
- **Automatic takeover (beta).** With three servers or more (a small one that takes no work counts,
  joined with the installer's `--witness` on 1 GB of RAM), a database's standby takes over by itself
  when the database's server is lost: a majority of the servers decides, and no acknowledged write
  is lost. Off until you turn it on: Settings → Database → High availability → Take over
  automatically. Tested on real servers of three providers with power cuts and network cuts.
- **Backup schedules in words.** A database's backups can run every day (default), every 6 hours or
  every hour, or on a cron expression as before; the Backups tab says plainly how much losing the
  server could cost. Frequent backups are thinned after two days to one a day, and Postgres still
  takes its base backup once a day.
- **A notice when databases have no off-site copy.** Projects tells owners, once databases run, that
  their backups live only on this server, with a way to set up off-site storage or to dismiss it for
  good.
- **Old images are cleaned up.** Every 6 hours each server removes the images of old deploys it no
  longer needs, keeping what runs, the last 24 hours and each service's last three live deploys.
  Until now they piled up on the disk.
- A service's Overview and Deployments tab show which server each replica runs on.
- **The dashboard follows changes live.** What an AI agent, the CLI, a teammate or a finishing
  deploy changes appears while the page is open: new projects, services, domains, variables and
  deployments, without reloading.
- **Domains through Cloudflare from AI agents and the CLI.** Adding a custom domain with `servera
  domain` or the MCP tool `generate-domain` creates its DNS records in Cloudflare when the name has
  none yet. A name that already points somewhere is only changed after the person agrees (`servera
  domain dns --replace`, MCP `setup-domain-dns`).
- **Images on two servers.** With more than one server, a service's built image is copied to a
  second server over the encrypted mesh and checked before it is used, so it survives the loss of
  the server that built it.
- **Replicas across servers.** With more than one server, the replicas of a service without a volume
  run on different servers, so one server going down leaves the others answering. The deploy log
  says where each one went.
- **Surviving a lost server.** A server that stops answering stops receiving traffic after 15
  seconds where other replicas can take it. After 3 minutes (`SERVERA_NODE_LOST_AFTER`), its
  services without a volume run again on the other servers with the same image and settings, nothing
  rebuilt; services with a volume are named in a notification, with how to bring them back. When the
  server returns, it removes its old copies and nothing moves back.

### Changed

- Moving a service without a volume, or draining a server, runs the live deployment again on the
  other server with the same image and settings, copied over instead of rebuilt: it is faster, and
  the code that runs does not change. Settings you had not deployed stay pending.

### Fixed

- **Security:** a server missing one of Servera's own images (an app's build, or on an installation
  built from source the stack and Postgres images, all named `servera/…`) asked Docker Hub for it,
  where whoever holds the `servera` account could have published an image of that name, which the
  server would then have run. No server pulls those images any more: they are built here or copied
  from another server over the mesh, or the deployment says they are missing.
- The installer's `--ref` takes a full commit hash as well as a branch or tag, so the servers of an
  installation built from source can all be built from one commit; a branch that moved while they
  built left them on different versions, and a new database could not be placed on a server lacking
  the control plane's PostgreSQL image. That error now says what to do.
- The control plane could freeze for good when an agent connected while it computed a node's desired
  state: it held the hub's lock while asking the hub again whether a node takes traffic, and the
  agent waiting for the lock in between blocked both. Apps kept running; deploys, routes and the
  dashboard's node list stopped.
- The high-availability setting showed the last answer of the takeover register as current, so a
  control plane cut off from the voters showed *Ready* while the database committed without its
  standby. It now says *Unknown right now* with the time of the last answer.
- A connection open through a service's private address to a target that went away (a database
  taken over, a replica gone) was meant to be forgotten by the address, so its next packet reached
  the new target and was reset; it was looked up by the wrong address and never was. A client kept
  talking to the lost server until its own timeout. The high-availability guide now also says which
  timeouts to set in an application.
- When an agent reconnected, the end of its replaced connection marked the server offline although
  it was connected through the new one.
- A request the control plane cancelled (a register question asked of several agents and answered by
  a majority) closed that agent's whole connection if it was still waiting to be written; every agent
  dropped and reconnected at once. Cancelling a message now only keeps it from being sent.
- On servers set up by the installer, the agent's own traffic to the other servers over the mesh
  left with its container's address, which is the same on every server and which no other server
  can answer: automatic takeover's voters could not reach each other, and a database stopped itself
  for want of a majority. Only a server's environments keep their address across the mesh now; the
  rest leaves as the server's mesh address. A server is never given mesh index 72 either, whose
  environments' range is the address pool the installer gives Docker.
- On an installation built from source with more than one server, a standby, a takeover or a move of
  a Postgres database failed: the database was pinned to the digest of the image its server had
  built, which no other server has. Servera's own Postgres images on such an installation are now
  run by their version tag on every server.
- Moving a service with a volume, or copying an image, between two servers set up by the installer
  could be turned away by the installer's firewall, which denies incoming connections and had no
  rule for the mesh. Servers now let each other in on the mesh (only servers: not the containers
  running on them).
- A server could run out of networks: every environment ever deployed on it kept one of its 256
  subnets, even after being deleted, so after enough preview environments new deployments failed.
  Servers now remove the networks of deleted environments, and their subnets are used again.
- A server that lost power looked online for up to about 15 minutes (until its connection timed
  out), so the "node offline" alert came late. The control plane now drops an agent silent for 45
  seconds.
- When a new deployment went live, an older deployment that had crashed stayed in its server's
  desired state.
- Moving a service that was never deployed and has no source failed; the service now starts on that
  server when it is first deployed.


### Upgrade notes

- From v0.1.0-rc.6, upgrade with Settings → Updates → Upgrade, then, with several servers, upgrade
  every server's agent (Settings → Updates → Upgrade Servers): the security fix is in the agent, and
  replicas spread, images are copied and takeovers are voted only between servers whose agents can
  do it.
- An installation built from source: run the installer again on every server, the control plane's
  first, with `--build` and the same `--ref`, a full commit hash.
- Point your domains' DNS at more than one server, or at a load balancer, if they must stay up when
  a server is lost.

## v0.1.0-rc.6 (2026-12-09)

### Fixed

- An AI agent that deployed a directory and asked to wait for the result (`deploy-directory` with
  `wait`) waited forever, even after the deployment was live, and the agent's next steps (such as
  generating a domain) never ran. It now returns as soon as the deployment ends, and after 20
  minutes at most.

### Upgrade notes

- From v0.1.0-rc.5, upgrade with Settings → Updates → Upgrade. Then update the CLI with the
  install command on your installation's Agents page so AI agents get the fix.

## v0.1.0-rc.5 (2026-12-09)

### Added

- **A new way to start a project.** New opens one palette over the Servera mark: a GitHub repository
  (your repositories, or a pasted URL), a database, a template, a Docker image (with examples), a
  bucket, an import from Railway, or an empty project. Paste a repository or an image and it is
  offered right away; describe what you want and the palette copies a prompt for your AI agent.
  Every choice creates the project, deploys it and opens it.
- **Templates**: n8n, Uptime Kuma, Umami, Metabase, Gitea, Ghost and Directus, each with the
  database it needs, wired by references, with new secrets and a domain, in the new-project palette
  and a project's Add palette.
- **References as you type.** Typing `$` in a variable's value lists every variable it can reference
  (the service's own, shared ones, other services' and the ones Servera provides), matched as you
  type (`pgs` finds Postgres), picked with the arrow keys and Enter. References are highlighted in
  values, in amber when they point at nothing.
- **Upgrade from the dashboard.** Settings → Updates → Upgrade, confirmed with your password,
  upgrades Servera the way `upgrade.sh` does: backup first, and back to the previous version on its
  own if the new one does not start. The page follows each step, reconnects after Servera restarts
  and says how it ended, with the log. Then **Upgrade Servers** upgrades the other servers' agents
  one at a time. It works for releases that publish their images by digest, from the next release
  on.

### Changed

- Project canvases are laid out more clearly: services that reference each other no longer push
  cards far down, wide levels wrap, and apps connected to nothing stand beside the graph.
  **Arrange** in the canvas controls lays an existing project out this way, with Undo.
- The Agents page is calmer: the agents' own marks, one prompt to copy, the steps for the agent you
  pick with highlighted commands, and the details in tooltips. The AI colour is now a light in the
  background and a line on the prompt's edge, not a fill.
- Releases publish `images.txt`: their server and agent images by digest.
- `SERVERA_RELEASES_URL` in `/opt/servera/.env` points the update check at another release feed
  (a mirror's).

### Fixed

- An upgrade that failed half way through switching (for example a step that failed in the
  upgrader's own tools) stopped without going back; any failure once the switch has begun now
  restores the previous stack, images and database.

### Upgrade notes

- Upgrade to this release with the command once; from it on, the dashboard's button can upgrade.

## v0.1.0-rc.4 (2026-12-09)

### Added

- **Image updates.** Servera checks every six hours whether the tag a service runs (`mysql:9.7`,
  `ghcr.io/acme/api:latest`) points to a newer image, and Settings → Image offers it with
  **Update**. For databases it also shows as a "needs attention" item, since it usually carries
  security fixes. Nothing is updated by itself.
- Each database's Settings → Version shows **how long its release is supported**, and lists it
  as needing attention six months before support ends and after.
- Copying **MySQL and MariaDB data** from Railway (Copy the database data too) or from any
  connection URL: every database with its routines, triggers and events, over TLS, verified row by
  row. The target is changed only once the source's whole dump has arrived. Accounts other than
  `root` are listed in the log, not copied.
- An **Agents** page: a prompt to paste into Claude Code, Cursor, Codex or any agent that has it
  install the CLI, ask you to approve its sign-in and deploy your project; the same steps by hand
  for each agent; tokens for agents without a browser; what to put in a repository
  (`servera.ts`, `AGENTS.md`); and who is signed in.
- `curl -fsSL https://<your-servera>/cli/install.sh | sh` installs the CLI that matches your
  installation, checked against the release's SHA-256 checksums.
- `servera mcp install --agent codex|gemini|windsurf`, besides Claude Code, Cursor and VS Code.

- MySQL and MariaDB with their LTS releases: MySQL 9.7 (default) and 8.4, and MariaDB 12.3
  (default), 11.8, 11.4 and 10.11 as a database of its own. Settings → Database → Version offers
  the next LTS release as an in-place upgrade, with a backup first. A deploy refuses an image that
  cannot open the data (the other family, an older release, MySQL more than one LTS ahead) and the
  database keeps running.
- New Redis databases run Valkey's bundle: JSON documents, search and Bloom filters, with Valkey 9
  by default and 8 on request (`redis({ version: "8" })`). Settings → Database → Version shows the
  version and modules, and offers existing databases the bundle. Before another image replaces a
  Redis database, Servera checks it can load the data (its version and the modules in use), and
  the database keeps running if not.
- PostgreSQL databases can run custom images built on the official one (Citus, ParadeDB, PGroonga,
  your own). Before a deployment stops the database, Servera checks the image can open its data:
  the same major, an existing data directory, a compatible libc for the database's sorting, and
  every extension in use. If not, the database keeps running and the deployment says why. Rebuild
  can also move a database onto a custom image, and the image's own start libraries are kept.
- A new mark: a circle split by an S-shaped road. It opens on the sign-in page and once in the
  dashboard's bar, and is the loader while a page loads. New favicon and home screen icons.
- Welcome steps after creating the owner: backups and the recovery key, notifications, Cloudflare,
  GitHub and a first project, each optional; what is left stays on Projects as a checklist.
- Settings → Updates: the installed version, the newest release with its notes, and the command
  that installs it. The Settings tab shows a dot when a newer release exists. Turn the check off
  with `SERVERA_UPDATE_CHECK=off`.
- `upgrade.sh` without `--version` upgrades to the newest release; `--check` only reports.
- Set Up with Cloudflare: with a Cloudflare API token (Settings → Cloudflare), Servera creates a
  custom domain's DNS record after showing the change, keeps the old record for Move Back, and turns
  the Cloudflare proxy on once the certificate is in place.
- Custom domains show whether they really work (DNS and certificate checks), with the record to
  create and Check Again. `servera domain status` includes the server's verdict.
- Observability dashboards, a Logs explorer and a central store for runtime logs.
- Import every Railway environment in one run, deploy right away, and copy Postgres and MongoDB
  data during the import.
- S3-compatible buckets.
- A redesigned dashboard: projects home with favorites, service inspector, Overview, Servers and
  Settings.
- Needs Attention: what works but needs you (a custom domain that does not point here yet, a
  variable that does not resolve or still names a Railway address, an app with no source) shows as
  an amber triangle on the service card, in the service Overview and in the top bar. Each item says
  what to do and opens the place where it is done.
- Moving from Railway: an imported project shows the move as a panel on its canvas, step by step,
  until you finish it. Every data copy is verified (rows, documents or keys counted on Railway and
  here). **Switch…** does the cutover in one confirmed step: pause the Railway apps (or keep them
  running), copy the data a last time, point the domains here through Cloudflare, wait for the
  certificates and turn the proxy back on, putting everything back if a step fails; **Move Back**
  reverses it. The import's review lists every custom domain with where it points now.
- Database tab for Postgres and Redis: browse tables or keys (SCAN, never KEYS), filter and sort,
  open a row or key in full (JSON indented, images shown, binary described), edit with staged
  changes applied in one transaction; Query, read-only unless writes are allowed; Health with
  findings in words and their fixes (vacuum, query statistics, cancel a long query), slowest queries,
  table sizes and unused indexes. Settings → Database shows the credentials and manages Postgres
  extensions.
- Servera's PostgreSQL image for 16, 17 and 18: the official image with pgvector, PostGIS,
  pgRouting, H3, TimescaleDB (Apache edition), Apache AGE, pg_cron, pg_partman, pg_repack, pgaudit
  and some 90 more extensions. New databases can choose their major, and sort text with a collation
  no OS update can change. Extensions are declared with the service (also in `servera.ts`):
  Servera loads those that need it at start and creates the missing ones after each deploy.
- Rebuild a Postgres database onto Servera's image, a newer major (16 to 18) or another sorting:
  writes pause, every database is copied into a new directory and every table counted on both
  sides, then the database restarts on it. Roll Back is a restart onto the previous data until you
  finish. A newer build of the same major is offered as an update.
- The Query tab runs `CREATE DATABASE`, `VACUUM` and `CREATE INDEX CONCURRENTLY` on their own.

### Changed

- **A deployment runs one exact image.** Servera records the image's digest when a deployment
  starts, and every replica, restart and move to another server runs that same image. Before, a
  node pulled a tag only once, so databases never got patch releases, and two servers could run
  different releases of one tag. A database keeps its release until you update it; an app takes the
  newest image of its tag whenever it is deployed, and a redeploy repeats the image it ran.
- Importing from Railway keeps a MySQL or MariaDB database on the series it ran (`mysql:8`
  becomes MySQL 8.4, not 9.7, which removed `MD5()` and `SHA1()`).
- MySQL and MariaDB backups hold every database of the server, not only `MYSQL_DATABASE`.
- The database browser's read-only mode also refuses transaction control, `SET`, `COPY`, psql's
  backslash commands and Redis scripts (`EVAL`, `FCALL`); turn on Allow Writes to run them.
- A project with a failed service says "1 failed" (it said "1 needs attention"), and the Projects
  filter is "N failing"; "attention" now means only the amber items above.
- Amber is a deeper, more yellow tone on the light appearance, so it no longer looks like red.
- The Railway import keeps the token, sealed, until the move is finished (it was not stored), for the
  cutover's last copy and pause; finishing the move or "forget the token" drops it.
- Copying a database from a URL answers with what it verified (counts on both sides).
- New Postgres databases load `pg_stat_statements` at start, so Health can show the slowest queries.
- New PostgreSQL databases run Servera's image (existing ones keep theirs); databases imported from
  Railway keep Railway's `en_US.UTF-8` collation. Restore drills and point-in-time restores use the
  database's own image and data directory.
- Two deployments of one service no longer overlap: a newer one cancels an older one still
  starting, and an older one that finishes late never replaces a newer one (with a volume, two
  database processes could otherwise start on the same data).
- The database password reset moved from Settings → Backups to Settings → Database.
- When no Cloudflare token is set and a domain's DNS is on Cloudflare, the domain says so and
  offers to connect Cloudflare.

- Upgrades apply the new version's stack definition and run the new version's upgrade script;
  a failed upgrade also restores the previous stack files.
- The installer pins the exact version it installed, even when asked for `latest`.
- The dashboard's session cookie is `__Host-servera_session` over HTTPS, so apps on subdomains next
  to the dashboard cannot set or overwrite it.
- The installer turns SSH password login off when a key is installed (`--keep-ssh-passwords` to
  keep it), and adds an hourly SMART check; RAID and disk problems raise alerts
  (`node.raid_degraded`, `node.disk_failing`) and show on Servers.

### Fixed

- Settings → Updates said "the release feed answered 404" while only release candidates were
  published: an installation on a final release is now offered final releases, one on a release
  candidate the next candidate too, and no release yet is not an error. A build from source whose
  commit is all digits was taken for a release.
- A deployment superseded while its image was being pulled showed as failed instead of cancelled.
- Restoring a MySQL 9.7 backup failed with "GTID_PURGED cannot be changed"; existing backups
  restore too.
- A service could be given the storage gateway's host name (`s3.<base domain>`) as a custom domain
  and receive the buckets' traffic; Servera's own host names are now refused.
- Project-limited tokens could list Railway projects and build import plans; they are refused,
  as the import itself was.
- `/cli/install.sh` refuses a Host header that is not a host name, as it is written into the
  script.
- A database deployment superseded while its image was being checked showed as failed instead of
  cancelled.
- A MariaDB database (its image has no `mysql*` tools since 11) could not be backed up, drilled,
  restored, given a new password or opened in the terminal. All of them find MariaDB's client now.
- A service's private name could stop resolving for a moment when it was redeployed, restarted,
  rebuilt or moved, and a client that cached that failure (Bun, Envoy, systemd-resolved, nginx's
  `resolver`; on real servers for up to an hour) kept failing after the service was back. Every
  service now has one stable private address per node: its names never stop resolving and never
  change address ([ADR 0028](docs/adr/0028-stable-service-addresses.md)). Nodes whose agent is not
  upgraded yet keep working as before.
- The Variables tab did not recognise `${{NAME}}` references to the service's own variables (as
  Railway's imports use, `${{RAILWAY_PRIVATE_DOMAIN}}`) and so never showed their values. It now
  shows what every reference resolves to, and lists the variables Servera provides.
- A database (any service with a volume) whose new deployment did not start stayed down: its
  previous deployment had been stopped first, so two processes never share its data. The previous
  deployment is now restored automatically, unchanged, and a `deployment.restored` webhook is sent.
- Valkey ran as root: Servera's command started the server directly, skipping the image's
  entrypoint. It now starts through the entrypoint, which runs it as the `valkey` user; existing
  databases move on their next deploy.
- A database keeps its private address when it is redeployed, restarted or rebuilt. Apps that
  cache a name's address (Bun, Java, nginx) used to keep connecting to the old container and fail
  until they were restarted.
- Redeploying a service with a volume could start the new container a moment before the old one
  stopped, so two database processes could briefly open the same data directory. The new container
  now starts only after the old one is gone.
- Every redeploy of a service whose image declares a `VOLUME` (PostgreSQL 17 and older, many
  others) left an unnamed Docker volume behind, slowly filling the disk. They are now removed with
  their container; the service's own volumes are never touched. Old ones can be removed with
  `docker volume prune`: without `-a` it removes only unnamed volumes no container uses.
- A database rebuild started in the first minute after Servera started was stopped as if it had
  been interrupted by the restart.
- Copying a MongoDB database (from Railway or a URL) failed at once: the copy ran under a shell
  without `pipefail`. Note that a MongoDB copy brings the source's users too, so the copy answers to
  the source's credentials (the same ones after a Railway import).
- Importing from Railway, every project of a real account was moved and checked end to end, and
  these now come over faithfully:
  - Redis data (copied by replication, every key type with its expiry), next to Postgres and MongoDB;
  - Postgres roles, owners and grants, so apps that connect as their own role keep their access; a
    copy also works when the app's migrations already created the schema (partitioned tables included);
  - variables that name a service's `*.up.railway.app` address now point at its Servera address;
  - references to services with dots or spaces in their names (`${{"api.example.com".URL}}`);
  - a Dockerfile chosen with the `RAILWAY_DOCKERFILE_PATH` variable;
  - Railway private names that differ from the service name (`precious-elegance.railway.internal`);
  - names with accented letters get readable addresses (`kultur`, not `k-lt-r`).
- Cron services: a run no longer kills the previous one that is still running (it is skipped, as on
  Railway); a service without a start command runs its image's command; runs get the service's
  volumes; schedules are in UTC; a run may take up to 24 hours.
- A custom domain such as `api.example.com` reaches its own service when another service has
  `*.example.com`.
- Restarting or upgrading Servera no longer interrupts connections between services on different
  servers for a moment.
- A server's connection to Servera dropping for a moment no longer fails what was running there: a
  build, backup or one-off command finishes and reports when the server is back (within two
  minutes), and deployments wait up to five minutes for an offline server instead of failing.
- Settings that come from a repository's `railway.json` no longer show as unsaved changes.

- A point-in-time restore could miss a WAL segment the archive was moving at that moment, and the
  restored database then failed to start, again on every restart. Restores now check that the WAL is
  unbroken, fetch a missing segment again, and if one is gone for good, restore to the last
  transaction before it and say so. Copying data into a container now fails when its source fails
  half-way, instead of passing on a short copy.
- A project whose database fails to start can be deleted: the dialog explains why the final backup
  failed and offers Delete Without Backup (recorded in the audit log).
- Imported custom domains no longer show as working before their DNS points at Servera.

### Upgrade notes

- Everyone signs in once more after upgrading: the session cookie has a new name over HTTPS.
- From the 0.1.0 release candidates, run the installer again instead of `upgrade.sh`: their upgrade
  script cannot take over the new stack definition.
- Running services keep the image they run; their next deployment records its digest (a
  database's, the image it already runs). The first check, a few minutes after the upgrade, asks
  each server which image its services run and shows which are behind their tag; take those
  updates when it suits you.
