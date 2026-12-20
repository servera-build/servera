# 0086. An installation with no public server: Cloudflare Tunnel

- **Status:** Accepted
- **Date:** 2026-12-20
- **Refines:** [0023 Cloudflare DNS](0023-cloudflare-dns.md), [0085 Servers without a public address](0085-servers-without-a-public-address.md)

## Context

ADR 0085 lets a machine behind a router join an installation that already has a public server. Many
people who would try Servera have no public server at all: one machine at home, a router they cannot
or do not want to open, often a provider's shared address (CGNAT) that no port forward reaches. For
them, the first server itself has to be reachable without an open port.

Cloudflare Tunnel does that: a connector (`cloudflared`) on the machine dials out to Cloudflare, and
Cloudflare sends the requests for the hostnames routed to the tunnel back through it. It is free,
works behind any router, and Servera already talks to Cloudflare's API for DNS (ADR 0023).

What it costs, from Cloudflare's own documentation:

- **Every hostname is a record in the same Cloudflare account**: a proxied CNAME to
  `<tunnel id>.cfargotunnel.com`. A hostname whose DNS is elsewhere cannot use the tunnel.
- **Cloudflare's free certificate covers one level**: `example.com` and `*.example.com`, not
  `*.apps.example.com`. Deeper names need Advanced Certificate Manager (paid) or Total TLS.
- **Cloudflare ends TLS** and sees the traffic; HTTP only (a TCP service would need `cloudflared` on
  every client).
- **Cloudflare's terms restrict serving video and other large files** through its CDN from outside
  Cloudflare.

## Decision

### 1. Installed as such

`install.sh --tunnel` installs the first server of a new installation with no public address. It
asks for a Cloudflare API token (read without echo, or `CLOUDFLARE_API_TOKEN`) with:

- **Account → Cloudflare Tunnel → Edit**, for the account of the zones below;
- **Zone → Zone → Read** and **Zone → DNS → Edit**, for the zones of the dashboard and the apps.

Before installing anything, the installer checks the token against Cloudflare: both domains must be
in zones it can edit, in one account, and the apps domain must be **a zone itself** (`example.com`,
not `apps.example.com`), so every generated domain (`<service>-<project>.example.com`) is one level
deep and covered by the free certificate. `--deep-certificates` skips that check for a zone with
Advanced Certificate Manager or Total TLS.

The token is written to `/opt/servera/.env` (root only, like the secret key) as
`SERVERA_CLOUDFLARE_TOKEN`. On its first start the control plane stores it sealed as the
installation's Cloudflare token (Settings → Cloudflare, ADR 0023), unless one is stored already;
from then on the stored one is used, and replacing it there must keep the Tunnel permission. The
edge serves plain HTTP (`--tls none`): Cloudflare holds the certificates.

### 2. The control plane keeps the tunnel and its records

A reconciler in the control plane, every 15 seconds and whenever domains change:

1. **The tunnel.** Named `servera-<installation id>`, remotely managed (`config_src: cloudflare`),
   created once in the zones' account; its id and connector token are stored sealed. One that was
   deleted at Cloudflare is created again, and its records follow.
2. **Its configuration.** One ingress rule: everything to `http://servera-edge:80`. The edge routes
   by host as it does for every installation.
3. **The records.** Every hostname Servera serves (the dashboard, generated domains, custom domains in
   the account's zones) gets a **proxied CNAME** to the tunnel, each with the comment
   `servera:<installation id>`. Only records with that comment are changed or removed: a name that
   already has another record is left alone, and the domain shows why. A removed domain's record is
   removed. A custom domain in a zone the token cannot edit cannot be routed, and its Set Up panel
   says so.

The agent of the control plane's server runs the connector as a system container
(`servera-tunnel`, Cloudflare's `cloudflared` image at a pinned version, on `servera-system`), with
the connector token from the desired state. It starts it, replaces it when the token or the image
changes, and removes it when the installation has no tunnel.

### 3. The edge behind the tunnel

- **Client addresses.** The edge already believes Cloudflare's addresses and takes the client from
  `Cf-Connecting-Ip`; behind the tunnel the requests come from the connector on `servera-system`,
  so that network's subnet is believed too. Rate limits, logs and apps see the visitor's address.
- **HTTPS.** Requests reach the edge as HTTP. Ones that reached Cloudflare as HTTP
  (`X-Forwarded-Proto: http`) are redirected to HTTPS by the edge; apps get
  `X-Forwarded-Proto: https`, so one that insists on HTTPS does not loop.

### 4. What a tunnel installation does not do (yet)

- **TCP proxies**: refused, with the reason.
- **More servers**: a tunnel installation is one server for now. Adding servers to it, public or not,
  is later work (the control plane's server has no public address, and ADR 0085 needs a public hub).
- **Moving to a public address**: later; reinstalling with a public address and restoring is the
  way today.

## Failure modes

| What happens | Effect | Why it is acceptable |
| --- | --- | --- |
| The connector stops or crashes | The installation is unreachable from the internet until Docker restarts it (seconds) | Restart policy `always`; the agent checks it on every reconcile |
| Cloudflare is down or the machine's internet is | Unreachable | The same as any server losing its uplink; services keep running and serve again when it is back |
| The tunnel is deleted at Cloudflare | Unreachable until the next reconcile (15 s at most) creates a new one, points every record at it and restarts the connector, and Cloudflare routes the names to it (about a minute and a half more, measured) | The reconciler owns it |
| A record is deleted or changed at Cloudflare | That hostname fails until the next reconcile puts it back | Only records with Servera's comment are touched |
| The API token is revoked or loses a permission | The tunnel keeps serving (the connector has its own token); new domains get no record, and the domain's status says why | Settings → Cloudflare takes a new token |
| A visitor sends `X-Forwarded-Proto` or `Cf-Connecting-Ip` itself | Ignored: only Cloudflare's addresses and `servera-system` are believed | The connector sets them for every request |
| A generated domain clashes with an existing record in the zone | That domain is not routed; its status names the clash | Servera never changes a record it did not create |

## Verified

Against Cloudflare itself, with a scoped token that expired in a week and was deleted afterwards: an
Ubuntu 24.04 VM on a Mac (Lima), behind the Mac's NAT with no port forwarded, installed with
`--tunnel`, the dashboard at a test name and the apps under the zone.

- The tunnel was created and its connector registered four connections; the dashboard answered from
  the internet through Cloudflare (HTTPS with Cloudflare's certificate for the zone), and HTTP was
  redirected to HTTPS with its path.
- A template added through the dashboard's API got its generated domain at once and answered from
  the internet 35 seconds later, image pull included.
- The tunnel deleted at Cloudflare: Servera noticed in 13 s, made a new one, pointed both records at
  it and restarted the connector within 18 s; Cloudflare served the names again 123 s after the
  deletion.
- A record deleted at Cloudflare was back in 16 s; its app answered in 19 s.
- The VM off: Cloudflare answered 502. Started again: the dashboard and the app answered 8 s after it
  booted.
- The edge logged the visitor's own public address, not the connector's.
- Found and fixed: the installer's wait for the dashboard resolved the name before its record
  existed, and the machine's resolver kept "no such name"; it resolves through Cloudflare's DNS over
  HTTPS now.

## Alternatives considered

- **A wildcard record (`*.example.com`)**: one record for every generated domain, but it captures
  every name of the zone that has no record of its own, and a zone is often shared with other sites.
  Exact records are created and removed with the domains.
- **The installer creating the tunnel** (curl against the API): the control plane already holds the
  token and talks to Cloudflare, and the tunnel has to be kept, not only created.
- **ngrok, Tailscale Funnel, Pangolin**: ngrok's custom domains are paid; Funnel serves only its own
  `ts.net` names; Pangolin needs a public server, which this installation does not have (and ADR 0085
  covers that case natively).
- **A relay run by the Servera project**: rejected in ADR 0085.

## Consequences

- One machine anywhere, with a Cloudflare account and a domain on it, runs Servera with nothing opened.
- Everything it serves goes through Cloudflare: HTTP only, Cloudflare's terms, Cloudflare's view of
  the traffic. The installation guide says so before the command.
