# 0041. Pull request previews

- **Status:** Accepted
- **Date:** 2026-12-11

## Context

A change is seen running only once it is merged and deployed, or on a laptop that is not like the
servers. Railway and Vercel open an environment per pull request: the branch runs with its own
domain, a link appears on the pull request, and the environment goes when the pull request does.
Servera has the parts: environments copy a project's services, variables and volumes; services
that follow a branch deploy its new commits (by webhook, or by polling where GitHub cannot reach the
installation); deployments report commit statuses.

What a preview runs is the pull request's code, with a copy of an environment's variables. That is
the decision to get right.

## Decision

1. **Per project, off by default.** Project settings turn previews on and name the environment a
   preview copies (production unless another is chosen), and how many may be open at once (5 by
   default, at most 20): each runs every service of the project.
2. **Which pull requests.** Open pull requests (drafts included) of a GitHub repository that a
   service of the base environment builds, whose base branch is the one that service follows.
   **Pull requests from forks get no preview:** their code would run with a copy of the base
   environment's variables, and anyone can open one. A pull request beyond the limit waits for a
   slot; both are listed with why.
3. **What a preview is.** An environment named `pr-<number>`, copied from the base environment as
   any new environment is (settings, variables, new empty volumes; custom domains are not copied):
   - the services built from the pull request's repository follow its head branch, deployed on every
     push like any branch;
   - every other service runs as in the base environment;
   - **databases start empty, with new passwords.** No data is copied from the base environment, so
     no production data reaches code that has not been reviewed. Migrations and seeds run as they do
     anywhere (a pre-deploy command). A project can
     start them from chosen backups instead ([ADR 0087](0087-seeding-previews-from-a-chosen-backup.md)).
   - a service with a domain in the base environment gets a generated one
     (`<service>-<project>-pr-42.<apps domain>`).
4. **Kept in step with GitHub by one reconciler.** It compares the open pull requests with the
   previews: it creates, moves to a new head, or deletes. It runs every minute (every five without a
   GitHub token, which leaves 60 requests an hour), at once on a `pull_request` webhook, and on
   **Check Now**. A closed or merged pull request's preview is deleted with its data (its volumes are
   removed a day later, ADR 0039); no final backup is taken.
5. **Told on the pull request.** Each deployment's commit status already shows on the pull request;
   a preview's links to the service's preview domain. A GitHub App with "Pull requests: write" also
   keeps one comment on the pull request with every service's link, updated as they deploy. New
   apps ask for it; an existing app is granted it on GitHub (the guide says where), and without it
   the statuses alone carry the links.
6. **A preview can be dismissed.** Deleting a preview's environment keeps the pull request from
   getting another until it is reopened.

## Alternatives considered

- **Copying the base environment's data** (a restore of its latest backup): realistic data, and
  production's personal data in front of unreviewed code. Possible later as an explicit opt-in per
  project, with a seed backup the owner chooses: done in
  [ADR 0087](0087-seeding-previews-from-a-chosen-backup.md).
- **Previews for forks after approval** (a maintainer's comment): useful for open source projects,
  and the variables problem needs its own answer (variables marked safe for previews). Later.
- **Webhooks only:** an installation GitHub cannot reach would never get previews; polling is
  already how such installations deploy.

## Consequences

- A preview costs what its environment's services cost; the limit bounds it.
- The variables a preview copies include the base environment's secrets (API keys, SMTP): anyone
  who can push a branch to the repository can run code with them before review. Previews trust the
  repository's collaborators, as Railway's do; that is why forks are excluded. A project whose base
  environment holds secrets its collaborators must not reach should base previews on a staging
  environment, or keep previews off. Variables kept out of previews are a later step.
- Cron services run in previews too, against the preview's own empty databases.
