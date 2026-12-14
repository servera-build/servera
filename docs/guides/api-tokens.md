# API tokens

API tokens let CI jobs, scripts, the CLI and AI agents (`servera mcp`) use the API as you. Create
them in the dashboard (Settings → API tokens), from a project (project → Settings → **Tokens**,
which makes a token for that project only with Read only = `viewer`, Deploy = `member` or
Full = `admin` access), or with the CLI:

```bash
servera token create "GitHub Actions" --project shop --role member --expires-in 90
servera token list
servera token revoke 01a2b3c4 -y
```

Use a token with `SERVERA_URL` and `SERVERA_TOKEN`, or `servera login <url> --token <token>`.
The value is shown once; Servera stores only its SHA-256 hash.

## API reference

`GET /api/v1/openapi.json` returns the OpenAPI 3.1 document built into the running version of
Servera. You can download it without signing in. It covers services, their configuration and
deployments, including the database browser, backups and metrics. Other route groups are being
added. Live log streams and the terminal WebSocket are outside the document.

Each operation's `x-servera-access` gives the minimum project role or `public`. Check the
description for additional requirements, such as a database query that enables writes.

## Scopes

| Option | Effect |
|---|---|
| `--project` (repeatable) | the token sees and changes only these projects; others look like they do not exist |
| `--role viewer` | read-only: status, logs, metrics (not variables, which hold secrets) |
| `--role member` | deploy: change settings and variables, deploy, restart, scale, run commands in containers (and so read and change the data of the project's databases) |
| `--role admin` | also delete services and environments, manage webhooks, restore backups, rotate passwords |
| `--expires-in N` | the token stops working after N days |

The role is a ceiling: a token never has more rights than its user. A token with any restriction
also cannot create projects, import from Railway, create or list other tokens, approve CLI logins,
or see or change installation settings (nodes and their metrics, backups, GitHub and its
repository list). It can revoke itself.

A token limited to projects can still deploy any GitHub repository the installation can read (its
GitHub App or `SERVERA_GITHUB_TOKEN`), which an agent needs to add services. Give the installation
access only to the repositories you deploy.

A member can open a shell in a database's container, so the database browser's read-only mode and
its admin-only writes guard against mistakes, not against a member: give an agent `viewer` when it
must not touch data.

No API token, restricted or not, can read the backup recovery key or change where backups go:
those need a signed-in session in the dashboard.

Recommendations:

- **CI deploying one project:** `--project <it> --role member --expires-in 365`.
- **AI agents:** `--project <the ones it works on> --role member`; give `admin` only when the agent
  must delete things, and keep its client's confirmations for destructive tools on.
- **Monitoring scripts:** `--role viewer`.

Tokens created by `servera login` are unrestricted, named "CLI on <hostname>", and revoked by
`servera logout` (use `--keep-token` to only forget it locally). Every token creation and
revocation is in the audit log, and the list shows when each token was last used.

## Errors

An error answers with an HTTP status and a JSON body:

```json
{"error": "final backup failed, nothing was deleted: the database is not running", "code": "final_backup_failed"}
```

`error` is written for people and may be reworded in any release. `code` is there only on the errors
a client tells apart by more than the status, and it does not change; branch on `code`, never on
`error`. The codes:

| Code | Status | When |
|---|---|---|
| `final_backup_failed` | 409 | Deleting a project or a database service stopped because a database's final backup failed. Nothing was deleted. Either can be deleted anyway by sending the delete again with `"skipFinalBackup": true`. |
