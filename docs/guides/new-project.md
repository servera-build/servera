# Starting a project

**New** (on the Projects page, or `/new`) opens one palette over the Servera mark. Pick what the
project starts with; Servera creates the project, deploys it and opens it on that service.

| Choice | What it does |
| --- | --- |
| **GitHub Repository** | Your repositories (through the GitHub App, newest push first), searchable; or paste any public repository's URL. Deploys the default branch and redeploys on every push. |
| **Database** | PostgreSQL, MySQL, MariaDB, Redis (Valkey) or MongoDB, the newest supported version; search for an earlier one (`8.4`, `16`). |
| **Template** | A self-hosted app with the database it needs, wired together and given a domain (below). |
| **Docker Image** | Any public image (`nginx:alpine`, `ghcr.io/owner/app:latest`); pinned by digest when it deploys ([images](images.md)). |
| **Bucket** | S3-compatible object storage. |
| **Docker Compose** | A `docker-compose.yml`, pasted, uploaded or fetched: its services, with managed databases, previewed on a canvas before anything is created ([guide](compose.md)). |
| **Import from Railway** | A Railway project, with its services, variables and data ([guide](import-from-railway.md)). |
| **Empty Project** | Nothing yet; add services from its canvas. |

Typing in the palette narrows the choices. Paste a GitHub URL or `owner/name` and it is offered to
deploy right away; paste an image reference and the same. Describe what you want to build in words,
and the palette offers a prompt for your AI agent that builds and deploys it here
([Agents](agents.md)).

## Templates

| Template | Services | Licence |
| --- | --- | --- |
| n8n | n8n, Postgres | Sustainable Use License |
| Uptime Kuma | Uptime Kuma (with a volume) | MIT |
| Umami | Umami, Postgres | MIT |
| Metabase | Metabase, Postgres | AGPL-3.0 |
| Gitea | Gitea (with a volume), Postgres | MIT |
| Ghost | Ghost (with a volume), MySQL 8.4 | MIT |
| WordPress | WordPress (with a volume), MySQL 8.4 | GPL-2.0 |
| Directus | Directus (with a volume), Postgres | BSL-1.1 |
| Vaultwarden | Vaultwarden (with a volume), Postgres | AGPL-3.0 |
| NocoDB | NocoDB (with a volume), Postgres | Sustainable Use License |
| GlitchTip | GlitchTip (with a volume), Postgres, Redis | MIT |
| Forgejo | Forgejo (with a volume), Postgres | GPL-3.0-or-later |
| Nextcloud | Nextcloud (with a volume), Postgres, Redis | AGPL-3.0 |
| Mattermost | Mattermost (with volumes), Postgres | MIT |
| listmonk | listmonk (with a volume), Postgres | AGPL-3.0 |
| Paperless-ngx | Paperless-ngx (with volumes), Postgres, Redis | GPL-3.0 |
| Keycloak | Keycloak, Postgres | Apache-2.0 |
| Miniflux | Miniflux, Postgres | Apache-2.0 |
| Healthchecks | Healthchecks, Postgres | BSD-3-Clause |
| Open WebUI | Open WebUI (with a volume), Ollama (private, with a volume) | Open WebUI License |
| Meilisearch | Meilisearch (with a volume) | MIT AND BUSL-1.1 |
| Memos | Memos (with a volume), Postgres | MIT |
| Grafana | Grafana (with a volume) | AGPL-3.0 |
| Wiki.js | Wiki.js, Postgres | AGPL-3.0 |
| Docmost | Docmost (with a volume), Postgres, Redis | AGPL-3.0 |
| Activepieces | Activepieces (with a volume), Postgres, Redis | MIT |
| Ghostfolio | Ghostfolio, Postgres, Redis | AGPL-3.0 |
| Flowise | Flowise (with a volume), Postgres | Apache-2.0 |
| Linkwarden | Linkwarden (with volumes), Postgres, Meilisearch | AGPL-3.0 |
| Excalidraw | Excalidraw | MIT |
| Gotify | Gotify (with a volume) | MIT |
| FreshRSS | FreshRSS (with volumes), Postgres | AGPL-3.0 |
| ntfy | ntfy (with cache and auth volumes) | Apache-2.0 |
| Shlink | Shlink, Postgres | MIT |
| Firefly III | Firefly III (with a volume), Cron (no port), Postgres | AGPL-3.0-or-later |
| HedgeDoc | HedgeDoc (with a volume), Postgres | AGPL-3.0 |
| Actual Budget | Actual Budget (with a volume) | MIT |
| Stirling-PDF | Stirling-PDF (with volumes) | MIT |
| Mealie | Mealie (with a volume), Admin password (one-shot, no port), Postgres | AGPL-3.0 |
| BookStack | BookStack (with a volume), Admin setup (runs once, no port), MariaDB 11.8 | MIT |
| Pocket ID | Pocket ID (with volumes), Postgres | BSD-2-Clause |
| Wallabag | Wallabag (with a volume), Postgres | MIT |
| Joplin Server | Joplin Server, Postgres | Joplin Server Personal Use License |
| Audiobookshelf | Audiobookshelf (with volumes), Root user (runs once, no port) | GPL-3.0 |
| Matomo | Matomo (with a volume), MariaDB 11.8 | GPL-3.0-or-later |
| Baserow | Baserow (with a volume), Postgres, Redis | MIT |
| Vikunja | Vikunja (with a volume), Postgres | AGPL-3.0 |

Each app gets a generated domain, its database's connection through references
(`${{postgres.POSTGRES_PASSWORD}}`…) and new secrets of its own. Directus's first admin is
`admin@example.com` with the generated `ADMIN_PASSWORD` (its Variables tab), and NocoDB's is
`admin@example.com` with the generated `NC_ADMIN_PASSWORD`. NocoDB still lets anyone else sign up,
as a viewer who sees only what they are invited to, until its super admin turns invite-only
sign-up on under Account → App Settings: do that right after signing in. GlitchTip's first
account is the one you sign up with; sign-up closes after it (`ENABLE_USER_REGISTRATION`), and
its emails go to its log until you set `EMAIL_URL` to an SMTP server. Its Postgres starts with
`-c max_locks_per_transaction=512`, which GlitchTip's migrations need; the option stays in the
database's start command (Settings → Deploy), where it can be changed. WordPress's installer
belongs to whoever opens the domain first, so finish it right after deploying. Its files live on
the volume, which the image fills only while it is empty: from then on WordPress, its themes and
its plugins update from its own dashboard, not through image updates.

Vaultwarden starts with sign-up closed, so nobody can make an account on it uninvited. Open
`/admin` on its domain with the generated `ADMIN_TOKEN` (its Variables tab), invite your address
under Users, then create the account at `/#/signup` with that address; without an SMTP server no
invitation email is sent, and the invitation is what lets the address sign up. Vaultwarden logs a
warning at every start that the token is in plain text, which is expected. To keep only a hash,
open a shell with `servera ssh -s Vaultwarden`, run `/vaultwarden hash`, put its output in
`ADMIN_TOKEN` and redeploy; `/admin` then asks for the password you typed.

### Signing in

Most templates create their first admin when they start, with a generated password in the app's
**Variables** tab, so no setup page is ever open to strangers. Where the first person to sign up
becomes the admin instead, sign up right after deploying.

| Template | First sign-in |
| --- | --- |
| Forgejo | The first account to register is the admin. Close sign-up afterwards with `FORGEJO__service__DISABLE_REGISTRATION=true`. |
| Nextcloud | `admin` with `NEXTCLOUD_ADMIN_PASSWORD`. The first start installs it, which takes a minute or two. |
| Mattermost | The first account created is the system admin; after it, people join by invitation. Its image is for x86-64 servers only. |
| listmonk | `admin` with `LISTMONK_ADMIN_PASSWORD`; then set Settings → General → Root URL to its domain, which email links use. |
| Paperless-ngx | `admin` with `PAPERLESS_ADMIN_PASSWORD`. Upload documents in the browser or by mail. |
| Keycloak | `admin` with `KC_BOOTSTRAP_ADMIN_PASSWORD` at `/admin`. It is a temporary account: create a permanent admin, then delete it. |
| Miniflux | `admin` with `ADMIN_PASSWORD`. |
| Healthchecks | `admin@example.com` with `HC_ADMIN_PASSWORD`. Sign-up is closed, as it needs an email server; set `EMAIL_HOST` and the other `EMAIL_*` variables for email alerts. |
| Open WebUI | `admin@localhost` with `WEBUI_ADMIN_PASSWORD`; sign-up stays closed. Pull a model in Admin Panel → Settings → Models. Ollama runs models on the CPU, so small ones suit it. |
| Meilisearch | No sign-in: every request carries `MEILI_MASTER_KEY` or a key made with it. A new release needs `MEILI_UPGRADE_DB=true` for one start, after a backup. |
| Memos | The first account made on the sign-up page is the admin. Others can sign up until you turn on "Disallow user registration" in Settings. |
| Grafana | `admin` with `GF_SECURITY_ADMIN_PASSWORD`. Change it after signing in. |
| Wiki.js | No admin is made for you: open its domain right after deploying and finish the setup page with an admin email, a password and the site URL (`https://` and the domain), then sign in. Whoever finishes it first becomes the admin. |
| Docmost | The first visit creates the workspace and its owner: open its domain right after deploying and make your account; anyone who gets there first becomes the owner. |
| Activepieces | The first account to sign up is the platform admin; after it, people join by invitation. On plain Postgres the Knowledge Base feature stays off, as it needs pgvector. |
| Ghostfolio | Right after deploying: 1. sign up with **Get Started**; that first account is the admin and signs in with the security token it is shown, so keep it. 2. Turn off **User Signup** in Admin Control → Overview; until then anyone can sign up. |
| Flowise | The first account made on its Setup Account page is the owner; a second one cannot be made that way. |
| Linkwarden | The first account made on its sign-up page is the admin. Make it right after deploying, then close sign-up with `NEXT_PUBLIC_DISABLE_REGISTRATION=true`. |
| Excalidraw | No sign-in: drawings stay in your browser, and nothing is stored on the server. Live collaboration uses Excalidraw's own room server. |
| Gotify | `admin` with `GOTIFY_DEFAULTUSER_PASS`. |
| FreshRSS | `admin` with `ADMIN_PASSWORD` (also set as the initial API password). |
| ntfy | Starts with `NTFY_AUTH_DEFAULT_ACCESS=deny-all`. Open a shell with `servera ssh -s ntfy` and run `ntfy user add --role=admin admin` to create the first admin account. |
| Shlink | No accounts: it is an API. Open app.getshlink.org (Shlink's web client, which runs in your browser), add a server with this service's URL and the API key, `INITIAL_API_KEY` in its Variables tab. Shlink saves the key on its first start only, so changing the variable later does not rotate it; make new keys with `servera ssh -s Shlink -- shlink api-key:generate`. Set `GEOLITE_LICENSE_KEY` (a free MaxMind key) to see where visits come from. |
| Firefly III | The first account to register is the owner, and registration closes after it: register right after deploying. Its Cron service calls Firefly III's daily jobs (recurring transactions, auto-budgets, bill reminders) at 03:00. |
| HedgeDoc | Starts closed: no anonymous notes and no sign-up page. Make your account in a shell: `servera ssh -s HedgeDoc`, then `./bin/manage_users --add you@example.com` (it asks for the password); add other people the same way, or set `CMD_ALLOW_EMAIL_REGISTER` to `true` to let them sign up. |
| Actual Budget | Whoever opens it first sets the server password, and it cannot be set from a variable: open its domain and set yours right after deploying. If someone got there first, reset it with `servera ssh -s "Actual Budget" -- node /app/scripts/reset-password.js` and check its budgets. |
| Stirling-PDF | `admin` with `STIRLING_ADMIN_PASSWORD`. The account is made on the first start only, so change the password, and add other users, in its settings. It wants about 4 GB of memory for OCR and office conversions. |
| Mealie | `changeme@example.com` with `MEALIE_ADMIN_PASSWORD` (the Admin password service's variables). Mealie makes its first admin with a published password and no variable changes it, so that one-shot service sets it as soon as Mealie answers; change the email in its settings. Sign-up stays off (`ALLOW_SIGNUP`); invite people from its settings. |
| BookStack | `admin@example.com` (`BOOKSTACK_ADMIN_EMAIL`) with `BOOKSTACK_ADMIN_PASSWORD`. BookStack starts with the published `admin@admin.com` / `password`; its Admin setup service replaces that admin with these as soon as BookStack has set up its database, then exits. It does so on the first deploy only, so change the email and password in BookStack afterwards, not in the variables. |
| Pocket ID | The first person to open the domain creates the admin passkey on the setup page, which closes once claimed: finish it right after deploying. If the only admin is locked out, run `servera ssh -s "Pocket ID" -- /app/pocket-id one-time-access-token <user>` for a one-time sign-in link. |
| Wallabag | `wallabag` with `WALLABAG_ADMIN_PASSWORD`. The first start installs it and replaces its published default password before serving, which takes a minute or two. Sign-up is off; add people from its admin menu, and set `SYMFONY__ENV__MAILER_DSN` to an SMTP server for email. |
| Joplin Server | `admin@localhost` with `DEFAULT_ADMIN_PASSWORD`; change the email in your profile after signing in. Sign-up stays off (`SIGNUP_ENABLED`); make accounts for people in its admin pages, and point the Joplin apps at this service's domain to sync. |
| Audiobookshelf | `root` with `AUDIOBOOKSHELF_ROOT_PASSWORD` (the Root user service's variables). Audiobookshelf asks the first visitor to create the root user and no variable sets it, so that one-shot service creates it as soon as Audiobookshelf answers, then exits; it does so on the first deploy only, so change the password in Audiobookshelf afterwards. A template cannot mount host folders, so the libraries live on volumes: add a library on `/audiobooks` and upload books in the browser, and one on `/podcasts` for podcasts from their feeds. |
| Matomo | `admin` (`MATOMO_ADMIN_USER`) with `MATOMO_ADMIN_PASSWORD`. Matomo installs from a web wizard that anyone could finish first, so the template fills it in itself before Matomo answers on its domain, and the wizard is never open. The install also makes a first website, "My website" for `https://example.com` (`MATOMO_SITE_NAME`, `MATOMO_SITE_URL`): change it under Administration → Websites → Manage and copy its tracking code from there. These variables are read on the first deploy only, so change the password and email in Matomo afterwards. Before moving it to a domain of your own, add that domain under Administration → System → General settings → Trusted Matomo hostname, or Matomo refuses the sign-in there. Its files live on the volume, so Matomo updates from its own dashboard, not through image updates. |
| Baserow | `admin@example.com` (`BASEROW_ADMIN_EMAIL`) with `BASEROW_ADMIN_PASSWORD`. Baserow's first account becomes its instance admin, so the template signs that one up as soon as Baserow answers (the first start takes a few minutes), then turns off sign-up; invite people to a workspace, or turn sign-up back on in Admin → Settings. It does so only while Baserow has no account, so change the email and password in Baserow afterwards, not in the variables. If its log says someone else signed up first, remove these services and deploy the template again. |
| Vikunja | Starts closed: no sign-up page. Make your account in a shell: `servera ssh -s Vikunja`, then `./vikunja user create -u you -e you@example.com` (it asks for the password) and `./vikunja user set-admin --admin you`; add other people the same way, or set `VIKUNJA_SERVICE_ENABLEREGISTRATION` to `true` to let them sign up. |

The **Template** palette groups them by category (Analytics, Security…); the menu beside its search
shows one category, and the search covers names, categories and descriptions. The same templates are
in a project's **Add** palette (a few until you type, then all of them), `servera add -t <key>`
(`servera add -t list` lists them) and the `deploy-template` MCP tool. They are ordinary services
afterwards: change anything.

Each template is a Compose file in [`templates/`](../../templates/README.md), created exactly as
importing that file would be ([ADR 0040](../adr/0040-templates-as-compose-files.md)); the README
there says how to add one.
