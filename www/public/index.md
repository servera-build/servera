# Servera

Servera is an open-source platform that deploys your apps, databases and domains on servers you control: push to deploy, previews for pull requests, databases with backups and point-in-time recovery, and a native Mac app.

- License: Apache 2.0. Source: https://github.com/servera-build/servera
- Current release: v0.1.0-rc.31
- Install on a server (Ubuntu 24.04 or 26.04, 2 GB of RAM, ports 80 and 443): `curl -fsSL https://get.servera.build | sudo bash`
- Documentation: https://docs.servera.build

## What it does

- **Deploys:** push to a branch and it builds with Railpack or your Dockerfile; the new version takes traffic once it answers, and a database deploy that does not start rolls back.
- **Previews:** every pull request gets its own environment with empty databases and a link on the pull request; closing it removes everything.
- **Databases:** Postgres, MySQL, MariaDB, Redis (Valkey) and MongoDB. Postgres can keep a standby on another server; backups go off-site, point-in-time recovery reaches back 7 days by default (up to 30), and a restore drill checks the backups every week.
- **Domains:** automatic TLS certificates; Cloudflare can set up the DNS records.
- **AI agents:** a CLI and an MCP server, so Claude Code, Cursor and Codex can deploy and run projects (https://docs.servera.build/guides/agents).
- **Mac app:** a native app with everything the dashboard does; a folder dropped on it deploys (https://docs.servera.build/guides/drop-a-folder). Download: https://github.com/servera-build/ios/releases/latest/download/Servera.dmg
- **Moving from Railway:** imports a project's services, variables and domains and copies its databases' data, while Railway keeps serving until traffic is switched (https://docs.servera.build/guides/import-from-railway).

## Templates (73)

- AI: AnythingLLM, Crawl4AI, Dify, Langflow, LightRAG, LiteLLM, LocalAI, Open WebUI, Phoenix, Qdrant, SearXNG
- Analytics: Matomo, Metabase, Umami
- Automation: Activepieces, Node-RED, n8n
- Business: Odoo
- Communication: Apache Answer, Gotify, Mattermost
- Content: BookStack, Directus, FreshRSS, Miniflux, Wallabag, Wiki.js
- Developer tools: Flagsmith, Forgejo, Gitea, Meilisearch, NocoDB, Redmine, Unleash
- Finance: Actual Budget, Firefly III, Ghostfolio
- Marketing: Shlink, listmonk
- Media: Audiobookshelf, Navidrome
- Monitoring: GlitchTip, Grafana, Healthchecks, Uptime Kuma, changedetection.io, ntfy
- Productivity: Baserow, Docmost, DocuSeal, Excalidraw, HedgeDoc, Joplin Server, Kanboard, Karakeep, Leantime, Linkwarden, Mealie, Memos, Nextcloud, Paperless-ngx, Plane, Planka, Snipe-IT, Stirling-PDF, Trilium Notes, Vikunja
- Publishing: Ghost, WordPress
- Security: Infisical, Keycloak, Pocket ID, Vaultwarden
