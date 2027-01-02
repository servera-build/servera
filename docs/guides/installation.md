# Install Servera

Servera runs on one Ubuntu server to start with; more can be added later.

## Requirements

- Ubuntu Server **24.04 LTS or 26.04 LTS**, amd64 or arm64, a fresh install is best
- 2 GB RAM minimum (production: as much as your apps need, plus ~1 GB for Servera)
- 20 GB free disk minimum. Runtime logs are kept in the control plane's database for 7 days
  (`SERVERA_LOG_RETENTION`, ADR 0020): budget roughly the apps' daily log volume times seven,
  more for chatty services. Builds keep a cache of up to 20 GB, less when the disk runs low
  ([build cache](builds.md#build-cache))
- Ports 80 and 443 reachable from the internet, root access over SSH
- Port 8080 free on the server itself: a first server uses it at `127.0.0.1`, and nothing has to reach
  it from outside
- A domain is optional: without one the installer gets [a free name](#no-domain-yet-a-free-name)

## Install

```bash
curl -fsSL https://get.servera.build | sudo bash
```

`get.servera.build` leads to [`scripts/get.sh`](../../scripts/get.sh) in this repository. It finds
the newest final release, downloads that release's `install.sh`, checks it against the release's `checksums.txt`, and runs it.
The installer asks for your domain, or gets a free name; it says what it will do and asks before
doing it. In a terminal it then shows one line per step; what the commands print goes to
`/var/log/servera-install.log`, whose last lines it shows if a step fails. Without a terminal, or with
`NO_COLOR`, it prints plain lines instead.

To read the installer before it runs, download `install.sh` from a
[release](https://github.com/servera-build/servera/releases), read it, then run it with the release
to install: `sudo bash install.sh --version v1.0.0`.

## What it changes on your server

It can run again at any time. The installer:

1. checks the OS version, architecture, memory, disk, ports and DNS;
2. installs Docker Engine from Docker's official repository and sets `live-restore` (containers keep
   running while Docker itself restarts or upgrades), log rotation and address pools for many
   private networks;
3. enables unattended security upgrades and a firewall that allows only SSH, HTTP and HTTPS
   (skip with `--no-firewall`); turns SSH password login off when root or the user running it
   already has a key, so nobody is locked out (keep it with `--keep-ssh-passwords`); and adds an
   hourly SMART check whose results the agent reports with RAID state ([Disks](disks.md));
4. writes `/opt/servera/.env` with freshly generated secrets (mode 600) and keeps it on upgrades;
5. pulls the signed release images, checks that they are the ones the release was published with
   ([how](upgrading.md#verifying-images)), takes the stack definition and `upgrade.sh` from them, and
   starts the stack;
6. waits until the control plane is healthy. Run again on an installed server, it upgrades through
   `upgrade.sh` (database backup first, automatic rollback; nothing happens if the version is the same).

## The owner account

The installer ends with a link like `https://servera.example.com/setup#token=…`: open it to create
the owner account. Creating it needs the **setup token** (`SERVERA_SETUP_TOKEN` in
`/opt/servera/.env`), so nobody who finds the new server before you can claim it. The token is in
the link's fragment, which browsers never send to the server; opened without it, the page asks for
the token. Once the owner exists, the token has no further use. (A server without
`SERVERA_SETUP_TOKEN`, such as one installed by an older installer, generates a token at start and
keeps it in `/var/lib/servera-server/setup-token` inside the `servera-server` container until the
owner is created.)

Once the account is created, the dashboard opens where you add your first project, for example an
[import from Railway](import-from-railway.md). What an installation should not go without, such as
copies of its backups elsewhere, the dashboard says by itself when it is time
([Is everything fine?](needs.md)).

## The names it answers on

### No domain yet: a free name

Press Enter at the first question (or pass `--free-name`) and the installer gets a free name under
`servera.run` for this server, such as `k7f3q.servera.run`: the dashboard answers there and apps at
`<service>-<project>.k7f3q.servera.run`, with one certificate for them all. The name points at the
address the server calls from, it renews itself every day and follows a changed address, and it is
released 30 days after it last renewed. It needs ports 80 and 443 open to this server, like any
domain. When Servera [moves to another server](servers.md#moving-servera-to-another-server), the name goes
along. Settings → Domains moves the installation to a domain of its own whenever you like; the free
name goes back once the old names are retired. Names are handed out by the project's names service
([ADR 0094](../adr/0094-a-free-name-for-every-installation.md)); `SERVERA_NAMES_URL` points at another.

### With your own domain

Two records at your DNS provider, before you install:

- `A`/`AAAA` for the dashboard, such as `servera.example.com`, to the server's address
- a wildcard for the apps, such as `*.apps.example.com`, to the same address

Give both names when the installer asks, or as options after `-s --`; `--yes` asks nothing:

```bash
curl -fsSL https://get.servera.build | sudo bash -s -- \
  --panel-domain servera.example.com --apps-domain apps.example.com --email ops@example.com --yes
```

Both can change later, from Settings → Domains ([Move to another domain](moving-domains.md)).

## Other ways to install

`SERVERA_VERSION=v1.0.0` (in `sudo SERVERA_VERSION=v1.0.0 bash`) installs that release
instead of the newest.

The images are public on `ghcr.io`; `--registry-user` and `--registry-token` are only for a private
mirror (see [Upgrading](upgrading.md#private-images)).
`--build` builds the images from source instead (with `--repo`/`--ref`), Servera's PostgreSQL images
for 16, 17 and 18 included (a few minutes the first time, cached after).

New PostgreSQL databases run Servera's own image (`servera-postgres:<major>-<version>`,
[ADR 0027](../adr/0027-database-images.md)), pulled from the same registry as Servera; the installer
sets `SERVERA_POSTGRES_IMAGE` accordingly, and a mirror can be named there.

`--cgroup-parent servera.slice` puts Docker's containers in that systemd slice, for
[a memory limit](servers.md#a-memory-limit-for-servera) that holds for all of them together. The slice and its
limit are yours to make: the installer only names it in `/etc/docker/daemon.json`. A `daemon.json` that is there
already is not changed, and the installer says so when it does not name the slice.

### A private installation

`--private` installs Servera for the computer it runs on and nobody else: it gets a free name that is
held for it but leads nowhere, asks for no certificates, and its edge listens on the loopback address
only. Apps open on that computer at `http://<app>.localhost`, and the dashboard at
`http://<name>.servera.run.localhost`. This is what Servera for Mac installs
([your own computer](your-own-computer.md#servera-on-a-mac-without-a-server),
[ADR 0099](../adr/0099-a-private-installation-on-your-mac.md)). It is for a first server, and is not
combined with `--join`, `--join-code` or `--tunnel`. `--node-name` names the server; without it, it has the
computer's name. **Publish…** in Settings → Domains opens it to everyone later, at its free name or
at a domain of yours ([guide](your-own-computer.md#publish-it)), and it can
[move to a server](your-own-computer.md#from-your-computer-to-a-server).

The setup token is not printed: it is `SERVERA_SETUP_TOKEN` in `/opt/servera/.env`.

### Servers without internet access or a public address

- **Offline install:** on a machine with access, pull and `docker save -o servera.tar` these images:
  `ghcr.io/servera-build/servera-server:v1.0.0`, `ghcr.io/servera-build/servera-agent:v1.0.0`, and every
  other image the release's [`compose.yaml`](../../deploy/production/compose.yaml) names: the edge
  (`ghcr.io/servera-build/servera-edge:<edge version>`,
  [ADR 0063](../adr/0063-rate-limits-and-the-edge-image.md)), PostgreSQL, Garage and BuildKit. Copy the file
  over, and run the installer with `--version v1.0.0 --images servera.tar`. Upgrades work the same way:
  `docker load -i …` then `upgrade.sh --version … --no-pull`. An image that is missing is named before anything
  changes.
- **TLS:** `--tls acme` (default) gets Let's Encrypt certificates and needs the domains to point at
  the server from the internet. `--tls internal` issues certificates from Caddy's own CA, for a LAN or
  a lab where Let's Encrypt cannot reach the server (browsers ask to trust it once). `--tls none`
  serves plain HTTP, for setups where another proxy terminates TLS. `--email` is optional: Let's
  Encrypt no longer sends expiry warnings, and Servera renews certificates on its own.
- **A Mac, a Windows PC or another Linux:** in an Ubuntu virtual machine, on Windows with WSL2
  ([Servera on your own computer](your-own-computer.md)).
- **A machine joining an installation from behind a router:** `--join … --no-public-address`
  ([Several servers](servers.md#a-machine-behind-a-router)).
- **A server joining an installation that has no public address itself**, on a computer or behind a
  tunnel: `--join-code …` in place of `--join` and `--node-token`. **Servers → Add Server** gives
  the whole command. The server needs a public IPv4 address, with UDP 51820 and TCP 80 and 443 open
  ([From your computer to a server](your-own-computer.md#from-your-computer-to-a-server)).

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
- **More servers need a public address.** Add one by its address, and Servera can then [move
  there](your-own-computer.md#from-your-computer-to-a-server); your domain keeps its tunnel. Until
  it has moved, a second machine behind a router cannot join.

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

The token is stored as the installation's Cloudflare token (Settings → Domains → **Cloudflare**); one that
replaces it there needs the same permissions. A custom domain works when its zone is in the same
Cloudflare account.

## After installing: five things to do

1. **Settings → You:** turn on two-step sign-in, and save its recovery codes
   ([your account](account-security.md)).
2. **Back up `/opt/servera/.env` outside the server.** `SERVERA_SECRET_KEY` decrypts every variable.
3. **Settings → Backups → Copies elsewhere → Set Up…:** a Hetzner Storage Box over SFTP, or S3 storage.
   See [backups](backups.md#copies-elsewhere).
4. **Settings → Sources:** add GitHub so private repositories build and pushes deploy
   instantly ([GitHub](github.md)).
5. **Save the recovery kit** (Settings → Backups → Recovery kit → Save…). The copies elsewhere are
   encrypted with its key; it is the one thing you need to restore them on a brand-new server.

## Files and directories

| Path | Contents |
|---|---|
| `/opt/servera/.env` | configuration and secrets ([replacing them](disaster-recovery.md#replacing-the-secrets-of-the-installation)) |
| `/opt/servera/compose.yaml`, `caddy.json` | stack definition (replaced on upgrade) |
| `/opt/servera/src` | source used to build the images |
| `/opt/servera/upgrade.sh`, `rotate-secrets.sh` | [updates](upgrading.md), and new secrets |
| `/var/lib/servera/backups` | the backups of this server (copies elsewhere are separate) |
| Docker volumes `servera-*` | control-plane database, certificates, build cache, CLI uploads (`servera-server-data`, kept 14 days) |
| Docker volumes `servera-vol-*` | your services' volumes |

## Testing the installer

`scripts/vm-install-test.sh` (macOS with Lima) installs a release-like build on a fresh Ubuntu 26.04
virtual machine exactly as on a server: firewall, Docker, secrets, the stack with `--tls internal`,
then deploys an app and fetches it over HTTPS, runs the installer again, upgrades with `upgrade.sh`
and reboots the machine to check that everything comes back on its own.
`scripts/vm-private-install-test.sh` does the same for a private installation.
`scripts/install-port-test.sh` (needs Docker) checks what the installer says about port 8080; CI runs it.

## Upgrading

`sudo /opt/servera/upgrade.sh` upgrades to the newest release (`--version <tag>` for another, or
run the installer again): the control-plane database is backed up first, apps keep serving, and the
upgrade rolls back automatically if the new version is not healthy. Settings → Updates says when a
new release exists. See [Updates](upgrading.md).

## Uninstalling

`docker compose -f /opt/servera/compose.yaml down` stops Servera but keeps every volume and backup.
Deleting data is deliberately a manual step: remove the `servera-*` volumes, the containers and then the networks
labelled `dev.servera.managed=true`, `/opt/servera` and `/var/lib/servera` yourself after taking final backups.
