# Domains

An app gets an address with its first deployment. A domain of your own works as soon as its DNS
points at Servera.

## A generated domain

An app that answers HTTP gets one when its first deployment in an environment goes live, and its
deploy log says so. One that prepares itself first has two minutes to answer. A worker, a cron job or
a service that answers nothing stays off the internet. So does a service of a [Compose file](compose.md), a
template or a [project moved here](import-from-railway.md) that publishes nothing there, although it answers.
A domain you remove is not given back, also not in an environment you make from this one.
**Generate Domain** on its Overview, or under **Add Address** in Settings → Networking, adds one later;
templates and imports add their own.

It is `<service>-<project>.<base domain>`, or `<project>.<base domain>` for a service named as its
project (a project made from one repository), unless another service already has that name; outside
production the environment follows (`-staging`). `<project>` is the project's name when the address is
made: a rename leaves the addresses there are, and new ones carry the new name. The base domain itself
can change, every generated name following it ([Move to another domain](moving-domains.md)).

## Your own domain

**Add Address → Custom Domain…**, in the service's Settings → Networking, takes one, such as
`api.example.com`. Until its DNS points at Servera the list says so, and what it points at now;
**Set Up** beside it gives [the record to create](#the-record-to-create).

Servera's own host names cannot be added to a service: the dashboard's, and `s3.<base domain>` of
the storage gateway, which every bucket's traffic goes through.

## The port it answers on

Requests go to the port in Settings → Networking → **Port**; left empty it is the one Servera gives the
app as `PORT`, and the field names it (`Automatic, 8080`). An app that listens somewhere else gets no
requests: the Overview then says **Nothing answers on port 8080**, and **Use Port 3000**, the one it does
listen on, sets that port and deploys it.

## What the states mean

Servera looks up every custom domain through public resolvers (1.1.1.1 and 8.8.8.8 by default),
right after it is added and then every 10 minutes. A domain that already points here and only waits for
its certificate is looked at every minute in its first hour, so it shows as live soon after the
certificate arrives. Your app does not notice: a domain behind Cloudflare is asked for a path that
Servera's edge answers itself (`/.well-known/servera/check`). **Set Up** beside a domain
(**Details**, where nothing is to be set up) says what it waits for, and **Check Again** there looks
right away.

| State | Meaning | What to do |
|---|---|---|
| **Live** | DNS points here and the domain serves HTTPS with a valid certificate. **DNS and Certificate** in its ⋯ menu says until when; it renews by itself. | Nothing. |
| **Waiting for certificate** | DNS points here; the certificate is requested on the first HTTPS visit. | Open the domain once. |
| **Points to Railway** (or another host) | DNS still points at another platform, which keeps serving it. Normal right after an import. | Switch the record when you are ready (below). |
| **Points elsewhere** | DNS points at an address that is not this installation. | Check the record. |
| **Behind Cloudflare proxy** | The record is proxied (orange cloud), and none of your servers answers through it: it leads elsewhere, Cloudflare's HTTPS settings stop it, or there is no certificate yet. One that leads here is **Live**, with the proxy on. | Check the record, and that the SSL/TLS mode is **Full (strict)**. If no certificate is issued, set the record to DNS only until it is. |
| **No DNS record** | The name does not resolve. | Create the record. |
| **Check failed** | The resolvers did not answer. | Nothing: Servera asks again by itself. **Check Again** asks now. |
| **Local** | Served on your own network, without a public certificate: a `*.localhost` address, or a name that leads to this network. | Nothing. |

The state is information only: routing never depends on it. The edge serves a domain as soon as it
is added, so moving the DNS record is the only switch.

The state stands in amber beside the address on the service's Overview too, and a press on it leads to
the domain in its settings. A domain in **No DNS record**, **Points to Railway** (or another host) or
**Behind Cloudflare proxy** is also in [the list of what needs you](needs.md), at the end of the bar, with the button
that leads to its settings.

## The record to create

- **A subdomain** (`api.example.com`): a `CNAME` to the service's generated domain. If the service
  moves between servers the record stays right.
- **An apex domain** (`example.com`): `A` (and `AAAA`) records to the server's public addresses,
  because most DNS providers do not allow a CNAME at the apex. Providers with CNAME flattening
  (Cloudflare) also accept the CNAME.

**Set Up** on the domain lists the exact records. On a local installation the generated domain is a
`*.localhost` name the internet cannot resolve, so it asks for an `A` record to the server's
public IP instead.

Servera knows its public addresses from each server's public endpoint and from
`SERVERA_PUBLIC_IPS` (comma-separated; for a load balancer or floating IP in front of the servers).
Where it knows none, **Set Up** says so, with the record's type and name: set `SERVERA_PUBLIC_IPS` and
it fills in the address.
`SERVERA_DNS_RESOLVERS` (default `1.1.1.1:53,8.8.8.8:53`) sets the resolvers used for the checks.

## Setting up with Cloudflare

When the domain's DNS is on Cloudflare, Servera can create the record itself
([ADR 0023](../adr/0023-cloudflare-dns.md)):

1. **Connect once:** Settings → Domains → Cloudflare. **Create one in Cloudflare** opens Cloudflare's
   form for an API token named Servera; it needs the permissions **Zone → Zone → Read** and
   **Zone → DNS → Edit**, with Zone Resources limited to the domains you serve from Servera. Paste it;
   the token is stored encrypted and never shown again. The same row then lists the domains of your
   services that are on Cloudflare, each leading to its service, with a word where one does not
   arrive here yet, and the domains the token can edit that no service uses.
2. **Per domain:** press **Set Up** on it, then **Set Up with Cloudflare**, which shows the change
   record by record (what is there now, with its proxy state, and what it becomes); **Apply** makes
   it. Records of other types on the same name (TXT, MX, CAA…) are left alone.
   New records are DNS only, so the certificate can be issued.
3. **Move Back…** in the domain's ⋯ menu removes what Servera created and restores the records it
   replaced, exactly. It refuses if the records were edited in Cloudflare since, and says what changed.
4. **Turn On Cloudflare Proxy…**, in the same menu, becomes available once the domain is Live. Set
   the zone's SSL/TLS mode to **Full (strict)** in Cloudflare first; Servera then checks the domain
   through the proxy, and shows it as Live while Cloudflare reaches this server.

**From the CLI and AI agents.** `servera domain shop.example.com` and the MCP tool
`generate-domain` set the records up in Cloudflare at once when the name has no address records
there yet: nothing that works changes. When it has some (it serves something else today), they are
left alone and the answer says what would change; `servera domain dns shop.example.com --replace`
or the MCP tool `setup-domain-dns` (which agents' clients ask you to approve) makes the change. Only
the installation's owner, with a token that is not limited to projects, can change DNS.

The target is a CNAME to the service's generated domain (also at the zone apex: Cloudflare flattens
it), so the record stays right when the service moves between servers.

## Moving a domain from Railway

After [importing from Railway](import-from-railway.md) the custom domains are already on the Servera
services, showing **Points to Railway**: Railway keeps serving them until the record moves. For each
domain, one at a time:

1. **Lower the TTL** of the record (to 60 or 300 seconds) a day ahead, so a move back is quick.
2. **Start with a domain nobody depends on** (a staging or admin subdomain).
3. **Change the record** to the one **Set Up** on the domain gives, or with **Set Up with Cloudflare** (above),
   which also keeps the old record for Move Back. On Cloudflare, set it to **DNS only** (gray
   cloud), so the first certificate request reaches the server directly and Servera can see the record.
4. **Wait for Live.** Check Again, then open the domain once if it says Waiting for certificate.
5. **Turn the Cloudflare proxy back on** if you want it, with SSL/TLS mode **Full (strict)**: the
   server has a valid certificate, so Cloudflare can verify it. Renewals use the HTTP challenge,
   which Cloudflare passes through to the server.
6. **Keep the Railway service** until the domain has been live for a while. Moving back is changing
   the record back.

Remove the domain on Railway only at the end: Railway stops serving it as soon as it is removed
there.

## Wildcards

A custom domain can be `*.example.com`: every name one label under it (`acme.example.com`,
`globex.example.com`) reaches the service, for a product that gives each customer an address.
`a.b.example.com` and `example.com` itself are not covered, and a name with a domain of its own wins.

- Create one record, `*` (an `A` to this server, or a `CNAME` to the service's generated name).
  The check looks up a name under it and says Live once it points here.
- Each name gets its own certificate on its first HTTPS visit. Let's Encrypt issues at most 50 a week
  per registered domain, so a product with more new names than that a week is not served well yet.
- Team only (below) covers every name under it.

See [ADR 0061](../adr/0061-wildcard-domains.md).

## Only the team

A pull request's preview, a staging site or an internal tool does not have to be open to the
internet. **Only This Project's Team** in a domain's ⋯ menu makes it **Team only**: a visitor signs
in to Servera first, and only people who can see the project (any role) get through. It applies at
once, with no deploy, and **Open to Everyone** takes it off.

- A visitor who is not signed in is sent to Servera's sign-in page, then back to the page they asked
  for. Signing in lasts seven days on that domain, and no longer than the dashboard session it came
  from: after signing out, a password reset or the account's deactivation, the next request is refused.
  Someone removed from the workspace is shut out within a minute.
- A connection that is already open, such as a WebSocket or a stream of events, is not ended by any of
  this: it lasts until the page or the app closes it. Restart the service to end them all.
- Requests that are not pages (an API call, a form post) without a sign-in get `401` instead of a
  redirect.
- The app sees no Servera cookie and still needs its own login if it must know who is calling.
- Every request is checked with the control plane: meant for previews, staging and internal tools,
  not a busy public site. If the control plane is down, protected domains are too.

See [ADR 0058](../adr/0058-domains-behind-sign-in.md).

## Caching and a CDN

Servera's edge serves every request from the app and caches nothing. For a CDN in front of a domain,
turn on Cloudflare's proxy (the orange cloud, [Setting up with Cloudflare](#setting-up-with-cloudflare)):
Cloudflare then caches what the app marks cacheable and serves it from near the visitor.

- The app decides what is cached, with `Cache-Control` (`public, max-age=31536000, immutable` for
  files whose names change with their content, such as a bundler's assets).
- Behind the proxy, rate limits and access logs still see the visitor's own address
  ([Rate limits](#rate-limits)).

## Why a domain can only be tested for real on a public server

A certificate authority checks that the domain reaches the server that asks for the certificate.
A local installation is not reachable from the internet, so custom domains on it show where their DNS
points but never become Live. Test the switch on a public server with a domain you can afford to
break for a few minutes.

## What your app learns about a visitor

The app sees only the edge's connection. What the edge knows of the visitor is in the headers it adds to each request:

| Header | Holds |
| --- | --- |
| `X-Forwarded-For`, `X-Real-IP` | The visitor's address, also behind Cloudflare's proxy or a tunnel |
| `X-Forwarded-Proto` | `https` or `http` |
| `X-Forwarded-Host` | The name in the visitor's browser, with its port |
| `X-Request-Id` | The request's ID in the [HTTP logs](http-logs.md) |

Whatever a visitor sends under these names is replaced. `CF-Connecting-IP`, `True-Client-IP`, `X-Client-IP` and
`X-Cluster-Client-IP` hold the same address when a request has them, and `Forwarded` and the other `X-Forwarded-…` headers
in use are taken out. Let your app trust its proxy, whatever the proxy's address is, for the headers in the table. A service
has no other way in from the internet, unless you gave it a [TCP proxy](tcp-proxy.md).

- **Another CDN in front** (not Cloudflare): the address is the CDN's, as Servera cannot tell whether what it says is true.
- **IPv6 straight to the server:** the address is the visitor's own, with Docker 29 or newer. Docker then has the server pass
  IPv6 packets on, and that has to stay so: do not set `net.ipv6.conf.all.forwarding` to 0. In rare setups every such
  visitor has the address of a Docker network instead, and so does everybody through Cloudflare where the domain has only an
  `AAAA` record. The agent's log says why: `docker logs servera-agent 2>&1 | grep IPv6`. One reason is a Linux kernel that takes
  its IPv6 route from the router itself, which Ubuntu's own setup does not do.

## Rate limits

**Rate Limit…** in a domain's ⋯ menu sets how many requests one visitor may make per second, minute
or hour. Beyond it, the edge answers `429 Too Many Requests` before the request reaches the service
(or the sign-in of a Team only domain). It applies at once, with no deploy; **Remove Limit** takes
it off.

- A visitor is an address, or with IPv6 the network around it (its /64), as one visitor has many addresses there. Behind
  Cloudflare's proxy (orange cloud), it is the visitor's own address, which Cloudflare passes on, not Cloudflare's; Servera
  believes that only from Cloudflare's published addresses.
- The window slides: 100 a minute is 100 in any 60 seconds, not per clock minute.
- Each server counts on its own. A service served from several servers lets a visitor make up to the
  limit on each.
- People behind one address (an office, a mobile carrier) share its limit, and so do servers in one /64 at some hosting
  providers: leave room for them.

See [ADR 0063](../adr/0063-rate-limits-and-the-edge-image.md).

## Limits at the edge

The edge (Caddy, on every server) bounds what a client can hold open without making a request: a
request's headers must arrive within 15 seconds, so a client that trickles them in to tie up
connections (slowloris) is cut off, and an idle keep-alive connection closes after two minutes.
Request bodies and responses have no time limit, so uploads, server-sent events and WebSockets run as
long as they need.

They also outlive changes elsewhere: a deploy, a domain added to another service or a server going
offline does not close a WebSocket. One ends when its own address loses access: the domain is
removed, given to another service, or put behind sign-in. Clients that reconnect on their own (most
WebSocket libraries do) then get the new answer ([ADR 0096](../adr/0096-streams-that-outlive-edge-reloads.md)).

## When the app does not answer

A visitor's browser then shows a page with one sentence instead of an empty one, light or dark as
the visitor's system is, and without Servera's name on it, since the address is your app's:

- **Not Answering**: the app did not accept the request, or the server it runs on is offline;
- **Too Many Requests**: the visitor is over the domain's rate limit;
- **Nothing Is Here Yet**: no service is deployed at the address.

The page asks again by itself while somebody looks at it, and opens the app when it answers. What
the app itself answers is never replaced, whatever its status, and clients that do not ask for HTML
get the plain answers they always had.
