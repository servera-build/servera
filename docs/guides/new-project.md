# Put an app online

**+** at the top of any page (⇧⌘K, or the page `/new`) opens one field, with the ways to start under
it. Type or paste what you have, or pick one. Servera creates the project, deploys what you chose and
opens it on its deployment. In an open project the same list adds to that project, and a new
installation and an empty project begin with it.

| Choice | What it asks |
| --- | --- |
| **Git Repository** | Which one: the repositories of your connected accounts, newest push first, or a link to any public one. If a repository holds several apps, which of them, or all of them at once. It deploys the default branch and again on every push. With no account connected, the ways to connect [GitHub](github.md), [GitLab, Gitea and Forgejo](git-servers.md) are offered here. |
| **Folder** | Which one, on this computer. Servera works out what it is, and asks only for the values nobody else knows. Dropping it anywhere on the page is the same ([guide](drop-a-folder.md)). |
| **Your AI Agent** | What to build, or nothing for code that is there already. It copies a prompt: pasted into Claude Code, Cursor or another agent, that sets it up, builds and deploys here ([Agents](agents.md)). |
| **Database** | Which one: PostgreSQL, Redis (Valkey), Redis, MySQL, MariaDB or MongoDB, in the newest supported version. |
| **Template** | Which app: it comes with the database it needs, wired together and given a domain (below). |
| **Container Image** | Its name (`nginx:1.27`, `ghcr.io/owner/app:latest`); pinned by digest when it deploys ([images](images.md)). |
| **Function** | The language, and what it starts as or which repository its files are in ([guide](functions.md)). |
| **Cron Job** | What runs (a new function, a repository, an image and its command, or a request to a URL), and when ([guide](cron-jobs.md)). |
| **Bucket** | Nothing. S3-compatible object storage ([guide](buckets.md)). |
| **Compose File** | The file: pasted, chosen, or a link to it ([guide](compose.md)). |
| **Move from Railway** | A Railway project, with its services, variables and data ([guide](import-from-railway.md)). |
| **Move from Dokploy** | A Dokploy project, with its services and variables; one command brings its data when you switch ([guide](import-from-dokploy.md)). For administrators of the installation. |
| **Empty Project** | Its name, with one filled in. In a project it is **Empty Service**, which asks nothing. |

Coming from Heroku, there is no importer, but [a guide](import-from-heroku.md).

Other names, branches and ports are not asked for: Servera works them out, and the service's Settings
change them.

## What you can type

The first line under the field says what Enter does.

| Typed or pasted | Enter |
| --- | --- |
| `github.com/acme/shop`, `acme/shop`, `git clone …` | deploys the repository; a link to a branch or a folder deploys that branch and folder |
| `shop` | deploys your repository of that name |
| `nginx:1.27`, `docker pull …`, a page of Docker Hub | runs the image |
| `docker run …` | runs the image with the ports, volumes and variables of the command |
| `postgres 16` | creates PostgreSQL 16 |
| `wordpress`, `analytics`, `notion` | deploys the template of that name, or one that does that work |
| a whole Compose file, or a link to one | imports its services |
| `every night at 2`, `weekdays at 8`, `*/15 * * * *` | asks what to run, and runs it then |
| one other word, such as `frobnicator` | runs the image of that name |
| `a booking page for a barber shop` | copies a prompt for your agent |

The arrow keys move through the list, and Escape goes one step back; on `/new` so does the browser's
Back. Whoever closes the list or goes to another page while something is being created stays where they
are; a message says when it is there, with **Open**.

A folder, a `.zip` or a Compose file dropped anywhere on the window needs no list at all
([guide](drop-a-folder.md)).

## Templates

**Template** lists them by category (Publishing, Automation…); typing finds one by its name, its
category or what it is for, and shows what it is, its license and where it comes from. The app comes
with the databases it needs, a generated domain and new secrets of its own. The same templates are
behind `servera add -t <key>` (`servera add -t list` lists them) and the `deploy-template` MCP tool.
They are ordinary services afterwards: change anything.

Each template is a Compose file in [`templates/`](../../templates/README.md), created exactly as
importing that file would be ([ADR 0040](../adr/0040-templates-as-compose-files.md)); the README
there says how to add one.

Budibase needs about 4 GB of memory, and 5 GB or more is better. Its database and files live on one volume. See
[Signing in to Budibase](template-sign-in.md) for the first admin account.

Your own projects can be templates too: [Save a project as a template](project-templates.md).

### Signing in

Most templates make their first admin when they start, with a generated password in the app's
**Variables**. Two kinds do not ([every template's first sign-in](template-sign-in.md)):

- **Whoever comes first becomes the admin**, so open it and make your account right after deploying:
  Activepieces, Actual Budget, Docmost, Firefly III, Flagsmith, Forgejo, Ghost (at `/ghost`),
  Ghostfolio, GlitchTip, Linkwarden, Mattermost, Memos, Metabase, n8n, Pocket ID, Uptime Kuma, Wiki.js
  and WordPress.
- **Nobody can sign in yet**: HedgeDoc, ntfy, Outline, Vaultwarden and Vikunja start closed. The list
  says how to make the first account.

OpenClaw has a generated token, and each new browser is also approved once from its terminal.
