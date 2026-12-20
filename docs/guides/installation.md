# Installing Servera on a server

Servera runs on one Ubuntu server to start with; more nodes can be added later.

![The first deploy: the install command, the owner account, a template, and the app running](../images/first-deploy.gif)

## Requirements

- Ubuntu Server **24.04 LTS or 26.04 LTS**, amd64 or arm64, a fresh install is best
- 2 GB RAM minimum (production: as much as your apps need, plus ~1 GB for Servera)
- 20 GB free disk minimum. Runtime logs are kept in the control plane's database for 7 days
  (`SERVERA_LOG_RETENTION`, ADR 0020): budget roughly the apps' daily log volume times seven,
  more for chatty services. Builds keep a cache of up to 20 GB, less when the disk runs low
  ([build cache](builds.md#build-cache))
- Ports 80 and 443 reachable from the internet, root access over SSH
- DNS (at your DNS provider):
  - `A`/`AAAA` record for the dashboard, e.g. `servera.example.com` → server IP
  - wildcard record for apps, e.g. `*.apps.example.com` → server IP

## Install

```bash
curl -fsSL https://get.servera.build | sudo bash
```

`get.servera.build` leads to [`scripts/get.sh`](../../scripts/get.sh) in this repository. It finds
the newest release (the newest final one, or the newest release candidate while there is none),
downloads that release's `install.sh`, checks it against the release's `checksums.txt`, and runs it.
The installer asks for the dashboard's and the apps' domains on the terminal, says what it will do
and asks before doing it. Its options follow `-s --`, without questions with `--yes`:

```bash
curl -fsSL https://get.servera.build | sudo bash -s -- \
  --panel-domain servera.example.com --apps-domain apps.example.com --email ops@example.com --yes
```

`SERVERA_VERSION=v0.4.0` (in `sudo SERVERA_VERSION=v0.4.0 bash`) installs that release instead.

To read the installer before it runs, download `install.sh` from a
[release](https://github.com/servera-build/servera/releases), read it, then run it with the release
to install:

```bash
sudo bash install.sh --version v0.4.0 \
  --panel-domain servera.example.com --apps-domain apps.example.com --email ops@example.com
```

The images are public on `ghcr.io`; `--registry-user` and `--registry-token` are only for a private
mirror (see [Upgrading](upgrading.md#private-images)).
`--build` builds the images from source instead (with `--repo`/`--ref`), Servera's PostgreSQL images
for 16, 17 and 18 included (a few minutes the first time, cached after).

New PostgreSQL databases run Servera's own image (`servera-postgres:<major>-<version>`,
[ADR 0027](../adr/0027-database-images.md)), pulled from the same registry as Servera; the installer
sets `SERVERA_POSTGRES_IMAGE` accordingly, and a mirror can be named there.

### Servers without internet access or a public address

- **Offline install:** on a machine with access, `docker save -o servera.tar
  ghcr.io/servera-build/servera-server:v0.4.0 ghcr.io/servera-build/servera-agent:v0.4.0` plus the
  edge image the release's `compose.yaml` names (`ghcr.io/servera-build/servera-edge:<edge version>`,
  [ADR 0063](../adr/0063-rate-limits-and-the-edge-image.md)), copy the file over, and run the installer
  with `--version v0.4.0 --images servera.tar`. Upgrades work the same way: `docker load -i …` then
  `upgrade.sh --version … --no-pull`.
- **TLS:** `--tls acme` (default) gets Let's Encrypt certificates and needs the domains to point at
  the server from the internet. `--tls internal` issues certificates from Caddy's own CA, for a LAN or
  a lab where Let's Encrypt cannot reach the server (browsers ask to trust it once). `--tls none`
  serves plain HTTP, for setups where another proxy terminates TLS. `--email` is optional: Let's Encrypt
no longer sends expiry warnings, and Servera renews certificates on its own.
- **A Mac, a Windows PC or another Linux:** in an Ubuntu virtual machine
  ([Servera on your own computer](your-own-computer.md)).
- **A machine joining an installation from behind a router:** `--join … --no-public-address`
  ([multi-node guide](multi-node.md#a-machine-behind-a-router)).

### A first server with no public address: Cloudflare Tunnel

One machine at home, behind any router (even a provider's shared address), with nothing opened:
Cloudflare carries its traffic through a tunnel the machine opens itself
([ADR 0086](../adr/0086-an-installation-with-no-public-server.md)).

**What it takes and what it costs, before you choose it:**

- Your domain's DNS on Cloudflare, in one account. The **apps domain must be a zone itself**
  (`example.com`, not `apps.example.com`): Cloudflare's free certificate covers one level of names
  below a zone, and every app gets `<service>-<project>.example.com`. With Advanced Certificate
  Manager or Total TLS on the zone, a deeper apps domain works: add `--deep-certificates`.
- **HTTP only.** TCP proxies (a database reached from outside) are not available.
- **Cloudflare sees the traffic** (it holds the certificates), and its terms restrict serving video
  and other large files from outside Cloudflare.
- **One server** for now: adding servers to a tunnel installation is not available yet.

Create an API token at Cloudflare (My Profile → API Tokens → Create Token → Custom token) with:

| Scope | Permission |
| --- | --- |
| Account → Cloudflare Tunnel | Edit |
| Zone → Zone | Read |
| Zone → DNS | Edit |

limited to your account and the zone(s) of the dashboard and the apps. Then:

```bash
curl -fsSL https://get.servera.build | sudo bash -s -- \
  --tunnel --panel-domain servera.example.com --apps-domain example.com
```

The installer asks for the token without showing it (without a terminal, it reads
`CLOUDFLARE_API_TOKEN`; `sudo` drops variables unless they are passed with it) and checks it against Cloudflare
before installing anything. Once the control plane starts, it creates the tunnel
(`servera-<installation id>`), points it at the edge, and keeps a proxied CNAME for the dashboard
and for every domain you add, each marked with the comment `servera:<installation id>`. It changes
or removes only records with that comment: a name that already has another record is left alone,
and the domain's status says so. The installer waits until the dashboard answers through Cloudflare.

The token is stored as the installation's Cloudflare token (Settings → Cloudflare); one that
replaces it there needs the same permissions. A custom domain works when its zone is in the same
Cloudflare account.

The installer is idempotent. It:

1. checks the OS version, architecture, memory, disk, ports and DNS;
2. installs Docker Engine from Docker's official repository and sets `live-restore` (containers keep
   running while Docker itself restarts or upgrades), log rotation and address pools for many
   private networks;
3. enables unattended security upgrades and a firewall that allows only SSH, HTTP and HTTPS
   (skip with `--no-firewall`); turns SSH password login off when root or the user running it
   already has a key, so nobody is locked out (keep it with `--keep-ssh-passwords`); and adds an
   hourly SMART check whose results the agent reports with RAID state ([Disks](disks.md));
4. writes `/opt/servera/.env` with freshly generated secrets (mode 600) and keeps it on upgrades;
5. pulls the signed release images (verifying the signature when `cosign` is installed), takes the
   stack definition and `upgrade.sh` from them, and starts the stack;
6. waits until the control plane is healthy. Run again on an installed server, it upgrades through
   `upgrade.sh` (database backup first, automatic rollback; nothing happens if the version is the same).

The installer ends with a link like `https://servera.example.com/setup#token=…`: open it to create
the owner account. Creating it needs the **setup token** (`SERVERA_SETUP_TOKEN` in
`/opt/servera/.env`), so nobody who finds the new server before you can claim it. The token is in
the link's fragment, which browsers never send to the server. Once the owner exists, the token has no
further use. (A server without `SERVERA_SETUP_TOKEN`, such as one installed by an older installer,
generates a token at start and keeps it in `/var/lib/servera-server/setup-token` inside the
`servera-server` container until the owner is created.)

Right after the owner is created, the **welcome steps** offer what to set up next: off-site backups
and the recovery key, a notification channel, Cloudflare, GitHub, and a first project (for example
an import from Railway). Every step is optional and can be done later in Settings; until they are
done, Projects shows them as a short checklist.

## After installing: five things to do

1. **Settings → Profile & security:** turn on two-step sign-in, and save its recovery codes
   ([your account](account-security.md)).
2. **Back up `/opt/servera/.env` outside the server.** `SERVERA_SECRET_KEY` decrypts every variable.
3. **Settings → Backups:** add off-site storage (a Hetzner Storage Box over SFTP, or S3-compatible
   storage). See [backups](backups.md).
4. **Settings → Git providers:** create the GitHub App so private repositories build and pushes deploy
   instantly ([GitHub](github.md)).
5. **Save the recovery kit** (Settings → Backups → Download Kit). Off-site backups are encrypted with
   its key; it is the one thing you need to restore them on a brand-new server.

## Files and directories

| Path | Contents |
|---|---|
| `/opt/servera/.env` | configuration and secrets |
| `/opt/servera/compose.yaml`, `caddy.json` | stack definition (replaced on upgrade) |
| `/opt/servera/src` | source used to build the images |
| `/var/lib/servera/backups` | local backups (off-site copies are separate) |
| Docker volumes `servera-*` | control-plane database, certificates, build cache, CLI uploads (`servera-server-data`, kept 14 days) |
| Docker volumes `servera-vol-*` | your services' volumes |

## Testing the installer

`scripts/vm-install-test.sh` (macOS with Lima) installs a release-like build on a fresh Ubuntu 26.04
virtual machine exactly as on a server: firewall, Docker, secrets, the stack with `--tls internal`,
then deploys an app and fetches it over HTTPS, runs the installer again, upgrades with `upgrade.sh`
and reboots the machine to check that everything comes back on its own.

## Upgrading

`sudo /opt/servera/upgrade.sh` upgrades to the newest release (`--version <tag>` for another, or
run the installer again): the control-plane database is backed up first, apps keep serving, and the
upgrade rolls back automatically if the new version is not healthy. Settings → Updates says when a
new release exists. See [Upgrading Servera](upgrading.md).

## Uninstalling

`docker compose -f /opt/servera/compose.yaml down` stops Servera but keeps every volume and backup.
Deleting data is deliberately a manual step: remove the `servera-*` volumes, the containers labelled
`dev.servera.managed=true`, `/opt/servera` and `/var/lib/servera` yourself after taking final backups.
