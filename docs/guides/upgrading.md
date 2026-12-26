# Updates

Servera releases are versioned container images (`ghcr.io/servera-build/servera-server` and
`servera-agent`, `linux/amd64` and `linux/arm64`, signed with cosign) built by the release workflow
for every `v*` tag ([ADR 0015](../adr/0015-releases-and-upgrades.md)). Any earlier release upgrades
directly to the newest one ([ADR 0021](../adr/0021-upgrade-compatibility.md)).

## Is there a new version?

**Settings → Updates** says where the installation stands in one line: up to date, a newer version is
available, an update is running, or the last one failed. With a newer version, what is new in it is
below: first what has to be done or known before upgrading, when there is something, then one line for
each change that opens for the rest. When everything is current, the page has the version and nothing
else. When GitHub cannot be asked, it says so instead of calling an old answer current.

The **⋯** beside it holds the rest: **What’s New** (the notes of the version you run), **Check Now**,
**Update from a Terminal…** (the commands that do the same) and **Last Update…** (when, from which
version, how long it took, and its log). Servers that were left behind are named with their version, and
**Update Servers** takes them along.

Administrators also see it in [the list of what needs them](needs.md): as something worth doing, which
**Not Now** puts aside, or as something that waits and cannot be put aside, when a release fixes a security
issue or the installation is two releases behind
([ADR 0069](../adr/0069-update-notice-and-release-notes.md)). After an upgrade, Settings → Updates greets
you once with what is new.

An installation on a final release is offered final releases; one on a release candidate is offered the
next candidate too. The control plane asks GitHub every hour, and keeps what it found across restarts (a
plain request that reveals only that an installation of your version exists). Turn it off with
`SERVERA_UPDATE_CHECK=off` in `/opt/servera/.env`.

On the server:

```bash
sudo /opt/servera/upgrade.sh --check
```

## Upgrade from the dashboard

**Settings → Updates → Update** ([ADR 0022](../adr/0022-one-click-upgrades.md)): confirm with your
password (and a current code, with two-step sign-in on), and Servera upgrades itself the way the command below does, backup and automatic
rollback included.

- The button starts the **upgrader** on the control plane's server: a one-off container of the new
  release's agent image (`servera-upgrader`) that runs that release's `upgrade.sh`. It is neither
  the control plane nor the agent, so it keeps going while both restart.
- While they do (a few seconds), a page your browser has not loaded yet says **Cannot Reach Servera**,
  and opens by itself when it is back.
- The images are the release's own, by digest: its `images.txt`, published with the release by the
  workflow that verified their signatures. The API takes only the newest release's version, never
  an image name, and only from an owner's dashboard session or paired app, with the password.
- The page shows the steps as they happen: **Download**, **Back up**, **Restart**, then **Other
  servers**, with the upgrader's log below. While Servera restarts (a few seconds) the page waits for
  it without errors, and your session stays: it is kept in Servera's database. Once the new version
  answers, the page loads that version's dashboard, which shows how it ended: **Servera is on X** with
  what is new, or **The update to X failed** with the reason, the log and **Try Again**. You can leave
  the page meanwhile; the list of what needs you says so when it failed, and the result is kept in
  `/var/lib/servera/upgrade/status.json`, the log beside it.
- **One upgrade carries every server** ([ADR 0070](../adr/0070-one-click-upgrade-of-every-server.md)):
  once Servera runs the new version, it upgrades each other server's agent the same way, one at a
  time, stopping at the first that does not come back. The page does not have to stay open.
  A server that cannot reach the registry for a moment (a laptop just woken or on another network)
  keeps trying for about a minute and a half before it gives up. One that is asleep or offline is
  passed over and listed as running an older version; **Update Servers** takes it on once it is back.
- A deploy running at the time starts over: the question before the upgrade says so. Its pre-deploy
  command, when that is still at work, ends before it runs again. A backup, a
  restore, a rebuild, a move or a cron run would be broken off instead, so the update does not start
  while one runs, and says which it is. A cron run is waited for up to 50 minutes, and not at all when
  the one before it began less than ten minutes earlier: otherwise a job that hangs, or one that runs
  all the time, would hold updates back for ever.

The button needs a release that publishes `images.txt` (from v0.1.0-rc.5 on) and an agent that can
start the upgrader. Where it cannot, the page says why and shows the command instead of the button: an
installation older than that upgrades with the command once.

## Let Servera update itself

**Settings → Updates → Update automatically** ([ADR 0104](../adr/0104-servera-updates-itself-in-a-window.md)):
choose the days and hours, in UTC, and confirm with your password or a passkey. It is off until you turn it on.

- In those hours Servera installs the newest release **of the series it runs**: 0.4.3 on 0.4.2. A new
  series (0.5.0) always waits for you.
- It is the same upgrade as the button's: a backup first, back by itself when the new version does not
  start, then the other servers one at a time. It waits while a deploy, a backup, a restore, a rebuild, a
  move or a cron run runs.
- A release whose **Upgrade notes** ask something of you is left to you, and the row says so.
- Each release is tried once. One that failed is in the list of what needs you in the morning, and in
  Settings → Updates with the reason; the next release of the series gets its own try.
- The row says what it takes next and when, such as "0.4.3, Sunday 02:00 UTC".

The switch turns it off at once. **Update window**, below it, changes the days and hours. The activity log has every change of it and every
upgrade it made.

## Upgrade the control-plane server from the terminal

```bash
sudo /opt/servera/upgrade.sh
```

upgrades to the newest release (`--version v0.4.0` for a specific one): the one the dashboard
offers, read from the same release feed (`SERVERA_RELEASES_URL`, GitHub's list by default), so an
installation on a release candidate gets the next candidate too. Where the feed is out of reach,
the script takes the version of the registry's `latest` image, which only final releases move.
`--check` says which version that is. What happens:

1. the images of the new version are pulled (the script stops if they are not available);
2. the new version's stack definition and upgrade script are taken from its image; when that
   script differs from the installed one, it takes over, so each release upgrades itself;
3. Servera's own database is backed up to
   `/var/lib/servera/upgrade-backups/<time>-before-upgrade.dump` and the backup is checked, and
   the current stack files are kept beside it; the last 10 upgrades are kept;
4. the new stack files are installed, the exact version is pinned in `/opt/servera/.env` and the
   stack restarts; coming from v0.1.0-rc.45 or earlier, the agent first and then the control plane.
   **Apps keep serving**: only these two restart. A deploy that runs on this server starts over. When a
   release changes the edge (Caddy) itself, the script says so first: the edge restarts and public
   requests are refused for about a second. When a release moves Servera's own database to a
   newer PostgreSQL major, the data is moved too: the control plane stops, the database is dumped,
   every table's rows are counted, the new major starts in its own folder of the `servera-db`
   volume and the dump is restored and counted again; any difference stops the upgrade. The old
   major's folder is not touched, so a failed upgrade goes back to it as it was
   ([ADR 0071](../adr/0071-control-plane-postgres-major-upgrades.md)). Once the new version runs
   well, the old folder can be removed:
   `docker run --rm -v servera_servera-db:/d alpine rm -rf /d/18`;
5. the script waits up to 3 minutes for the control plane to report the new version and for the
   agent to reconnect;
6. if that fails, it restores the database from the backup, puts the previous stack files and
   images back, starts them, and exits with an error explaining what happened.

Dashboard changes made while a failed upgrade was in progress are lost in the rollback; app data is
never touched by upgrades. The dashboard and API are unavailable for the few seconds the control
plane restarts. Coming from v0.1.0-rc.45 or earlier, a deploy running on this server may be reported as
failed, in a notification or on its commit, before it starts over: upgrade when none is running.

Running the installer again (`install.sh --version …`) does the same.

**From the 0.1.0 release candidates**, run the installer again instead of `upgrade.sh`: their
upgrade script cannot take over the new stack definition.

## Upgrade the other servers

On each additional server, after the control plane's:

```bash
sudo /opt/servera/upgrade.sh --agent-only
```

The agent and the server's stack definition are switched; the agent must reconnect within 3 minutes,
otherwise the previous ones come back. Agents of the previous version keep working with the new
control plane, so servers can be upgraded one at a time.

**Keep that order for a server that reaches Servera over `http://`**, and give it a new token (**New Join
Command…** in its **⋯** menu under **Servers**) once both are past v0.1.0-rc.45, unless you trust the
network between them. Up to then its token went over that network readable, and whoever has it can pass
for the control plane ([ADR 0117](../adr/0117-the-agent-knows-its-control-plane.md)). A server upgraded
before the control plane has shown it once more: it keeps working, but takes no upgrade from the
dashboard until it has a new one.

**An installation built from source** (`--build`) has no images in a registry: each server builds
its own, Servera's PostgreSQL images included, tagged with the version it was built from. Upgrade
every server, the control plane's first, by running the installer again on each with `--build` and
the same `--ref` (an additional server with its `--join` and `--node-token`). Give a full commit hash rather
than a branch: a branch that moves while the servers build gives them different versions. Until a server is rebuilt, new
databases cannot be placed on it: it does not have the new version's PostgreSQL images, and
images that carry a local name (`servera/…`) are never pulled from a public registry.

To leave the source behind, upgrade to a published version as any other installation does. New databases
and functions, and the edge, then come from the registry too. Up to v0.1.0-rc.52 they did not, and a new
database said that its image is not on this server: the next upgrade puts that right.

## A service with one of Servera's names

From the release after v0.1.0-rc.45 on, a service cannot be called `servera-server`, `servera-agent` or
like another of Servera's own containers. Up to then it could, and could be taken for that container while
the real one was stopped ([ADR 0117](../adr/0117-the-agent-knows-its-control-plane.md)). `upgrade.sh` says
so when it finds one, also in the log of an upgrade from the dashboard. To look before upgrading, on every
server:

```bash
sudo docker ps -aq | xargs sudo docker inspect -f '{{.Name}}{{range .NetworkSettings.Networks}} {{.Aliases}}{{end}}' |
  grep '^/srv-' | grep -E '[[ ]servera-(server|agent|edge|storage)[] ]'
```

No output means there is none. If someone you know chose the name, nothing has to be done: the service
keeps running and answers to `<name>.servera.internal`. If nobody did:

1. Stop the service, and find in the activity log who made it.
2. Upgrade every server.
3. On the server Servera runs on, run `sudo /opt/servera/rotate-secrets.sh --sign-out`. It replaces
   Servera's own secrets and that server's token, and signs everyone out, you too
   ([what it does](disaster-recovery.md#replacing-the-secrets-of-the-installation)). For every other
   server the service ran on, take **New Join Command…** from its **⋯** menu under **Servers** and run
   the command there.
4. Delete the API tokens that were used since the service was made and create new ones
   ([account security](account-security.md)), and change the secrets of the services on those servers.

Whoever controlled the service may have had the whole server: when the activity log or the server's own
logs show anything you cannot explain, install it anew.

## Private images

The release images are public. For a private mirror, create a token that can read it and log in
once on every server:

```bash
echo <token> | sudo docker login <registry> -u <user> --password-stdin
```

(or pass `--registry-user` and `--registry-token` to the installer), and point
`SERVERA_RELEASES_URL` in `/opt/servera/.env` at the mirror's release feed. Once Servera itself runs from
the mirror, the commands under **Add Server** name it too (`--registry`), so a new server has to be
logged in to it before it joins.

A server takes upgrades started from the dashboard only from Servera's registry and from the one its
current images came from ([ADR 0117](../adr/0117-the-agent-knows-its-control-plane.md)). To move an
installation to a mirror, name it on every server: add its image prefix to `/opt/servera/.env`, such as
`SERVERA_UPGRADE_REGISTRY=registry.example.com/servera` for `registry.example.com/servera-agent`, and run
`cd /opt/servera && sudo docker compose --env-file .env up -d servera-agent`. Or upgrade each server once
by hand with `upgrade.sh --registry registry.example.com/servera`; from then on it is the current one.

## Verifying images

```bash
cosign verify ghcr.io/servera-build/servera-agent:v0.4.0 \
  --certificate-identity-regexp 'https://github.com/servera-build/servera/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The installer checks this by itself when `cosign` is installed, and stops when the signature does not verify. Without
`cosign` too, it compares the server and agent images it pulled with the digests in the release's `images.txt` on GitHub,
and stops before anything of them runs when they differ. When GitHub cannot be reached it says so and goes on. Images from
a file (`--images`) or from your own registry (`--registry`) are not compared, and there a signature that does not verify
is only a warning.

## Making a release

1. **Migrations**: CI runs `scripts/check-migrations.sh`, which refuses a migration that would break
   the previous release (dropping or renaming a column, changing its type, making it `NOT NULL`)
   unless it is marked `-- servera:contract <reason>`. Split such a change over two releases:
   add and write both (expand), drop the old one a release later (contract).
2. **Upgrade paths**: run `scripts/upgrade-path-test.sh --from <tag>` for every earlier final
   release. It installs that release on a fresh VM with its own installer, deploys an app, upgrades
   while requesting the app every 200 ms, checks the data, starts the earlier release on the new
   schema, tests the hand-over to a newer upgrade script, an edge restart (the app may go at most
   3 s without an answer, measured from request to request), an edge recreated outside an
   upgrade, and a rollback.
3. **Regression**: `scripts/regression.sh` on the dev stack with a second and a third server runs every
   end-to-end test the release needs, each in the conditions it was written for (two-server tests
   with the third out of placement, takeover with all three, a pause for the sign-in limit), and prints
   one summary. The templates run in CI (`templates.yml`, every night and by hand).
4. **Release notes**: rename `## Unreleased` in `CHANGELOG.md` to the version and date, with
   **Upgrade notes** when anyone has to do something: an installation that updates itself then leaves
   the release to a person. A final release without its section is refused; the section becomes the
   GitHub release notes and the text in Settings → Updates.
5. Tag, and push `main` and the tag together:

```bash
git tag -a v0.4.0 -m "Servera v0.4.0" && git push origin main v0.4.0
```

The release builds while CI runs on the same commit, and publishes once CI has passed
([ADR 0112](../adr/0112-a-release-waits-for-the-checks.md)). If CI fails, nothing is offered to
anyone: run its failed jobs again and then the release's, or fix it and tag the next version.

Tags with a suffix (`v0.4.0-rc.1`) become pre-releases and do not move `latest`.

## Testing

- `scripts/upgrade-test.sh` runs against the dev stack: a good upgrade keeps data and writes the
  backup; an upgrade to a version that deletes data and crashes is rolled back and the data is
  restored.
- `scripts/upgrade-path-test.sh` is the full path test above, on a VM (Lima).
- `scripts/vm-install-test.sh` installs on a fresh VM, upgrades and reboots.
