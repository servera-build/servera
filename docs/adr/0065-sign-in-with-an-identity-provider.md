# 0065. Sign in with an identity provider

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

People signed in with an address and a password. A team that already keeps its people in Google
Workspace, Microsoft Entra, Okta or Keycloak wants them to sign in there: one place to add and
remove people, its own two-step rules. Developers expect "Sign in with GitHub".

## Decision

1. **OpenID Connect, with any provider.** The administrator adds providers (issuer, client ID, an
   encrypted secret); the sign-in page shows a button for each. The authorization code flow with
   PKCE and a nonce; the identity token's signature, issuer, audience and expiry are checked by
   go-oidc against the provider's published keys. The trip is bound to the browser that started it
   (a cookie with a hash of its state), so nobody can sign someone into an account of theirs.
2. **GitHub through the installation's GitHub App**, which already has a client: new apps get the
   callback URL. **Email addresses: read** is added on GitHub by hand, as Servera's steps say: an
   app's manifest cannot ask for an account's permission (GitHub refuses it whole, which kept new
   installations from connecting GitHub from v0.1.0-rc.17 to rc.43).
3. **Only checked addresses.** An identity is linked to the account with its address when the
   provider says it checked the address (`email_verified`), and is found by the provider's subject
   after that. A provider that never says so (Microsoft Entra) can be trusted explicitly by the
   administrator. A new person gets an account with their invitations, or by joining the provider's
   workspace when their domain is allowed; otherwise nothing is made. An existing account accepts
   its open invitations at each provider sign-in too, on the same proof; the address an invitation
   names is the one the provider just confirmed. Signed in some other way, the account sees them in
   the workspace menu and joins or declines them there, once its address is proven (ADR 0043). An account
   whose address is not is never shared with whoever the provider signs in: its owner connects the provider
   with the password, or, with providers only, takes it over without one (2026-12-24). Allowed domains limit who may
   use a provider at all.
4. **A session started this way lasts a day**, without sliding. The sign-in page sends the browser
   back to the same provider once, so people rarely notice, and someone the provider shut out loses
   Servera within a day. Servera's own two-step sign-in is not asked after a provider.
5. **Providers only** leaves passwords to the installation's administrators, so the installation
   can always be entered when a provider fails. Removing the last provider turns passwords back on.

## Alternatives considered

- **Refresh tokens to recheck silently**: providers differ in whether they issue them, and storing
  them makes Servera hold long-lived credentials for every person; a day-long session and a redirect
  give the same result.
- **SAML**: older and heavier; most providers speak OpenID Connect. Later, with SCIM and group
  mapping, if teams need them.
- **Linking by address without the provider's confirmation**: an account at a provider anyone can
  register with could take over someone's Servera account.

## Consequences

- A person may have both a password and providers; one with no password (made through a provider)
  can only sign in through it.
- `servera login` and Team-only domains (ADR 0058) work unchanged: both go through a browser session.
- The provider must be reachable from the control plane (discovery, keys, the token exchange).
