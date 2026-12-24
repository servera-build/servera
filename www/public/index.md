# Servera

An open-source alternative to Railway: your apps and databases on your own servers, with a way back from a bad deploy, a deleted database, a careless agent or a lost server.

- License: Apache 2.0, without a paid tier. Source: https://github.com/servera-build/servera
- A public preview. Current release: v0.1.0-rc.52
- Install on a server (Ubuntu 24.04 or 26.04, 2 GB of memory, ports 80 and 443): `curl -fsSL https://get.servera.build | sudo bash`
- Without a server: Servera for Mac turns the Mac itself into one, and publishes its apps through a free Cloudflare account (https://docs.servera.build/guides/your-own-computer). Download: https://github.com/servera-build/ios/releases/latest/download/Servera.dmg
- Documentation: https://docs.servera.build

## What breaks, and what happens

- **Ship a broken version.** Servera is the [first visitor](https://docs.servera.build/guides/first-visitor): it opens your pages on the new version before anyone else. When one of them fails, visitors keep the version before.
- **Delete the database.** What you delete is [kept for seven days](https://docs.servera.build/guides/deleted), with its data. Put Back, and every row is there.
- **Let an agent loose.** It has to ask you. Deleting a database [waits for a person’s yes](https://docs.servera.build/guides/ask-first), on a phone or a screen.
- **Pull the plug.** The other two servers agree that one is gone, and the standby takes over: 37 seconds, the median of 189 takeovers in a [72-hour test](https://docs.servera.build/guides/high-availability#measured). No confirmed write was lost. It needs three servers, and the one that runs Servera has to be up. Beta: you turn it on.
- **You forgot the WHERE. Go back one second.** Postgres, MySQL and MariaDB: [any second of the past seven days](https://docs.servera.build/guides/backups#point-in-time-recovery-postgres), in a new database.

Every week a test [restores your database backups](https://docs.servera.build/guides/backups#test-restores). Deploy from Git, an image or a Compose file, have Claude Code or Cursor [do it over MCP](https://docs.servera.build/guides/agents), or start one of [91 templates](https://servera.build/templates/). A project [moves in from Railway](https://docs.servera.build/guides/import-from-railway), with its databases.

Pay for your servers. No meter, no paid tier.
