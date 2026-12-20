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

On the Mac app, dragging a folder or a `.zip` onto the Projects page starts a project from it
([guide](drop-a-folder.md)).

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
| Odoo | Odoo (with a volume), Postgres | LGPL-3.0 |
| Redmine | Redmine (with a volume), Postgres | GPL-2.0-or-later |
| Trilium Notes | Trilium Notes (with a volume) | AGPL-3.0 |
| Kanboard | Kanboard (with volumes), Postgres | MIT |
| Planka | Planka (with a volume), Postgres | PLANKA Fair Use License |
| DocuSeal | DocuSeal (with a volume), Postgres | AGPL-3.0 |
| Navidrome | Navidrome (with volumes) | GPL-3.0 |
| Leantime | Leantime (with volumes), MySQL 8.4 | AGPL-3.0 |
| Infisical | Infisical, Postgres, Redis | MIT |
| Snipe-IT | Snipe-IT (with a volume), MariaDB 11.8 | AGPL-3.0 |
| Node-RED | Node-RED (with a volume) | Apache-2.0 |
| Apache Answer | Apache Answer (with a volume), Postgres | Apache-2.0 |
| AnythingLLM | AnythingLLM (with a volume) | MIT |
| Langflow | Langflow (with a volume), Postgres | MIT |
| LiteLLM | LiteLLM, Postgres | MIT |
| Qdrant | Qdrant (with storage and snapshot volumes) | Apache-2.0 |
| Phoenix | Phoenix, Postgres | Elastic-2.0 |
| SearXNG | SearXNG (with a volume), Redis | AGPL-3.0-or-later |
| Crawl4AI | Crawl4AI | Apache-2.0 (with attribution) |
| LightRAG | LightRAG (with volumes) | MIT |
| LocalAI | LocalAI (with volumes) | MIT |
| Karakeep | Karakeep (with a volume), Chrome, Meilisearch (with a volume) | AGPL-3.0 |
| Dify | Dify (nginx), API, Worker, Scheduler, Web, Code sandbox, Plugins (with a volume), Agent, SSRF proxy, a bucket, Postgres 18 with pgvector, Redis | Dify Open Source License |
| Plane | Plane, RabbitMQ (with a volume), a bucket, Postgres, Redis | AGPL-3.0 |
| changedetection.io | changedetection.io (with a volume), Browserless | Apache-2.0 |
| Apache Superset | Superset (with a volume), Postgres, Valkey | Apache-2.0 |
| Outline | Outline, a bucket, Postgres, Redis | BSL-1.1 |
| Chatwoot | Chatwoot, Sidekiq, a bucket, Postgres 18 with pgvector, Redis | MIT |
| LibreChat | LibreChat, Meilisearch (with a volume), a bucket, MongoDB | MIT |
| Langfuse | Langfuse, Worker, ClickHouse (with a volume), a bucket, Postgres, Redis | MIT |
| Penpot | Penpot (the frontend), Backend, Exporter, a bucket, Postgres, Valkey | MPL-2.0 |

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
| Odoo | `admin@example.com` (`ODOO_ADMIN_EMAIL`) with `ODOO_ADMIN_PASSWORD`. A new Odoo database's admin is `admin` / `admin`, and its database manager lets anyone create one, so the template turns the manager off (with a generated `ODOO_MASTER_PASSWORD` behind it) and sets the admin's sign-in before Odoo first serves; the first start takes a minute while it installs. These variables are read on the first deploy only, so change the password in Odoo afterwards, from your profile. Install apps (CRM, Sales, Invoicing…) from the Apps menu, and set up outgoing email in Settings so invitations and password resets are sent. |
| Redmine | `admin` with `REDMINE_ADMIN_PASSWORD`. Redmine makes `admin` with the published password `admin` and no variable changes it, so the first start replaces it before Redmine serves, and also loads Redmine's default trackers, statuses and roles (in `REDMINE_LANG`), sets the domain as its host name and turns self-registration off. This happens on the first deploy only, so change the password and email (`REDMINE_ADMIN_EMAIL`) in Redmine afterwards. Add people under Administration → Users, and set Administration → Settings → Authentication → Authentication required if projects should not be visible to anyone. |
| Trilium Notes | Trilium has one user and no account: sign in with `TRILIUM_PASSWORD`. Trilium asks whoever opens it first to create the document and set its password, and no variable does either, so the template does both before Trilium answers on its domain (with Trilium's demo notes, which you can delete), and those pages are never open. The variable is read on the first deploy only, so change the password in Trilium afterwards, under Options → Password. To sync the Trilium desktop app, choose "sync with a server" when it first starts and give it this service's URL and the same password. |
| Kanboard | `admin` with `KANBOARD_ADMIN_PASSWORD`. Kanboard makes its first admin with the published password `admin` and no variable changes it, so the template replaces it before Kanboard first serves; it does so only while that password is still `admin`, so change it in Kanboard afterwards, not in the variables. Change the admin's email in its profile, and add people under Users. The web plugin installer stays off (`PLUGIN_INSTALLER`). |
| Planka | `admin` or `admin@example.com` (`DEFAULT_ADMIN_USERNAME`, `DEFAULT_ADMIN_EMAIL`) with `DEFAULT_ADMIN_PASSWORD`. Planka has no sign-up page; make accounts for people in its admin settings. It applies these variables on every start, so the password is the variable: change it there and redeploy. While `DEFAULT_ADMIN_EMAIL` is set, that account cannot be edited or deleted in Planka. Its licence allows personal and internal use, not a paid service for others. |
| DocuSeal | `admin@example.com` (`DOCUSEAL_ADMIN_EMAIL`) with `DOCUSEAL_ADMIN_PASSWORD`. DocuSeal asks whoever opens it first to create the admin on a setup page and no variable fills it, so the template makes the account, the admin, the app URL and the signing certificate itself before DocuSeal answers on its domain, and the setup page is never open. These variables are read on the first deploy only, so change the email and password in DocuSeal afterwards, and the company name (`DOCUSEAL_COMPANY_NAME`) and the App URL its signing links use under Settings → Account, for example after moving it to a domain of your own. To send signing requests by email, set up SMTP under Settings → Email. |
| Navidrome | `admin` (`NAVIDROME_ADMIN_USER`) with `NAVIDROME_ADMIN_PASSWORD`. Navidrome asks the first visitor to create its admin and no variable does it, so the first start creates that admin before Navidrome answers on its domain; it does so on the first deploy only, so change the password in Navidrome afterwards, not in the variables. A template cannot mount host folders, so the music lives on the `/music` volume: copy a folder in with `tar -cf - -C ~/Music . \| servera ssh -s Navidrome -- tar -xf - -C /music`. Navidrome watches the folder and picks new files up by itself. Add people under Settings → Users, and point Subsonic-compatible apps at this service's domain. |
| Leantime | `admin@example.com` (`LEANTIME_ADMIN_EMAIL`) with `LEANTIME_ADMIN_PASSWORD`. Leantime installs from a page that makes whoever opens it first the owner, so the template installs it from Leantime's console before Leantime answers on its domain (the owner, the company `LEANTIME_COMPANY` and a first project), and the install page is never open. These variables are read on the first deploy only, so change the email and password in Leantime afterwards. Invite people under Users; the invitation emails need an SMTP server (`LEAN_EMAIL_USE_SMTP` and the other `LEAN_EMAIL_SMTP_*` variables). |
| Infisical | `admin@example.com` (`INFISICAL_ADMIN_EMAIL`) with `INFISICAL_ADMIN_PASSWORD`. Infisical's first account becomes its super admin, so the setup page asks for the generated `INSTANCE_SETUP_TOKEN`, and the template sets Infisical up itself as soon as it answers (the first start takes a minute or two); sign-up closes after it, so invite people to the organization, which needs an SMTP server (`SMTP_HOST` and the other `SMTP_*` variables). It does so on the first deploy only, so change the email and password in Infisical afterwards, not in the variables. Never change `ENCRYPTION_KEY` after the first deploy: every stored secret is encrypted with it, and Infisical does not start with another one (the template hands Infisical these 32 characters in base64, the form its docs ask for). |
| Snipe-IT | `admin` (`SNIPEIT_ADMIN_USER`) with `SNIPEIT_ADMIN_PASSWORD`. Snipe-IT sends every page to a setup wizard that makes whoever finishes it the superuser, so the template does that setup itself before Snipe-IT serves on its domain, and the wizard is never open; a failed setup exits and is tried again on the next start. The variables are read on the first deploy only, so change the email and password in your account afterwards. There is no sign-up: add people under People. Set the `MAIL_*` variables to an SMTP server for password resets and alerts. |
| Node-RED | `admin` (`NODE_RED_ADMIN_USER`) with `NODE_RED_ADMIN_PASSWORD`. Node-RED's editor is open to anyone by default, and a flow can run code on the server, so the first start writes `/data/settings.js` with a sign-in before the editor answers. The password is read at each start: change the variable and redeploy. `NODE_RED_CREDENTIAL_SECRET` encrypts the credentials your flows keep, so do not change it once flows have credentials. The endpoints your flows publish with HTTP In nodes stay public; protect them with `httpNodeAuth` in `/data/settings.js` (`servera ssh -s Node-RED`). Nodes installed from the palette are kept on the volume. |
| Apache Answer | `admin@example.com` (`ADMIN_EMAIL`) with `ANSWER_ADMIN_PASSWORD`. Answer installs from a web wizard that anyone could finish first, so the template installs it from these variables before it serves on its domain, and the wizard is never open; a failed install exits and is tried again on the next start. The variables are read on the first deploy only, so change the email and password in your account settings afterwards. Sign-up is open but needs email verification: set an SMTP server in Admin → Advanced → SMTP, or turn sign-up off in Admin → Advanced → Login. The time zone starts as the image's Asia/Shanghai; change it in Admin → Appearance → Interface. |
| AnythingLLM | The instance password is `AUTH_TOKEN`; AnythingLLM has no sign-in until it has one, so the template sets it, with `JWT_SECRET`, and no page is ever open. After signing in, pick an LLM provider (OpenAI, Anthropic, an Ollama it can reach…) and its key on the onboarding page; nothing runs models here, unlike the Open WebUI template, and documents are embedded and stored by AnythingLLM itself. Those settings are kept on the volume. For accounts with usernames, turn on multi-user mode in Settings → Security, which makes the account you enter there the admin and replaces the instance password. Until then, change the password with the `AUTH_TOKEN` variable: a password changed or turned off in Settings → Security lasts only until the next restart. |
| Langflow | `admin` (`LANGFLOW_SUPERUSER`) with `LANGFLOW_SUPERUSER_PASSWORD`. Langflow creates its superuser on the first start only, so change the password in Langflow afterwards, not in the variables. Public sign-up, which Langflow leaves open by default, is off: add accounts from the Admin Page. Running a flow through the API needs a Langflow API key, made in Settings. Never change `LANGFLOW_SECRET_KEY` after the first deploy: it encrypts the API keys saved in flows and global variables. |
| LiteLLM | The admin UI at `/ui`: `admin` (`UI_USERNAME`) with `UI_PASSWORD`, read at each start, so change the variable and redeploy. The API takes the master key, the whole value of the LiteLLM service's `LITELLM_MASTER_KEY` variable (`sk-` and 32 characters), as a bearer token; make virtual keys for your apps with it rather than handing it out. Add models and their providers' keys in the UI; they are kept in Postgres, so no config file is needed. Never change `LITELLM_SALT_KEY` after the first deploy: it encrypts the providers' keys stored in Postgres. |
| Qdrant | Every request needs the generated `QDRANT__SERVICE__API_KEY`, in the `api-key` header or as a bearer token; without it Qdrant lets anyone read and delete every collection. The dashboard at `/dashboard` asks for the same key. Only the REST API is published, not gRPC (6334). The key is read at each start: change the variable and redeploy. The health endpoints and `/`, which shows only the version, stay open. |
| Phoenix | `admin@localhost` with `PHOENIX_DEFAULT_ADMIN_INITIAL_PASSWORD`, applied when Phoenix creates the admin on the first deploy only; Phoenix then asks you for a new password, so change it in Phoenix afterwards, not in the variables. Every page and every trace needs a sign-in or an API key, made under Settings. Apps send OTLP over HTTP to `https://<domain>/v1/traces` with the key as a bearer token; OTLP over gRPC (port 4317) is not published. Never change `PHOENIX_SECRET` after the first deploy: it signs sessions and encrypts the credentials Phoenix keeps. |
| SearXNG | No sign-in: anyone with its address can search, by SearXNG's design. Its limiter is on, so bots and floods from the internet are turned away, while apps in the same project (Open WebUI, AnythingLLM…) query it freely at `http://searxng:8080/search?q=…&format=json`. To keep it to yourself, make its domain Team only, or remove the domain and use the private address alone. `settings.yml` and `limiter.toml` are written to `/etc/searxng` on the first start and can be edited there (`servera ssh -s SearXNG`). Set `SEARXNG_CONTACT_URL` to your email (`mailto:…`) for Wikipedia and OpenStreetMap. |
| Crawl4AI | No sign-in page: every route but `/health` needs the generated `CRAWL4AI_API_TOKEN` as `Authorization: Bearer <token>`, its MCP server (`/mcp/sse`) included. The playground at `/playground` loads without it and takes it in its token bar. For extraction with an LLM, set `LLM_API_KEY` (or the provider's own key) and `LLM_PROVIDER` on the service. Deep crawls stay off until `CRAWL4AI_ALLOW_DEEP_CRAWL=true`. |
| LightRAG | `admin` (`LIGHTRAG_ADMIN_USER`) with `LIGHTRAG_ADMIN_PASSWORD` in its web UI; API and Ollama clients send `LIGHTRAG_API_KEY` (`X-API-Key`, or as their API key). It runs no models: before uploading documents, set `LLM_BINDING_API_KEY` and `EMBEDDING_BINDING_API_KEY` on the service (the same key for OpenAI); until then queries fail. For another OpenAI-compatible provider, change `LLM_BINDING_HOST`, `LLM_MODEL` and the `EMBEDDING_*` variables, and choose the embedding model before indexing: it cannot change afterwards. |
| LocalAI | The web UI asks for the generated `LOCALAI_API_KEY`; API clients send it as `Authorization: Bearer <key>`, as to OpenAI. It starts with no model: install one with Browse Model Gallery, which also fetches its backend. Models run on the CPU, so the server's memory must hold the model: about 8 GB for a 7B model at Q4, less for the 1–4B models that suit most servers. |
| Karakeep | `admin@example.com` (`KARAKEEP_ADMIN_EMAIL`) with `KARAKEEP_ADMIN_PASSWORD`. Karakeep makes the first account to sign up its admin, so the template keeps sign-up off and makes that account itself on the first start, through Karakeep's own sign-up on the container's loopback before Karakeep is served on its domain; a failed setup exits and is tried again on the next start. It does so on the first deploy only, so change the password in Karakeep afterwards, not in the variables. Add people under Admin settings → Users. For AI tags and summaries, set `OPENAI_API_KEY` on the Karakeep service (or add `OLLAMA_BASE_URL` and `INFERENCE_TEXT_MODEL` for an Ollama it can reach) and redeploy; without one, bookmarks are still crawled, searched and kept. |
| Dify | `admin@example.com` (`DIFY_ADMIN_EMAIL`) with `DIFY_ADMIN_PASSWORD`. Dify's install page makes its first visitor the admin, so the API installs Dify itself before it serves (the first start migrates for a minute or two) and the page is never open; it does so on the first deploy only, so change the email and password in Dify afterwards, not in the variables. Then add a model provider under Settings → Model Provider, which installs its plugin from Dify's marketplace. Agent apps run without a shell. Code nodes run in Dify's sandbox, whose web requests go through the SSRF proxy; on Servera it shares the project's private network with the other services, so give editing rights only to people you trust with code. For full URLs on webhook triggers and plugin endpoints, set `TRIGGER_URL` (`https://<domain>`) and `ENDPOINT_URL_TEMPLATE` (`https://<domain>/e/{hook_id}`) on API and Worker. Creating it needs object storage on the installation. |
| Plane | `admin@example.com` (`PLANE_ADMIN_EMAIL`) with `PLANE_ADMIN_PASSWORD`, at `/god-mode` for the instance's settings and at `/` for the app, where it creates the first workspace. Plane's God mode makes its first visitor the instance admin, so the container sets Plane up before it serves (the first start migrates for a minute or two) and God mode is never open; it does so on the first deploy only, so change the email and password in Plane afterwards, not in the variables. Sign-up is off: invite people from a workspace once email is set up in God mode → Email, or turn sign-up on in God mode → Authentication. Uploads go from the browser straight to the bucket, so the installation's S3 endpoint must be reachable from people's browsers. Creating it needs object storage on the installation. |
| changedetection.io | The generated `CHANGEDETECTION_PASSWORD`, on the sign-in page. It is read at each start, so change the variable and redeploy. Add notification URLs (ntfy, email, a webhook) in Settings; the ntfy template makes a server for them. Pages that need JavaScript are fetched through the Browserless service; without one, watches still check plain pages. Watches and their history stay on the volume. |
| Apache Superset | `admin` (`SUPERSET_ADMIN_USERNAME`) with `SUPERSET_ADMIN_PASSWORD`. The container creates the admin before Superset serves, while it has no user yet (the first start migrates for a minute or two), so change the password in Superset afterwards, not in the variables. Sign-up is off: add people in Settings → List Users. The image has no database drivers: it installs the Postgres one, and for other databases add a variable `SUPERSET_EXTRA_PACKAGES` with their pip packages (`pymysql clickhouse-connect`) and redeploy. Alerts and reports, thumbnails and asynchronous SQL Lab queries need a Celery worker, which the template leaves out. |
| Outline | No passwords: people sign in through an OpenID Connect provider or with an emailed link, and both are off at first, so nobody can sign in. Outline's page offers to create the workspace and its admin to whoever opens it first, so the container creates the workspace itself before it serves (the first start migrates for a minute or two), with `OUTLINE_ADMIN_EMAIL` as its admin. Right after deploying: 1. In your provider (the Pocket ID or Keycloak template, or Google), make an OpenID Connect client with the callback URL `https://<domain>/auth/oidc.callback`, and make sure your account's email is marked verified there (in Pocket ID, tick it on the user). 2. On the Outline service, set `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` and `OIDC_ISSUER_URL` (Pocket ID: `https://<its domain>`; Keycloak: `https://<its domain>/realms/<realm>`; Google: `https://accounts.google.com`), and `OUTLINE_ADMIN_EMAIL` to that email, then redeploy. 3. Sign in with the provider: that email is the admin. Until the admin first signs in, each start sets its email from `OUTLINE_ADMIN_EMAIL`; afterwards change it in Outline. Everyone else who can sign in at the provider joins as a member, so with Google limit it under Settings → Security (allowed domains, or invites only). For emailed links instead, or as well, set the `SMTP_*` variables; a link signs in only people Outline knows (the admin, people invited). Uploads go from the browser straight to the bucket, so the installation's S3 endpoint must be reachable from people's browsers. Creating it needs object storage on the installation. |
| Chatwoot | `admin@example.com` (`CHATWOOT_ADMIN_EMAIL`) with `CHATWOOT_ADMIN_PASSWORD`, at `/` for the inbox and at `/super_admin` for the installation's settings. Chatwoot's onboarding page makes its first visitor the super admin, so the web service sets Chatwoot up before it serves (the first start loads the database for a minute or two) and the page is never open; the admin gets an account named Support (`CHATWOOT_ACCOUNT_NAME`). It does so on the first deploy only, so change the email and password in Chatwoot afterwards, not in the variables. Sign-up is off: invite agents from Settings → Agents once email is set up (`MAILER_SENDER_EMAIL` and the `SMTP_*` variables on both services). Attachments live in the bucket, so the installation's S3 endpoint must be reachable from people's browsers. Creating it needs object storage on the installation. |
| LibreChat | `admin@example.com` (`LIBRECHAT_ADMIN_EMAIL`) with `LIBRECHAT_ADMIN_PASSWORD`. Sign-up is off, so no one else can make an account: the container makes this one, LibreChat's admin, with LibreChat's own `create-user` script before it serves, on the first deploy only, so change the password in LibreChat afterwards, not in the variables. Add people in the service's shell (`servera ssh -s LibreChat`, then `cd /app && npm run create-user`), or turn sign-up on for a while with `ALLOW_REGISTRATION=true`. OpenAI, Anthropic and Google start with each person entering their own key in the model picker; for one key for everyone, put it in `OPENAI_API_KEY`, `ANTHROPIC_API_KEY` or `GOOGLE_KEY` instead of `user_provided`. Never change `CREDS_KEY` or `CREDS_IV_SECRET` after the first deploy: they encrypt the keys people save. Images load from the bucket with signed URLs, so the installation's S3 endpoint must be reachable from people's browsers. Creating it needs object storage on the installation. |
| Langfuse | `admin@example.com` (`LANGFUSE_INIT_USER_EMAIL`) with `LANGFUSE_INIT_USER_PASSWORD`, as owner of the organisation and its first project. Langfuse creates them itself at each start (the first start migrates for a minute or two) and changes nothing that exists, so change the password in Langfuse afterwards, not in the variables. Sign-up is off: invite people from the organisation's settings. The project's API keys are the Langfuse service's `LANGFUSE_INIT_PROJECT_PUBLIC_KEY` and `LANGFUSE_INIT_PROJECT_SECRET_KEY` variables; give them to your apps' SDKs with `LANGFUSE_BASE_URL` set to the domain. Media goes from the browser straight to the bucket, so the installation's S3 endpoint must be reachable from people's browsers. Creating it needs object storage on the installation; it wants 16 GB of memory. |
| Penpot | `admin@example.com` (`PENPOT_ADMIN_EMAIL`) with `PENPOT_ADMIN_PASSWORD`. Anyone could register on a stock Penpot, so registration is off and the backend makes this profile itself once it is up (the first start migrates for a minute or two); it does so on the first deploy only, so change the email and password in Penpot afterwards, not in the variables. Only people invited to a team can sign up, and invitations go by email: set `PENPOT_SMTP_HOST`, `PENPOT_SMTP_PORT`, `PENPOT_SMTP_USERNAME`, `PENPOT_SMTP_PASSWORD`, `PENPOT_SMTP_TLS` and `PENPOT_SMTP_DEFAULT_FROM` on the Backend, add `enable-smtp` to `PENPOT_FLAGS`, and redeploy. Only the frontend has a domain: the Backend and the Exporter read Penpot's address from it when they start, so after changing the frontend's domain, redeploy them too. It needs about 3-4 GB of memory. Creating it needs object storage on the installation. |
| n8n | The first visit sets up the owner account: make it right after deploying. |
| Uptime Kuma | The first visit creates the admin account: make it right after deploying. |
| Umami | `admin` with `UMAMI_ADMIN_PASSWORD`, which replaces the `umami` every Umami starts with before it serves. |
| Metabase | Its setup page makes the first visitor the admin: finish it right after deploying. |
| Gitea | `gitadmin` with `GITEA_ADMIN_PASSWORD`. The installer is locked and sign-up is closed: add people in Site Administration → User Accounts. |
| Ghost | Open `/ghost` right after deploying and create the owner account; whoever does it first owns the site. |
| WordPress | The installer belongs to whoever opens the domain first: finish it right after deploying. |
| Directus | `admin@example.com` with `ADMIN_PASSWORD`; change both after signing in. |
| Vaultwarden | Sign-up starts closed: open `/admin` with `ADMIN_TOKEN` and invite yourself. |
| NocoDB | `admin@example.com` with `NC_ADMIN_PASSWORD`; then turn on invite-only sign-up under Account → App Settings. |
| GlitchTip | The first account to sign up is the admin; sign-up closes after it. |
| Flagsmith | The first person to sign up becomes the organisation's administrator: sign up right after deploying. |
| Unleash | `admin` with `ADMIN_PASSWORD`. |

Flowise is no longer offered: the project stopped in August 2026. Services made from its template
keep running; the Langflow template does the same work.

The **Template** palette groups them by category (Analytics, Security…); the menu beside its search
shows one category, and the search covers names, categories and descriptions. The same templates are
in a project's **Add** palette (a few until you type, then all of them), `servera add -t <key>`
(`servera add -t list` lists them) and the `deploy-template` MCP tool. They are ordinary services
afterwards: change anything.

Each template is a Compose file in [`templates/`](../../templates/README.md), created exactly as
importing that file would be ([ADR 0040](../adr/0040-templates-as-compose-files.md)); the README
there says how to add one.
