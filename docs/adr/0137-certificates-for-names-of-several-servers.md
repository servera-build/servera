# 0137. Certificates for a name that leads to several servers

- **Status:** Accepted
- **Date:** 2026-12-26
- **Related:** [0009 Private networking](0009-networking.md), [0023 Cloudflare DNS](0023-cloudflare-dns.md),
  [0115 Moving the home](0115-moving-the-home.md)

## Context

A domain may have a record for every public server, and for a domain without a subdomain Servera suggests just that. The edge
of each server orders a certificate of its own. To check an order, Let's Encrypt opens one of the name's addresses, whichever
it likes and several times from different places. Only the edge that made the order knows the answer. In a trial with three
servers and Let's Encrypt's test CA (Pebble), 1 of 18 certificates arrived in the first 27 seconds. Each failed check counts
towards Let's Encrypt's limit of five an hour for a name.

## Decision

1. **A server that does not know the answer asks the others.** Caddy answers the checks of its own orders before any route.
   The edge sends the others to its agent, which asks the edges of all public servers at once and passes on the first answer.
2. **They ask over the private network.** An address there belongs to a server's key. The mesh firewall opens the edge's
   port 80 to other servers for it, though not to build servers that an extension added.
3. **Once.** A question that one server passed on carries a mark and is not passed on again.
4. **What nobody knows goes on as before,** to HTTPS: an app may have certificate orders of its own.

The same trial then gave 18 of 18 certificates in under four seconds.

## Alternatives considered

- **Asking at the public addresses.** It needs no change to the firewall. But a server that is gone stays in the list until
  somebody removes it, and its address may be somebody else's by then, whose answer would be believed.
- **One store of certificates for all servers.** One order would do for all of them, and the limit in the last point below
  would be gone. Every server would hold every key, and renewing would depend on the store. It may come later.
- **DNS checks.** They need a credential for the domain's DNS, which most domains here do not have.

## Consequences

- An order may first try the check over TLS (TLS-ALPN-01), which cannot be passed on. It fails when it arrives at another
  server, and the order goes on with the check over HTTP. Switching it off would take certificates from servers whose
  port 80 is closed.
- Servers ask each other once all of them have the new agent.
- Let's Encrypt gives the same name five certificates a week, so a name should lead to five servers at most.
