# Connecting GitHub

Servera connects to GitHub through a **private GitHub App that you own**. Each Servera installation
creates its own app; no shared third-party app ever gets access to your code. GitLab, Gitea and
Forgejo connect with an access token instead: [their guide](git-servers.md).

## Set up (one click)

1. Settings → Git → **Create GitHub App** (optionally for an organization).
2. GitHub shows the app Servera prepared. Confirm with **Create GitHub App for <account>**.
   GitHub may ask you to re-authenticate first (sudo mode).
3. GitHub sends the app's credentials back to Servera, which stores them encrypted, and opens the
   install page. Choose **All repositories** or select repositories, then **Install**.
4. You land back on Settings → Git showing the connected app and its installations.

Install the app on more accounts or organizations with **Install on another account**.

With more than one workspace, Settings → Git → **Workspaces** says which accounts each workspace
may use: its members list, build and preview only those accounts' private repositories. The token in
`SERVERA_GITHUB_TOKEN` is one more account there. See [Workspaces](workspaces.md#github).

## What the app can do

| Permission | Used for |
|---|---|
| Contents: read, Metadata: read | cloning repositories for builds, detecting new commits |
| Pull requests: read & write | finding the pull requests to preview, and keeping one comment on each with its preview's links ([previews](previews.md)) |
| Commit statuses: read & write | showing "servera/<service> (<environment>)" deploy results next to commits; reading other CI's statuses for Wait for CI |
| Checks: read | Wait for CI: reading a commit's check runs (GitHub Actions and other apps) |

Apps created before pull request previews ask for **Pull requests: read** only: previews work with
it, and their links show in the commit statuses; to get the comment as well, set Pull requests to
Read and write in the app's settings and accept it on the installation.

Apps created before Servera asked for **Checks: read** do not have it. Add it on GitHub (the app's
settings → Permissions & events → Checks: Read-only, and subscribe to the **Check suite** and
**Status** events), then accept the new permission on the installation. Until then a service that
waits for CI skips its pushes with a message saying the checks cannot be read.

Servera requests a short-lived installation token (one hour) per account when it needs one; tokens
are passed to the build for that clone only and are never written to disk or logs.

**Choosing a repository and branch.** Settings → Source lists the repositories the app can read,
newest push first, searched as you type; a public repository it cannot list is entered as
owner/name. Branch lists the repository's branches, read from GitHub, with its default branch
marked; when GitHub cannot be read the branch is typed instead. A deployment from GitHub shows its
commit's author and their avatar: GitHub names them on a push; for a deploy by hand Servera asks
GitHub whose account the commit's address belongs to (a GitHub private commit address,
`…@users.noreply.github.com`, says it directly). A commit whose address no GitHub account has shows
GitHub's mark instead.

## Deploying on push

- **Public installations** (dashboard on a public HTTPS domain): the app is created with a webhook
  at `https://<dashboard>/api/github/webhook`. Pushes deploy immediately. Every request is verified
  with the app's webhook secret (HMAC-SHA256).
- **Local installations** (`*.localhost`, private networks): GitHub refuses webhook URLs it cannot
  reach, so the app is created without one. Servera polls the tracked branches every 30 seconds
  instead, which works the same, just slightly later.
- Polling also runs on public installations as a safety net for missed webhook deliveries.
- Services with **watch paths** only deploy when a changed file matches one of them. Webhooks carry
  the changed files; polling asks GitHub's compare API for the files changed since the deployed
  commit. When the changes cannot be listed (a repository outside GitHub, an API error, or more than
  300 changed files), the commit deploys.
- **A branch per environment**: the branch is a setting of the service in each environment (Settings
  → Source → Branch, with the environment chosen in the sidebar). An app can track `main` in
  production and `development` in a development environment; a push deploys only the environments
  whose branch it is on. An empty branch means the repository's default branch.

Commit statuses are only posted by installations reachable from the internet, so links on GitHub
always open.

## Wait for CI

With auto-deploy on, Settings → Source → Branch → **Wait for CI** makes a push wait for the commit's
GitHub checks before it deploys (GitLab, Gitea and Forgejo: [their guide](git-servers.md#wait-for-ci)):

- The deployment appears at once as **Waiting**, with the check it waits for.
- When every check run and commit status has passed (success, neutral or skipped), it is queued and
  deploys as usual. Servera's own `servera/…` statuses are left out.
- When one fails (failure, error, cancelled, timed out, action required), it is **Skipped**, with the
  check that failed. The running deployment keeps running.
- A commit with no checks at all deploys after two minutes: CI usually registers its checks seconds
  after the push. Checks that have not finished after six hours skip the deployment.
- A newer push replaces a deployment still waiting: the older one is skipped.
- Deleting the service, its environment or its project removes a deployment still waiting.
- Servera looks every 20 seconds; with a webhook, a finished check suite or status wakes it at once.
- Only pushes wait. Deploying by hand, redeploying and rolling back never do.


## Moving from a local to a public installation

An app created by a local installation has no webhook and points to a local URL. After installing
Servera on a server, disconnect nothing locally; simply create a new app from the server's Settings →
GitHub. Delete old apps on GitHub under Settings → Developer settings → GitHub Apps when no longer
needed.

## Fallback without the app

`SERVERA_GITHUB_TOKEN` (a fine-grained personal access token with read access) still works for
cloning private repositories. The app takes precedence when it is installed on the repository's
owner.

## How credentials are used

- A token is sent only to `https://github.com/<owner>/` of the repository being built. Submodules
  from the same owner can use it; submodules elsewhere are cloned without credentials, and only over
  HTTPS.
- Repositories on other hosts never receive a GitHub token; public ones build as usual.
- Repository URLs with embedded credentials (`https://user:token@...`) are rejected: they would be
  stored in the service configuration. Use the app or `SERVERA_GITHUB_TOKEN` instead.
