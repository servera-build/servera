# Pull request previews

Each open pull request can have an environment of its own: its branch, running under its own address, with
the link on the pull request. It is deleted when the pull request is closed or merged. GitHub, GitLab
(merge requests), Gitea and Forgejo all have them ([Git servers](git-servers.md)).

## Turning them on

Project → Settings → **Environments** → **Pull request previews**.

Previews need the repository's Git server connected (Settings → Sources: the GitHub App or
`SERVERA_GITHUB_TOKEN`, or a GitLab, Gitea or Forgejo connection given to the project's workspace)
and a service in the base environment built from one of its repositories. Until both are there, the
row says what is missing and **Connect** leads to it; the switch comes after. A repository that no
connection reads has a row of its own that says so, and so has an account the GitHub App is not
installed on, with **Install…**.

**Each preview** opens what they are made from:

- **Copied from**: the environment a preview copies, production unless you choose another. A
  preview gets its services' settings and variables, never its data unless you choose a backup
  for a database (below).
- **At most**: how many previews run at once (5 by default, up to 20). Each runs every service of
  the project; a pull request over the limit waits and gets a preview when another closes.

The rows below are the open pull requests the project sees. One with a preview opens it; the others
say what they wait for (**Waiting for a slot**, a fork's commit to be run) or that their preview
was deleted. Their ⋯ menus lead to the pull request and delete its preview.

## Which pull requests

A pull request gets a preview when it is open (drafts too), on a repository a service of the base
environment builds, and aimed at the branch that service follows (`main` for a service that
follows `main`).

**A pull request from a fork runs only when a project admin runs it.** A preview runs the pull
request's code with a copy of the base environment's variables (not sealed ones), and anyone can
open a pull request from a fork. Its row says whose fork it is from; **Run…** leads to its changes
and runs the commit shown, and only that commit
([ADR 0059](../adr/0059-approving-pull-requests-from-forks.md)):

- the preview builds exactly the commit you ran, and a push to the fork deploys nothing;
- a newer commit leaves the preview on that one, and the row says **New commit**, until
  **Run…** again; the pull request's comment says so;
- Deploy in the preview builds that commit too.

The branches of the repository itself run by themselves: anyone who can push one runs code with
those variables before review. If the base environment holds secrets your repository's
collaborators must not reach, copy from a staging environment instead, or keep previews off.

## What a preview is

An environment named `pr-<number>` (the dashboard shows the pull request's title and number, with
a link to it in the menu of its name), copied from the base environment:

- the services built from the pull request's repository follow its branch, and each push to it
  deploys, as with any branch;
- every other service (databases, images, services of other repositories) runs as in the base
  environment;
- **databases start empty, with new passwords.** Run migrations and seed data as a pre-deploy
  command (Settings → Running), which the preview runs before it starts, or
  [start them from a backup](#starting-databases-from-a-backup);
- a service with a domain in the base environment gets a generated one,
  `<service>-<project>-pr-42.<apps domain>`; custom domains are not copied;
- cron services run too, against the preview's own databases. One that
  [sends a request](cron-jobs.md#requests) does not: its URL is the base environment's, which sends
  it already. **Run Now** sends it from the preview.

When the pull request is closed or merged, its preview is deleted with its data (no final backup;
the volumes' data is removed a day later). Deleting a preview's environment by hand keeps that pull
request from getting another until it is reopened. Turning previews off deletes the open ones.

## Starting databases from a backup

An empty database says little about a change to a report, a search or a data migration. A project
admin can choose, for each database of the base environment, a backup that new previews start
from: **Each preview** → **Data in** the database
([ADR 0087](../adr/0087-seeding-previews-from-a-chosen-backup.md)).

- Each database is chosen on its own: Postgres from a backup, Redis empty, for example. Any
  successful logical backup of that database in the base environment can be chosen; take one first
  in the database's Backups if there is none. Redis and Valkey are not offered: Servera
  cannot restore their backups yet, so their previews start empty.
- **The backup's data reaches the code of every pull request that gets a preview.** Prefer a backup
  of an environment whose data is anonymized, such as a staging environment kept for it. Pull
  requests from forks always start empty.
- A new preview deploys its databases first, restores each chosen backup into its own copy of the
  database (with its new password), and then deploys its apps, so their pre-deploy migrations run
  on top of the restored data. A database gets ten minutes to start and its restore an hour.
- **The base environment's database accounts are not copied**, so its passwords do not work in a
  preview. An app that signs in with the database's own variables needs nothing. One that uses an
  account of its own (a Postgres role, a MySQL or MongoDB user) finds it missing: create it in the
  app's pre-deploy command. Of a MongoDB, nothing in the `admin` database is copied.
- If a restore fails or runs out of time, the apps deploy anyway and that database stays empty. The
  list says so under the pull request, and why; its ⋯ menu has the backup each database started
  from. The pull request's comment says both.
- A preview is seeded once, when it is made. Pushes to the pull request do not restore again;
  delete the preview's environment and reopen the pull request to start it over.
- The chosen backup is kept while it is chosen, even past its retention. Choose a newer one to
  refresh what previews start from. Choosing or removing a backup is in the Activity Log, and so is
  what became of each seed.
- A seeded database starts on the server that holds its backup's file, so the restore reads it
  there. When that server is offline or takes no new services (one behind a router), the
  database starts on another one and the restore uses the backup's copy elsewhere
  ([copies elsewhere](backups.md#copies-elsewhere)); without one, that database starts empty and
  the pull request's comment says why.

## Sleeping

A preview mostly waits for someone to look at it. Its apps with a domain sleep once nobody asked for
them for **30 minutes**: their containers stop and their memory is free. The domain stays. Project →
Settings → Environments → **Each preview** → **Sleep after** changes it: 15 minutes, 30 minutes,
1 hour, 4 hours or Never.

- The next visit wakes it: the page loads while the app starts, usually in seconds, then the visitor
  lands where they were going (the edge answers `307` to the same address; browsers and most HTTP
  clients follow it on their own). A browser that waits longer than two seconds shows **Waking Up**
  meanwhile; other clients wait up to 90 seconds.
- **Wake Up** on the service's Overview, or a new deployment, wakes it too.
- Databases, workers and cron jobs never sleep: nothing reaches them through a domain to wake them.
  Calls from another service over the private network do not wake a sleeping app either.
- The map shows a sleeping app as **Asleep**.

See [ADR 0066](../adr/0066-sleeping-previews.md).

## On the pull request

Every deployment reports a commit status, `servera/<service> (pr-42)`, on the pull request's
commit; a preview's **Details** link opens the service's preview domain.

With the GitHub App's **Pull requests: write** permission, Servera also keeps one comment on the
pull request listing each service with its link and status, updated as they deploy, and says when a
page is broken that worked in the version before, or that a preview was held back because everybody
could read a secret in it ([the first visitor](first-visitor.md#previews)). Apps created before
previews ask for **Pull requests: read** only: add the permission on GitHub (the app's settings →
Permissions & events → Pull requests: Read and write) and accept it on the installation. Without it,
the commit statuses carry the links. The comment and the statuses need an installation GitHub can
reach (`https://`), since their links must open.

On GitLab the comment is a note on the merge request, on Gitea and Forgejo a comment on the pull
request, written with the connection's token. It is written when the installation is reachable
from the internet, or when the Git server is on the same private network as the installation.

## How pull requests are found

- With the GitHub App on a public installation, GitHub tells Servera at once (the `pull_request`
  event), and Servera also looks every minute.
- An installation GitHub cannot reach (a laptop, a private network) looks every minute with the
  app's token or `SERVERA_GITHUB_TOKEN`.
- A public repository without either is looked at every five minutes: GitHub allows 60 anonymous
  requests an hour.
- On GitLab, Gitea and Forgejo, the webhook Servera adds to the repository also carries merge and
  pull request events, so a change is seen at once where the Git server can reach the
  installation; Servera looks every minute too.

## API

| Request | Does |
|---|---|
| `GET /api/v1/projects/{id}/previews` | the settings, the base environment, the repositories watched and every open pull request |
| `PUT /api/v1/projects/{id}/previews` | `{enabled, baseEnvironmentId, limit}` (project admin) |
| `POST /api/v1/projects/{id}/previews/sync` | look at the Git servers now |

Preview environments appear in `GET /projects/{id}` (and `servera environment list`) with their
pull request (`preview: {repo, number, title, url, headRef}`).

## Testing locally

```bash
scripts/previews-test.sh   # previews against a fake GitHub API and a public repository
```

The reasons: [ADR 0041](../adr/0041-pull-request-previews.md), and
[ADR 0045](../adr/0045-previews-and-ci-on-every-git-host.md) for the other Git servers.
