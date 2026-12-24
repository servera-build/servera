# Sign-in

**Settings → People → Sign-In** lets people sign in with an account they already have: Google,
Microsoft Entra, Okta, Keycloak, Authentik, GitLab or any other OpenID Connect provider, a SAML 2.0
identity provider (ADFS, OneLogin, Shibboleth…), or GitHub through the installation's GitHub App.

A provider's groups can give workspaces, and SCIM lets it add and deactivate people. Only the
installation's administrators see this page, and only from the dashboard or the Servera app, which
asks for your password first: an API token cannot change it. Design:
[ADR 0065](../adr/0065-sign-in-with-an-identity-provider.md),
[ADR 0073](../adr/0073-groups-scim-and-saml.md),
[ADR 0079](../adr/0079-paired-apps-confirm-the-password.md).

A provider sends people back to a public address: an installation that only runs
[on your own computer](your-own-computer.md) has to be published first.

## Adding a provider

**Add Provider**, then pick the provider. The dialog says where to register Servera there and has the
**redirect URI** to copy (`https://<your dashboard>/api/v1/auth/sso/callback`); the provider gives back a
**client ID** and a **client secret**. Servera asks the provider for its configuration before it
saves, so a mistyped address is caught there. The sign-in page then offers **Continue with <name>**.

The provider's row opens the same settings again. Its ⋯ menu has its groups, SCIM, the redirect URI
and **Remove…**.

### Google

1. In Google Cloud, open [Credentials](https://console.cloud.google.com/apis/credentials). In a new
   project Google first asks for the **OAuth consent screen** (Google Auth Platform): an app name
   and a support address are enough. Choose **Internal** for a Google Workspace where only your
   organization signs in, **External** otherwise.
2. **Create credentials → OAuth client ID**, application type **Web application**.
3. Under **Authorized redirect URIs**, add the redirect URI.
4. Paste the client ID and secret into Servera. Nothing else: the issuer is Google's.

### Microsoft Entra ID

1. In the Microsoft Entra admin center, open
   [App registrations](https://entra.microsoft.com/#view/Microsoft_AAD_RegisteredApps/ApplicationsListBlade)
   → **New registration**. Supported account types: this organizational directory only.
2. Redirect URI: platform **Web**, the redirect URI.
3. From the app's **Overview**, copy the **Directory (tenant) ID** and the **Application (client)
   ID**. Under **Certificates & secrets → New client secret**, copy the secret's **Value**.
4. In Servera, give the tenant ID (or your tenant's domain), the client ID and the secret. A shared
   tenant (`common`, `organizations`) is refused: anyone with a Microsoft account could sign in.

Entra never says whether an address was checked, so Servera trusts the addresses of the one tenant
you named; only add a tenant whose accounts you control.

### Okta

1. In the Okta Admin Console: **Applications → Create App Integration → OIDC - OpenID Connect**,
   **Web Application**.
2. **Sign-in redirect URIs**: the redirect URI.
3. Under **Assignments**, give the app to the people or groups who may sign in.
4. In Servera, give your Okta domain (`example.okta.com`), the client ID and the secret.

### Keycloak

1. In your realm: **Clients → Create client**, type OpenID Connect, with **Client authentication**
   on.
2. **Valid redirect URIs**: the redirect URI.
3. Copy the secret from the client's **Credentials** tab.
4. In Servera, give Keycloak's address (`https://auth.example.com`), the realm, the client ID and
   the secret.

### Another OpenID Connect provider

Authentik, GitLab, Auth0, Zitadel and the rest: pick **OpenID Connect**. Register Servera
there as a web application (sometimes called a confidential client) with the redirect URI, and give
Servera its **issuer**: the address that comes before `/.well-known/openid-configuration` in the
provider's discovery URL, such as `https://gitlab.com` or
`https://auth.example.com/application/o/servera/`.

The secret is stored encrypted and never shown again; leave it empty when you edit the provider to
keep it.

### SAML 2.0

For an identity provider that speaks SAML rather than OpenID Connect, pick **SAML**:

1. Add Servera to the identity provider as a SAML application (in ADFS, a relying party trust).
   Give it Servera's **entity ID** (`https://<your dashboard>/api/v1/auth/saml/metadata`, which is
   also Servera's metadata, for providers that import it) and its **ACS URL**
   (`https://<your dashboard>/api/v1/auth/saml/acs`). The dialog copies both.
2. Have it send the person's email address, as the NameID or in a `mail` / `email` attribute,
   **sign its assertions**, and send groups if you map them (below).
3. Give Servera the identity provider's metadata **URL** (or **Paste XML**). Servera reads it when
   you save; save again to pick up a renewed signing certificate.

Servera accepts only signed answers to its own requests, from the browser that asked: sign-in starts
on Servera's sign-in page, not from the identity provider's app portal (an unsolicited answer cannot
be tied to a browser). Its addresses are taken as checked: the identity provider is yours and signs
what it says.

## Who gets in

- **Someone with a Servera account** signs in to it when the provider confirms the same email
  address. The first time links the provider's account to it; after that the provider's own id finds
  it, even if the address changes.
- **An account with two-step sign-in, or an administrator's,** is never opened by an address
  alone: a provider would skip its second step. Its owner signs in with the password and code once,
  then chooses **Connect** next to the provider in **Settings → You**; from then on the provider
  signs them in.
- **An account made with an invitation's link that was not in an email** works the same: whoever
  invited them had the link too, so the password comes first, once. With **Providers only** there is no
  password to enter: the provider signs them in, and the password, sessions, passkeys and tokens the
  account had until then end.
- **Someone new** needs an invitation for their address: they choose **Join with <name>** on the
  invitation (or simply sign in), and the account is made with the invitation's workspace and role.
- **Someone with an account and a new invitation** joins its workspace the next time they sign in
  through a provider, which has just confirmed the address the invitation is for; the dashboard says
  which workspaces they joined. Already signed in, they find it in the workspace menu.
- **A domain can join without invitations**: set the provider's **Email domains** (`example.com`),
  and under **New people** the workspace they join, with a role. Anyone the provider signs in with an
  address of those domains gets an account in that workspace.
- **Email domains** alone limit who may sign in with that provider at all.
- An address the provider does not say it checked is refused: anyone could put someone else's
  address on an account. Microsoft Entra does not say so at all, so a Microsoft provider trusts its
  tenant's addresses. For another provider that does not say so, tick **Trust its email
  addresses**, which only makes sense when you control who has an account there.

Two-step sign-in is the provider's job here: Servera does not ask for its own code after a provider. While
only providers sign people in, only administrators can use a password or a
[passkey](account-security.md#passkeys).

## Staying signed in

A session started through a provider lasts **a day**. After that the sign-in page sends the browser
back to the same provider on its own, which usually signs them in again without a word; someone the
provider shut out is out of Servera within a day. When something was typed or pressed that this
would lose, the page stays under the sign-in instead, and the provider opens in a tab of its own. An API token or a
`servera login` made in such a session expires within 30 days, and so does every token made with it, so it does not outlast the provider's say
for long. Removing someone from a workspace takes effect at once, as always. Signing out forgets the
provider, so the next sign-in is a choice.

## Groups

A provider can give workspaces by group. **Groups…** in its ⋯ menu has a line for each: the group as
the provider sends it, a workspace and a role (viewer, member or admin):

| Group | Workspace | Role |
|---|---|---|
| `engineering` | Acme | Member |
| `platform` | Acme | Admin |

- At each sign-in, the mapped workspaces follow the person's groups: the highest role of their
  groups, and a workspace that a group gave and no group gives any longer is left. A membership made
  by an invitation or by hand is never changed by a group, nor one whose role was later changed by
  hand. In **People**, a person's ⋯ menu says when a group gave their role, and an account that the
  provider disabled says so in its row.
- Someone new with a mapped group gets an account, as an invitation would give them.
- **Only people in these groups can sign in** turns everyone else away.
- The groups come from the `groups` claim (OpenID Connect) or attribute (SAML); name another under
  **Groups claim** / **Groups attribute**. For SAML, the usual attributes of ADFS and Shibboleth are
  read too. Microsoft Entra sends group object IDs unless the app is set to send names; map what it
  sends. Owners are made by people, never by a group.

## Provisioning (SCIM)

With SCIM the identity provider adds people to Servera and, more importantly, deactivates them the
moment they leave, instead of at their next sign-in. **Turn On SCIM** in the provider's ⋯ menu shows
the **base URL** (`https://<your dashboard>/api/v1/scim/v2/<provider id>`) and a **token**, once; give
both to the identity provider's provisioning settings (Okta: SCIM 2.0 with HTTP header
authentication; Entra: Provisioning → Automatic, Tenant URL and Secret token).

- **Users**: a provisioned address that already has an account is linked to it; others get an
  account without a password, which signs in through the provider. Deactivating a user (or deleting
  it) disables the account: its sessions end, with the [Team only](domains.md#only-the-team) domains
  and the shells they opened, its API tokens stop working, and it cannot sign in until the provider
  activates it again. Accounts are never deleted: who deployed what stays in the
  Activity Log.
- **Groups**: pushed groups feed the same mapping as sign-in groups, applied as soon as the provider
  sends a change. An account that was there before gets its workspaces once its owner has signed in
  through the provider, unless its address was proven already.
- The provider reaches the accounts of its **Email domains** (all, when it names none), never an
  installation administrator's active state: an administrator is disabled in Servera.
- **New SCIM Token…** replaces the token; **Turn Off SCIM…** stops it. Accounts stay as they are.

## Providers only

Once there is a provider, **Passwords → Administrators** turns passwords off for everyone except the
installation's administrators, who keep theirs so a provider that is down or misconfigured never
locks the installation. The sign-in page then shows the providers, with **Use a Password** folded
away below them. Removing the last provider turns passwords back on.

## GitHub

**GitHub** as a provider uses the installation's GitHub App, so there is nothing to register. The app
needs one permission that Servera cannot ask for when it creates the app. In the app's settings on
GitHub:

- **Permissions → Account permissions → Email addresses: Read-only**, then save: GitHub asks people
  to allow it the first time they sign in.
- **Callback URL**: the redirect URI above. An app created by v0.1.0-rc.17 or later has it.

## Not here yet

Signing in from the identity provider's app portal (IdP-initiated SAML), and SAML single logout.
