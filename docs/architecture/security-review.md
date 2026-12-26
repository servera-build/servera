# Security review brief

This brief is for anyone reviewing Servera's security from outside the project: a security firm,
an independent researcher, or another AI model asked to review the code. It says what Servera is,
what it protects, what was already reviewed, where to look first, and what a useful report holds.

## What a review is called

Call a review by who did it. A review by another AI model is an **independent AI review** (the
model and the date), not a third-party audit: nobody signs it or answers for it. A third-party audit
is one by people who state their method and stand behind their report. [ADR 0072](../adr/0072-internal-security-review.md)
lists every review, of either kind, and what came of it.

## What Servera is

A self-hosted platform for deploying apps and databases on your own servers, an open-source
alternative to Railway. One installation is one organization: its owner, members and teams, in
workspaces and projects.

| Part | Runs as | Code |
|---|---|---|
| Control plane: API, dashboard, scheduler, sign-in | `servera-server` container | `cmd/servera-server`, `internal/server`, `web/` |
| Agent: one per server, the only part with the Docker socket | `servera-agent` container | `cmd/servera-agent`, `internal/agent` |
| Edge: public HTTP/TLS, a Caddy build | `servera-edge` container | config written by `internal/agent/edge.go` |
| Agent ↔ control plane protocol | WebSocket, per-node token, both sides proven and sealed | `internal/protocol`, `internal/wire`, `internal/agent/controlplane.go`, `internal/server/hub.go` |
| Mesh between servers | WireGuard plus firewall rules | `internal/agent/mesh.go`, `internal/server/planner.go` |
| Builds | BuildKit behind the agent | `internal/agent/build.go`, `internal/agent/buildsafety.go` |
| Automatic database takeover | register, guard, voters | `internal/takeover`, `docs/formal` (TLA+) |
| CLI and its MCP server | user's machine | `cmd/servera`, `internal/cli` |
| Install, upgrade, dashboard upgrade | root shell on the server | `scripts/install.sh`, `scripts/upgrade.sh`, `scripts/upgrader.sh`, `internal/server/selfupgrade.go` |
| Release images | GHCR, signed with cosign, listed by digest in the release; actions pinned to commits | `.github/workflows/release.yml`, `check_images` in `scripts/install.sh` |

[Architecture overview](overview.md) has more; every decision that is hard to reverse
has an ADR in [docs/adr](../adr/README.md).

## What it protects

[Security model](security.md): the trust boundaries (owner and members, application
code, build code, worker nodes, the internet), each control and the test that checks it, and the
known limits. Read it first: a finding that crosses one of its boundaries matters; one listed under
"Known limits" is known.

Out of scope, as [SECURITY.md](../../SECURITY.md) says: the security of the apps people deploy,
anything that needs root on the server, and denial of service by an installation administrator.

## Already reviewed

[ADR 0072](../adr/0072-internal-security-review.md) is the internal review before 1.0: what was found
and fixed, and what was looked at and kept on purpose ("Looked at and kept"). Report a fixed item
only if the fix does not hold.

## Where to look first

In this order; each with the question that matters most.

1. **Authorization across workspaces, projects and roles.** Can a member, or a token scoped to one
   project, read or change anything outside what its role and scope allow? Start at
   `authorizeProject` in `internal/server/api.go`, the route table in `internal/server/routes*.go`,
   `internal/server/tokens.go` and `internal/server/workspaces.go`.
2. **Sign-in.** Sessions, CSRF (the `Origin` check), redirects after sign-in, two-step sign-in, the
   CLI's device flow, OIDC, SAML, SCIM and group mapping: `internal/server/auth.go`, `signin.go`,
   `saml.go`, `scim.go`, `groups.go`, `account.go`, `cli.go`. Can someone sign in as someone else,
   keep access after being removed, or skip two-step sign-in?
3. **The agent and its node token.** What can a stolen node token, or a malicious agent, do to the
   control plane or to other servers' work? `internal/server/hub.go` (what a report may change). Can
   anything but its control plane make an agent act, and what can a request name?
   `internal/agent/controlplane.go`, `internal/agent/limits.go`, `internal/wire/secure.go`.
4. **Code that users control running on the server.** Builds (Dockerfiles, Railpack, repository
   content, symlinks), functions and their preparation, pre-deploy commands, cron runs, the data
   browser and database commands: `internal/agent/build*.go`, `internal/agent/ops.go`,
   `internal/server/functions.go`, `internal/server/dbx*.go`. Can it reach the node, the Docker
   socket, the control plane's database, or another environment?
5. **Isolation between environments**, on one server and across servers: networks, the mesh and its
   firewall (`meshFilterRules` in `internal/agent/mesh.go`), address holders, TCP proxies.
6. **Requests Servera makes to addresses users choose**: webhooks, notification channels, Git
   polling, compose files by URL, registries, the release feed, OIDC discovery and SAML metadata.
   `internal/netguard` and its callers. SSRF into the server's own network?
7. **The edge and protected domains**: `internal/agent/edge.go`, `internal/server/edgeauth.go`. Can
   a request reach a protected service without signing in, or a service take another's host?
8. **Install and upgrade.** Scripts run as root; the dashboard's upgrade pulls images by digest from
   a release feed. Can anyone but an administrator start one, or make it run something else?
9. **Secrets**: variables (`internal/secretbox`), backups and the recovery key (`internal/offsite`),
   tokens and webhook secrets. Where could one end up in a log, a response or the audit log?
10. **Imports**: the Railway importer (`internal/server/importer.go`) and compose import
    (`internal/compose`, `internal/server/composeimport.go`), which read input from elsewhere.

## Rules

- Review the code in this repository. Test only on an installation of your own (a dev stack:
  `make dev`, or a fresh VM with `scripts/install.sh`), never on someone else's.
- Do not publish a finding before it is fixed: report it privately (below).
- Leave secrets out of the report: name where one leaks, not its value.

## What to report

For each finding:

- **Title** and **severity**: critical, high, medium, low or informational, with a line on why.
- **Where**: component, file and line.
- **Who can do it**: an anonymous visitor, a member, a scoped token, application code, build code, a
  node.
- **How**: the steps or a proof of concept, against a dev stack.
- **What it gives**: the boundary crossed, the data or control reached.
- **Fix**: what you would change.
- **Confidence**: confirmed by running it, or read from the code only.

And at the end: the areas reviewed with nothing found, and those not reviewed. A review that says
what it did not look at is worth more than one that seems to cover everything.

## Sending a report

Through GitHub's private security advisories (**Security → Report a vulnerability**,
[SECURITY.md](../../SECURITY.md)), or to the maintainer directly. Each finding is reproduced on a dev
stack before it is fixed; the fix comes with a test that fails without it, and the review and its
findings are recorded in ADR 0072.

## A prompt for an AI review

Paste this, with access to the repository (https://github.com/servera-build/servera), into the
model doing the review:

```text
You are reviewing the security of Servera, an open-source, self-hosted platform for deploying apps
and databases (an alternative to Railway). The repository is https://github.com/servera-build/servera.

Read docs/architecture/security-review.md first and follow it: it maps the code, names the trust boundaries
(docs/architecture/security.md), lists what an earlier review already fixed or kept on purpose
(docs/adr/0072-internal-security-review.md), and orders the areas to look at.

Look for ways across a trust boundary: a member or scoped token reaching beyond its role or
project, signing in as someone else or keeping access after removal, code that users control
(builds, functions, commands, the data browser) reaching the node, the Docker socket, the control
plane or another environment, a stolen node token affecting other servers, SSRF from requests
Servera makes, secrets leaking into logs or responses, and anyone but an administrator starting an
upgrade or changing what it runs.

Report only what you can point to in the code. For each finding give: title, severity with a
reason, file and line, who can do it, the steps or a proof of concept against a dev stack, what it
gives, a fix, and whether you confirmed it by running it or read it from the code only. Do not
report items that docs/architecture/security.md lists under "Known limits" or that ADR 0072 lists
as fixed, unless the fix does not hold. End with the areas you reviewed and found nothing in, and
the areas you did not review.
```
