# CLI

`servera` deploys and operates apps and databases on your Servera installation from a terminal.
Its commands and flags follow the Railway CLI, so `railway up` becomes `servera up`, `railway
logs -b` becomes `servera logs -b`, and so on. The full mapping is in the
[parity matrix](../research/railway-cli-mcp-parity.md); the design is in
[ADR 0012](../adr/0012-cli-and-mcp.md).

In a terminal its screens look like the dashboard: aligned tables, states as a dot and a word,
lists to move through and filter, a deployment's steps redrawn in place. Piped, with `--json` or
`--ci`, it prints plain text for scripts. `NO_COLOR` turns colors off, and `SERVERA_THEME=light`
or `dark` skips asking the terminal for its background ([ADR 0092](../adr/0092-the-cli-looks-like-the-dashboard.md)).

## Install

From your installation, which serves an installer for the CLI that matches its version (the release
is checked against its SHA-256 checksums):

```bash
curl -fsSL https://servera.example.com/cli/install.sh | sh
```

Or download it from the [GitHub releases](https://github.com/servera-build/servera/releases), or
build it from the repository (a single static binary, no runtime dependencies):

```bash
make build-cli            # → bin/servera
sudo install bin/servera /usr/local/bin/servera
```

Cross-compile for another machine with `GOOS=linux GOARCH=amd64 go build -o servera ./cmd/servera`.
Shell completion: `servera completion bash|zsh|fish|powershell --help`.

### Keeping it in step

The CLI, and the MCP server it runs, is made for the version of the installation it talks to:
an older one lacks the newer commands, tools and options.

```bash
servera version     # this CLI, and the installation's version
servera upgrade     # install the CLI of the installation's version, in place
```

`servera upgrade` downloads that version from the GitHub releases (the newest final release when not
signed in, and newer pre-releases too when the CLI is one; `--version v0.1.0-rc.35` for another),
checks it against the release's SHA-256 sums and replaces the program it runs as. It never installs
an older CLI on its own: against an older installation it says so and leaves the CLI as it is.
Restart MCP clients (Claude, Cursor…) afterwards to load the new tools. Other commands say so in one
line, once a day, when the CLI is older than the installation; `SERVERA_NO_UPDATE_NOTICE=1` turns
that off. A CLI from before v0.1.0-rc.35 has no `upgrade`: install it once more with the installer
above.

Every call tells your installation which CLI makes it, in the `User-Agent` header:
`servera-cli/v0.1.0-rc.54 (darwin/arm64)`.

## Sign in

```bash
servera login https://servera.example.com
```

The CLI shows a code like `QX7K-M2PD` and opens the dashboard at `/cli-login`. Type the code from
your terminal (the link never carries it, so nobody can send you a link that approves their own
CLI), check the terminal's name, its address and when it asked, and choose **Allow**; the CLI receives
an API token named "CLI on <hostname>" and stores it in its [config file](#the-config-file).
In a folder that is linked to a project the page also asks what the sign-in is for: an agent on that
project only, for 30 days, or you, everywhere ([Ask first](ask-first.md#which-tokens-ask)).
**Don't Allow** turns it away. `--browserless` prints the URL instead of opening a browser (SSH
sessions, containers). A paired phone approves it too: in the Servera app,
**Settings → You → Agents and Tokens → Approve a Sign-In**, type the code and confirm with Face ID
([iPhone and Mac apps](phones.md#approve-a-cli-sign-in)).

An [agent](agents.md) that runs `servera login` gives the token its own name: "Claude Code on
<hostname>". **Settings → You → Agents and Tokens** lists these tokens, and signs them out.

For CI and scripts, create a scoped token (`servera token create ci --project shop --role member`,
see [API tokens](api-tokens.md)) and either run
`servera login https://… --token srv_…` or set environment variables, which override the saved sign-in for
that run and are never written to the config file:

```bash
export SERVERA_URL=https://servera.example.com
export SERVERA_TOKEN=srv_...
```

`servera whoami` shows who you are (and the token's scope); `servera logout` revokes and removes the
stored token, never the one in `SERVERA_TOKEN`.

### The config file

The sign-in and the [links](#link-a-directory) are in one file that only you can read (mode 0600):

| System | Path |
|---|---|
| Linux | `~/.config/servera/config.json`, or under `$XDG_CONFIG_HOME` when that is set |
| macOS | `~/Library/Application Support/servera/config.json` |
| Windows | `%AppData%\servera\config.json` |

`servera login --help` prints the path on this machine, and `SERVERA_CONFIG` points the CLI at another
file. The CLI keeps what it does not know in there, so an older one beside it leaves a newer one's settings
alone.

## Link a directory

Most commands act on a project, environment and service. Link a directory once and they default to it:

```bash
servera init                 # create a project named after the directory and link it
servera link                 # or: pick an existing project, environment and service
servera link -p shop -e production -s api   # non-interactive
servera service link worker  # change only the service
servera environment link staging
servera status               # every service here, and what needs you
servera open 2               # open the second thing that needs you, where it is fixed
servera unlink
```

`servera status` works without a link too: it then shows [what needs you](needs.md) across the whole
installation.

Links are stored per directory and apply to subdirectories. Commands about a project, an environment or
a service also accept `-p/--project`, `-e/--environment` and `-s/--service` (IDs or names) to target
something else; only in `servera domain NAME -p 3000` is `-p` the port. `down`, `restart`, `redeploy`,
`service delete` and `project delete` take the name as a word too: `servera restart api`. A word that a
command does not take is refused. Where an ID is asked for, its first characters are enough.
Without a linked service, a project with exactly one app service uses that one.

## Deploy

| What | Command |
|---|---|
| Upload and deploy the current directory | `servera up` |
| …a subdirectory, without waiting | `servera up ./api -d` |
| …in CI (build logs, then exit; non-zero on failure) | `servera up --ci -m "build $GIT_SHA"` |
| …machine-readable (NDJSON logs + final JSON result) | `servera up --json` |
| …a directory that is not linked yet: everything it needs | `servera up` ([guide](drop-a-folder.md)) |
| …into a brand-new project, whatever it is linked to | `servera up --new --name shop` |
| …with a value it asks for, or without one | `servera up --variable KEY=VALUE --without OTHER` |
| Deploy the configured repository/image | `servera redeploy --from-source` |
| Deploy one commit | `servera redeploy --commit 3f2a9c1` |
| Re-run the latest deployment with current settings | `servera redeploy -y` |
| Deploy the version that was [held back](first-visitor.md) all the same | `servera redeploy --anyway` |
| Restart containers without rebuilding | `servera restart -y` |
| Stop the service (volumes are kept) | `servera down -y` |
| Scale | `servera scale 3` |
| Deployment history | `servera deployment list` |

`servera up` uploads exactly the files Git would track in a repository (tracked and untracked,
honouring `.gitignore`). Outside a Git repository it walks the directory and skips `.git`,
`node_modules` and patterns from `.serveraignore`, `.gitignore` and `.dockerignore`;
`--no-gitignore` uploads everything except `.git`. The build uses the Dockerfile at the root if
there is one, otherwise Railpack (see [ADR 0006](../adr/0006-builds.md)); set the builder
explicitly in the service settings to override that. In a terminal, `servera up` shows its steps
(packed, uploaded, built, started) with the build's last lines under them, and all of them when the
build fails; once the deployment is live it keeps streaming the service's logs. `servera redeploy` waits
for the end too, and exits with 1 when the deployment did not go live; `-d` returns at once. Ctrl-C stops
watching, not the service.

A directory that Servera [made everything for](drop-a-folder.md#from-a-terminal-or-an-agent) is planned
again with every `servera up`: files with secrets stay here, tracked or not, and what is new in it is asked
for. The link of the directory you name counts before that of the one you are in.

To move a service, and its data, to another server: `servera service move --server
mac-studio` (asked when omitted). A service with a volume stops while its data is copied,
with the copy's progress on screen, and goes back where it was if it does not start
([Several servers](servers.md)).

## Services, databases, domains, volumes

```bash
servera add -d postgres                  # postgres | mysql | redis | mongo
servera add -r owner/repo --branch main  # from GitHub (private repos need the GitHub App)
servera add -i nginx:1.27 -s proxy       # from an image
servera add --url https://example.com/daily --method POST --cron "0 6 * * *"   # a cron job that only calls a URL
servera add -i ghcr.io/acme/report --cron "0 6 * * *" -e staging   # an image (or -r) on a schedule
servera add -t n8n                       # a template: the app with its databases (-t list lists them)
servera add -s web                       # empty; deploy it with `servera up`
servera add -d postgres --server mac-studio   # on that server from the start (servera server list)
servera service source connect --repo owner/repo   # (re)connect a source
servera templates                        # what -t and -d can add
servera templates search redis
servera templates save Shop              # the project as a template (asks first; see Save a project as a template)
servera add -t Shop                      # a saved template; asks for what it was saved without
servera add -t Shop -v STRIPE_API_KEY=…  # the same in a script
servera templates delete Shop

servera domain                           # generate <service>-<project>.<base domain> (see Domains)
servera domain shop.example.com -p 3000  # custom domain routed to port 3000
servera domain list
servera domain status shop.example.com   # attached? DNS? certificate?
servera domain delete shop.example.com -y

servera compose import docker-compose.yml # its services, see the Compose guide (--dry-run first)
servera tcp-proxy create -s Postgres      # public port, see the TCP proxy guide
servera bucket create Uploads            # S3-compatible bucket, see the buckets guide
servera bucket credentials Uploads       # BUCKET=… ACCESS_KEY_ID=… as a .env block (--reset for a new key)
servera bucket list
servera functions new hello --runtime bun  # a function, its files in ./hello, see the functions guide
servera functions push --service hello --dir hello --watch
servera volume add --mount-path /data
servera volume add -s worker --volume web-volume --mount-path /data  # share web's volume, by name or ID
servera volume list                      # with the services that share one
servera volume delete -v /data -y        # the service must be stopped first; another service's is only taken away
```

A new service is deployed in every environment of the project. One with `--cron` is deployed only in the
linked environment, or the one of `-e`, so that no job does its work twice; the output says which when
there are several. `servera cron list` shows a request as its method and URL, without the query, which
may hold a key ([cron jobs](cron-jobs.md)).

## Variables

```bash
servera variables                        # resolved values; inherited ones are dimmed
servera variables --kv                   # KEY=VALUE, raw values
servera variables --json
servera variable set API_URL=https://… LOG_LEVEL=info
servera variable set DATABASE_URL='${{Postgres.DATABASE_URL}}'   # a reference
cat key.pem | servera variable set TLS_KEY --stdin
servera variable set STRIPE_KEY --stdin --seal   # sealed: deployments get it, nobody reads it back
servera variable delete LOG_LEVEL
```

Setting or deleting variables redeploys the service so the change takes effect; pass
`--skip-deploys` to batch several changes. Sealed variables are listed as `sealed`, without their
value, and `--kv`, `--json` and `servera run` leave them out ([sealed variables](variables.md#sealed-variables)).

## Logs

```bash
servera logs                       # the service's recent runtime logs (across deploys), then new lines
servera logs -n 100                # the last 100 lines, then exit
servera logs -f error -S 30m       # lines containing "error" from the last 30 minutes
servera logs -b                    # build logs of the latest deployment
servera logs 01a2…                 # build and deploy logs of one deployment
servera logs --latest              # newest deployment, even while building or after a failure
servera logs --json                # one JSON object per line: ts, stream, level, line
servera logs -p shop               # a project with several services: all of them, with a service column
servera logs -i                    # full screen: search, pause, jump to errors
```

In a terminal each line starts with its time and, when several services stream together, the
service; what the dashboard shows as an error or a warning is marked here too, and a stack trace
stays whole when another service wrote in between. JSON lines show their message and then their
fields. Piped, lines are printed as the service wrote them.

`--since`/`--until` take RFC 3339 times or durations (`15m`, `2h`). `servera logs --http` shows
requests from the edge proxy with `--method`, `--status`, `--path` and `--request-id` filters (see
[HTTP logs](http-logs.md)); Railway's network and DNS log types are not available yet.

### Full Screen

`servera logs -i` opens the logs of the service, or of the whole project where no one service is meant,
as the dashboard's Logs page has them: the newest line last, new ones as they are written, and older
ones as you go up, as far back as they are kept.

| Key | Does |
|---|---|
| `/` | searches, with the [dashboard's search](logs.md#search): `timeout`, `@level:error`, `-healthcheck`; an empty search shows everything again. The words it looks for are marked |
| `o` | only errors, of what the search finds; again, all lines |
| `space` | pauses, and goes on from the newest line |
| `↑` `↓` `Page Up` `Page Down` | move; going up pauses, and new lines are counted meanwhile |
| `g` / `G` | the first line read so far, the newest line |
| `e` / `E` | the error before this line, the one after it |
| `Enter` | what its service wrote around the line, whatever the search was, with the line's fields; `Enter` again gives the whole screen to a long line, `Esc` goes back |
| `y` | copies the line with its fields, where the terminal allows it |
| `?` | lists the keys |
| `q` | quits |

`--filter` is the search it begins with, and `--since` and `--until` keep it to a time. The build of a
deployment, requests (`--http`) and `--json` have no full screen.

## Shells and commands

| Command | Where it runs | Variables |
|---|---|---|
| `servera run -- npm run migrate` | your machine | the service's, resolved |
| `servera shell` | your machine (a subshell) | the service's, resolved |
| `servera ssh` | inside the running container (interactive shell) | the container's |
| `servera ssh -- ls -la /app` | inside the container, one command | the container's |
| `servera connect [Postgres]` | `psql`/`mysql`/`valkey-cli`/`mongosh` inside the database container | n/a |

`ssh` and `connect` work without a terminal too, so they can be piped:

```bash
echo 'select count(*) from users;' | servera connect Postgres
servera ssh -- cat /app/config.json > config.json
```

Files can be listed and copied out of a running service and its volumes:

```bash
servera service files browse /app/storage
servera service files download /app/storage/report.pdf ./report.pdf
servera service files download /app/uploads ./uploads      # whole directory (needs tar in the image)
servera volume browse -s Postgres                          # paths are relative to the volume
servera volume files download 18/docker/PG_VERSION -s Postgres
```

The remote exit code becomes the CLI's exit code. Sessions go through the control plane, which
checks your project role and writes an Activity Log entry; nothing is opened on the servers.

The dashboard has the same sessions: **Terminal**, in a service's menu and in Search, opens a shell in
the running container. A database opens with its own client, as `servera connect` does, with **Shell**
beside it. The same rules apply: any member can open a shell in an app, while a database's shell and
client both need a project admin, and each session is written to the Activity Log. When a service runs
more than one replica, you choose which one. A session that ended says why; **Reconnect** opens a new
one under what is on the screen. Going back ends the session, and so do Control, Shift and Escape
together, since Escape alone belongs to the program. A touch screen has a row with Escape, Tab, Control
and the arrows. A function or a service that sleeps stays awake while its terminal is open.

## Backups and point-in-time recovery

```bash
servera backup list -s Postgres
servera backup create -s Postgres          # logical dump, waits for it
servera backup create -s Postgres --base   # base backup for PITR
servera backup restore 01a2b3c4 -y         # safety backup first, then restore
servera backup download 01a2b3c4           # its file, into this folder (-o names another, - is the output)
servera backup drill -s Postgres           # test restore: the newest backup into a throwaway database
servera postgres pitr status -s Postgres   # is it on, and how far back does it reach
servera postgres pitr -s Postgres --to 15m # restore into a NEW service as of 15 minutes ago
```

Each waits for its end, and what was begun goes on when you break the command off. See [Backups and
point-in-time recovery](backups.md).

When tables disappeared, Servera knows the time ([guide](lost-tables.md)):

```bash
servera db missing                         # what disappeared, when, and what became of it
servera db reopen                          # opens it again in a copy beside the database, waits for it
servera db bring-back                      # copies the tables back into the live database, asks first
```

## Everything else

```bash
servera list                       # projects
servera link -p shop
servera project delete old-project -y      # final database backups first (--skip-final-backup: when one fails)
servera environment new staging -d production
servera environment delete staging -y
servera deleted                    # what was deleted and can be put back, and until when
servera put-back old-project       # with its data, domains and ports
servera config init && servera config plan && servera config apply   # servera.ts, see config as code
servera cron list
servera webhook add https://hooks.slack.com/services/…   # alerts, see the alerts guide
servera alert add memory_percent --threshold 90 --for 10
servera cron run -s nightly-report
servera cron stop -s nightly-report        # the run that is under way
servera metrics --all              # CPU and memory of every service
servera server list                # servers of this installation
servera open                       # the project in the dashboard
servera api GET /projects          # any API call with your token
servera api PATCH /services/<id> '{"name":"api"}'
servera mcp                        # MCP server for AI agents, see the MCP guide
servera mcp install                # register it with Claude Code (or --agent cursor|vscode)
```

`servera --help` lists the commands by what they are about. Commands of Railway's CLI that have another
name here (`servera delete`, `servera deploy -t`, `servera service logs`) work without being listed.

Every listing command takes `--json`, for scripts ([what stays the same](#what-is-stable)); a table says
things in the dashboard's words. Commands that destroy something ask for confirmation in a
terminal and refuse without `-y/--yes` in scripts. `NO_COLOR=1` disables colors.

## When it waits for you

What would lose data or open it to strangers needs a person's yes ([Ask first](ask-first.md)):

```console
$ servera service delete -s postgres -y
Waiting for your yes: https://servera.example.com/approve/01a2b3c4-… (10 minutes)
```

Allow it on your phone or in the dashboard, and the command goes on by itself. Refused, or without an answer,
it stops with exit code 1 and nothing has changed. `servera token list` shows which tokens ask.

The question names who asks: the coding agent that runs the command, as far as it says so (Claude Code,
Codex, Cursor, Gemini CLI and what sets `AI_AGENT`), or what you put in `SERVERA_AGENT`; otherwise the token.

## Exit codes

`0` is success. `1` is an error, or a job that did not end well: a deployment that failed, a test
restore that did not pass (`backup drill`), lost tables that could not be opened again or brought back
(`db`), DNS that is still yours to set up (`domain dns`), a webhook that was not delivered
(`webhook test`), a list of what needs you that could not be read (`status`). `ssh -- …` ends with the
remote command's exit code.

`--json` does not change the exit code: the JSON is printed first, so a script gets both. One command
is different: `servera functions invoke --json` ends with `0` whatever the function answered, because
the answer's HTTP status is in the JSON. Without `--json`, a status of 400 or more ends with `1`.

## What is stable

What a script may rely on, from one version to the next:

- The names of commands and flags, and the `SERVERA_*` variables in this guide.
- The keys that `--json` prints. New ones may appear: ignore those you do not know. A listing may have
  fewer fields than the API; `servera api GET …` gives all of them.
- With `servera up --json` the result is the last JSON value. New keys and new kinds of lines may appear
  before it: skip those you do not know.
- Exit code `0` is success and any other is a failure. There may be more codes than `1` one day, so
  compare with `0`.

Text for people may change at any time: tables, messages, and all that goes to stderr.

## Testing

`make cli-test` builds the CLI and runs [`scripts/cli-test.sh`](../../scripts/cli-test.sh) against
the local dev stack: device login, `up` with a Dockerfile, domains, variables, `run`, `ssh`, logs,
scale, restart, redeploy, `connect`, backups, the MCP server, and cleanup.
