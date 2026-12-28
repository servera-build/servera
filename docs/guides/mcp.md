# MCP server

`servera mcp` is a [Model Context Protocol](https://modelcontextprotocol.io) server that lets AI
agents (Claude Code, Claude Desktop, Cursor, VS Code, …) deploy, inspect and operate your Servera
projects. Its tools have the same names and purpose as the tools of Railway's MCP server, so prompts
and habits carry over. It runs locally over stdio, inside the `servera` binary, and uses the
credentials of `servera login`. Design: [ADR 0012](../adr/0012-cli-and-mcp.md).

## Set up

1. Install the CLI and sign in ([CLI guide](cli.md)):
   `curl -fsSL https://servera.example.com/cli/install.sh | sh`, then
   `servera login https://servera.example.com`. **Settings → You → Agents and Tokens** has these with your
   address, and a prompt that has an agent do all of it ([AI agents](agents.md)).
2. Register the server with your agent:

   ```bash
   servera mcp install                      # Claude Code, for your user
   servera mcp install --project            # Claude Code, this repository only (.mcp.json)
   servera mcp install --agent cursor       # ~/.cursor/mcp.json (--project: ./.cursor/mcp.json)
   servera mcp install --agent vscode --project   # ./.vscode/mcp.json
   servera mcp install --agent codex        # ~/.codex/config.toml
   servera mcp install --agent gemini       # ~/.gemini/settings.json
   servera mcp install --agent windsurf     # ~/.codeium/windsurf/mcp_config.json
   ```

   Or by hand, for any client that launches stdio servers:

   ```json
   { "mcpServers": { "servera": { "command": "servera", "args": ["mcp"] } } }
   ```

3. Optional: `servera link` the repository's directory. Tools then default to that project,
   environment and service, so an agent can say "show me the logs" without naming anything.

For agents running in CI or on another machine, set `SERVERA_URL` and `SERVERA_TOKEN` in the
server's environment instead of logging in.

The MCP server is the CLI: `servera upgrade` updates both, then restart the agent's MCP client.
The `whoami` tool says when the CLI is older than the installation ([CLI guide](cli.md#keeping-it-in-step)).

To run something on a particular machine, such as your Mac or a machine at home
([your own computer](your-own-computer.md)), tell the agent so: `create-service`, `deploy-template`
and `deploy-directory` take a `server` (its name, from `list-nodes`), and what they create runs
there from its first deployment, never on another server first.

## How tools pick their target

Every tool that acts on a project, environment or service accepts optional `project`,
`environment` and `service` arguments (IDs or names). Missing ones come from the directory link
of the working directory the server was started in; the environment falls back to `production`,
and the service to the project's only app service. Errors say which services exist when the choice
is ambiguous.

## Tools

Read-only tools are annotated `readOnlyHint`, destructive ones `destructiveHint`, so clients can
ask before running them. Deleting a project, environment or service also needs `confirmName`
(the name typed again).

What would lose data or open it to strangers waits for a person's yes on their phone or in the dashboard,
whatever the client does ([Ask first](ask-first.md)). The tool waits up to ten minutes, says where the
question is as its progress, and then answers with the result, or with `Refused. Do not try another
way.` A client that gives up earlier can call the tool again after the yes.

| Area | Tools |
|---|---|
| Account | `whoami`, `list-workspaces`, `get-status` (is everything fine, and [what needs a person](needs.md)) |
| Projects & environments | `list-projects`, `create-project`, `delete-project`, `list-environments`, `create-environment`, `delete-environment`, `describe-environment`, `environment-status` |
| Undo | `list-deleted`, `put-back-deleted`: what was deleted and can still be put back, with its data ([guide](deleted.md)). The delete tools say until when |
| Lost tables | `list-missing-tables`, `reopen-missing-tables` (in a copy), `bring-tables-back` (into the live database, only when a person has said so) ([guide](lost-tables.md)) |
| Services | `list-services`, `describe-service`, `get-service-config`, `update-service`, `rename-service`, `create-service`, `connect-service-source`, `delete-service`, `move-service`, `list-nodes` (which of them are [build servers](builds.md#on-a-build-server) too) |
| Deployments | `create-deployment`, `deploy-directory`, `list-deployments`, `redeploy`, `restart-service`, `stop-service`, `get-deployment-diagnosis`, `get-logs` |
| Variables | `list-variables`, `set-variables`, `list-shared-variables`, `set-shared-variables` |
| Domains | `generate-domain`, `list-domains`, `delete-domain`, `domain-status`, `setup-domain-dns` (Cloudflare, [domains](domains.md#setting-up-with-cloudflare)) |
| Alerts | `list-webhooks`, `create-webhook`, `update-webhook`, `delete-webhook`, `test-webhook`, `list-monitors`, `create-monitor`, `update-monitor`, `delete-monitor` |
| Docker Compose | `import-compose` (with `dryRun` for the plan) |
| TCP proxies | `list-tcp-proxies`, `create-tcp-proxy`, `update-tcp-proxy` (Require TLS), `delete-tcp-proxy` |
| Buckets | `list-buckets`, `create-bucket`, `get-bucket-credentials`, `reset-bucket-credentials`, `delete-bucket` |
| Functions | `create-function`, `get-function-source-code`, `update-function-source-code`, `invoke-function` ([functions](functions.md)) |
| Volumes | `list-volumes`, `create-volume` (with `volume` to [share](volumes.md#sharing-a-volume) one that another app has), `delete-volume` (one that belongs to another app is only taken away) |
| Databases | `describe-database`, `list-service-backups`, `create-service-backup`, `restore-service-backup`, `update-service-backup-schedule`, `restore-database-to-time` |
| Database passwords | `reset-database-password`, `get-database-password-rotation-progress` |
| Postgres tuning | `get-database-stats`, `audit-database`, `list-database-indexes`, `create-database-index`, `drop-database-index`, `list-database-extensions`, `install-database-extension`, `update-database-extension`, `uninstall-database-extension` |
| Operations | `exec-command`, `run-cron`, `stop-cron`, `get-service-metrics`, `http-requests`, `http-error-rate`, `http-response-time` |
| Templates & docs | `search-templates`, `describe-template`, `deploy-template` (saved projects, apps with their databases, and databases), `save-template` (with `dryRun`), `delete-template` ([saved templates](project-templates.md)), `search-docs`, `fetch-docs` |

Notes on a few of them:

- **`update-service`** takes a JSON merge patch of the service configuration
  (`{"deploy": {"replicas": 2, "startCommand": "npm start"}}`), an optional new `name`, and
  `deploy: true` to apply it right away. `get-service-config` shows the fields. An image without a shell
  takes a list, [`deploy.startArgs`](config-as-code.md#a-command-without-a-shell), in place of `startCommand`.
- **`create-service`** with `url` and `cronSchedule` makes a cron job that only
  [calls a URL](cron-jobs.md#requests), with `method` for another than `GET`. Headers, a body and
  retries go through `update-service`, in `source.request`. `cronSchedule` also puts a repository or an
  image on a schedule. A service with a schedule, and a function that `create-function` starts as `cron`,
  is deployed only in `environment`, or else the linked one, and not in every environment as others are;
  `deployedOnlyIn` in the answer names it when the project has several.
- **`deploy-directory`** is `servera up` for agents: it uploads a local directory, Git-ignored
  files skipped. With `new: true` it makes everything the directory needs: apps, databases, secrets,
  addresses; files with secrets stay here, then and with every version after it. A value only the
  person knows is answered with `missing: NAME` before anything is built: ask, then call it again with
  `variables`, or `without` ([guide](drop-a-folder.md)).
- **`create-deployment`, `deploy-directory`, `redeploy`** wait until the deployment is live, for up
  to 50 seconds, and return its status and the end of its log. One that takes longer is still on its
  way then: `get-deployment-diagnosis` with `wait: true` tells how it ends. (`deploy-directory` with
  `wait: true` waits up to 20 minutes, for a client that lets it.) A deployment that is [held
  back](first-visitor.md) is an error with the page, both answers and what the app printed.
  `redeploy` with `anyway: true` then deploys it all the same: a person's decision.
- **`get-logs`** returns runtime logs, or build logs with `type: "build"` / `deploymentId`;
  `filter` keeps matching lines and `lines` limits the count.
- **`get-deployment-diagnosis`** returns a deployment's status, the reason it failed, the pages opened
  before it went live and the last 120 log lines: the first thing to call when a deploy goes wrong.
  `wait: true` waits up to 50 seconds for the end of one that is still on its way.
- **`exec-command`** runs a command in the running container (`["sh","-c","ls /app"]`) and returns
  stdout, stderr and the exit code; output is capped at 256 KiB per stream.
- **Postgres tools** that read (`get-database-stats`, `audit-database`, the lists) use a read-only query and
  never ask. Those that change something run SQL with `psql` inside the database container, which waits for a
  yes. Index tools use `CONCURRENTLY` so writes are not blocked, and accept only plain identifiers.
- **`restore-database-to-time`** never touches the original database: it restores into a new
  service, which you then point your app at
  (see [backups](backups.md#the-apps-that-use-a-restored-database)).
- **`search-docs` / `fetch-docs`** serve this documentation, embedded in the binary, so answers
  match the installed version.

## Security

The server can do whatever its API token can. Give agents a scoped token
(`servera token create agent --project shop --role member`, see [API tokens](api-tokens.md)) through
`SERVERA_TOKEN` instead of your own login, keep destructive tool confirmations on in your client,
and remember that `list-variables` and `describe-database` return secrets: an agent that has a
database's password needs no tool to change it ([what Ask first does not stop](ask-first.md#what-it-does-not-stop)).
Every change is in the [Activity Log](workspaces.md#activity-log) under the token's name, with whose token
it is.

## Testing

[`scripts/cli-test.sh`](../../scripts/cli-test.sh) (`make cli-test`) drives the server over stdio
against the local dev stack and calls the main tools, including the Postgres tools and an
identifier-injection check.
