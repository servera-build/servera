# Your account

**Settings → You** ([ADR 0034](../adr/0034-account-security.md), [ADR 0111](../adr/0111-passkeys.md)). The dashboard controls every
server, database and secret of the installation, so its sign-in is worth a second step.

You sign in with your email address, or through an identity provider when the installation has one:
each has a row here, such as **Sign In with Google**, with **Connect**
([Signing in with an identity provider](sign-in.md)). An account that a provider made has no password,
no two-step sign-in and no passkeys here: the provider looks after how you sign in.

## Your name and picture

The first row opens both. The people in your workspaces see them in People, in the Activity Log and
on invitations, on the dashboard and in the apps.

**Choose Picture…** takes any image and crops it to a square from its center; without one, your
initials stand there, and **Remove** brings them back. In the iPhone and Mac apps, tap the circle
beside your name ([ADR 0084](../adr/0084-a-persons-picture.md)). An API token cannot change either
(`PATCH /api/v1/me`, from a dashboard session or the Servera app).

## Your email address

**Email** changes the address you sign in with. It asks for your password (and a code with two-step
sign-in). With [an email server](alerts.md#the-email-server) it then mails a code to the new address, which
works for 15 minutes; the address changes once you enter it, and the old one is told by email. A new
password ends a code that was sent before it. Every other browser is signed out. Your workspaces,
passkeys, tokens and paired apps stay. A notification channel that sends to the old address keeps doing so:
change it under **Notifications**.

- **Without an email server only an administrator of the installation can change their address**, and it
  changes at once. Nobody proves then that an address is theirs, and whoever has one can join the workspaces
  it is invited to and is the account that an identity provider signs in to.
- **An address that another account has** is refused. With an email server it is said only once the code
  is entered: until then nothing says that it has an account.
- **An account that an identity provider made or manages (SCIM)** keeps its address: the provider knows
  it by that. So does one that signs in through a provider with SCIM turned on.

The change is in the Activity Log with both addresses. An API token cannot make it.

## Two-step sign-in

After the password, a six-digit code from an authenticator app on your phone (1Password, Google
Authenticator, Authy, Bitwarden, Microsoft Authenticator…).

1. Turn on **Two-step sign-in** and scan the QR code with the app. **Enter Key by Hand** shows the
   key instead (time-based, 6 digits, 30 seconds); on a phone, **Open Authenticator App** passes it
   on. The QR code is drawn on your server: the key never goes to a QR service.
2. Enter the code the app shows.
3. **Save the ten recovery codes** (Copy or Download). Each signs you in once when the phone is not
   at hand; they are shown only now. Keep them in a password manager or on paper, not on the server.

Turning it on signs out every other browser. From then on, signing in asks for the code after the
password; six digits sign in without a click. **Use a Recovery Code** takes one of the ten instead.
A code works once, and wrong codes count toward the account's sign-in limit (20 failures in
15 minutes) like wrong passwords.

**Recovery codes** makes ten new ones (the old ones stop working), and says so when three or fewer are
left. Turning two-step sign-in off goes back to a password alone. Both ask for the password and a
current code or a recovery code, and are in the Activity Log.

What it covers: signing in to the dashboard, and so `servera login`, which is approved in a signed-in
browser or on a paired phone. **API tokens are not asked for a code**: a token is a secret you created while signed in,
limited to the projects and role you chose, and revocable under **Agents and Tokens**
([API tokens](api-tokens.md)). A token cannot change how the account signs in.

An administrator with neither this nor a [passkey](#passkeys) is reminded once there is a project
([Is everything fine?](needs.md)).

## Passkeys

A passkey signs you in with a fingerprint, a face or a PIN: nothing is typed, so there is nothing to
type into a page that only looks like yours. It is kept by your computer, your phone, a password manager
or a security key.

**Settings → You → Passkeys → Add** asks for your password (and a code with two-step sign-in), then the
browser asks where to keep it. It gets a name by itself, such as **iCloud Keychain** or **Chrome on Mac**;
**Rename…** and **Remove…** are in its ⋯. An account has at most 20.

On the sign-in page the browser suggests it in the email field. **Use a Passkey**, below, asks for one
that is not suggested, for example on a phone nearby or a security key. No code is asked after it: a
passkey is both steps. A security key without a PIN or a fingerprint is refused.

**Your password stays**, and alone still opens the account: a passkey only means that you no longer type it.
To close that too, turn on two-step sign-in beside it. Changing the password or turning on two-step sign-in
leaves the passkeys as they are; if somebody else knew the password, remove those that are not yours.

**A passkey belongs to one address**, the dashboard's name on the day it was made:

- When the dashboard moves, the old ones stop working. Sign in with your password at the new address, add
  a new one and remove the old. The list says where each was made ([Moving domains](moving-domains.md)).
- Where the dashboard has only an IP address there are no passkeys, and the row is not there.
- On [your own computer](your-own-computer.md) they work in the browser at `http://localhost` and at the
  dashboard's name under `.localhost`, each with its own. Browsers do not tell the programs of one computer
  apart there, so confirm a passkey only on a page you opened yourself.

**A device was lost or stolen:** sign in elsewhere with your password and remove its passkey. That signs out
the browsers that came in with it. Sign out the device itself too, under **Where you are signed in**, if
it had signed in with the password. If you used `servera login` or an agent on it, remove its token under
**Agents and Tokens**: it keeps working otherwise.

**"This passkey may have been copied"**: some security keys count how often they were used, and this one
came with a number that was used already. It is refused, and the Activity Log says so. Sign in with your
password, remove it, and add the key again if you still have it.

The Activity Log has each passkey that was added, renamed or removed, and says of a sign-in that it was
with one. `servera login` works as always: it is approved in the browser you signed in to. An API token
can neither add nor remove a passkey.

## Password

At least 12 characters. **Password** asks for the current one and signs out every other browser.

## Where you are signed in

Every browser and every paired app that is signed in as you: this one first, the others with when they
were last here. The ⋯ menu of each says its address or its model and since when, and has **Sign Out**;
the menu of this one has **Sign Out Everywhere Else**, which ends the browsers and the apps. **Connect
iPhone or Mac** pairs an app ([The iPhone and Mac apps](phones.md)).

Agents, computers with the CLI and tokens are not in this list: they are under **Agents and Tokens**
([API tokens](api-tokens.md)), and keep working.

### Somebody may have your session

A copied session is the one you are using, so it is not among the others:

1. Choose **Sign Out Everywhere Else**, then sign out of this browser too, and sign in again.
2. Under **Agents and Tokens**, sign out or revoke everything, and make again what you need.
3. Change your password, and remove every passkey you do not know.

On the server, `account reset-password` ([below](#locked-out)) does all of it at once: it ends every
session and removes every passkey and token.

## In the Servera app

The iPhone and Mac apps show the same settings under **Settings → You**. Changing the
password or setting up two-step sign-in first asks for your password, and a code when two-step
sign-in is on; the app may then change them for ten minutes. The same goes for backups and sign-in
providers ([ADR 0079](../adr/0079-paired-apps-confirm-the-password.md)). **Sign Out Everywhere Else**
in the app signs out every browser; a single app is signed out as [its guide](phones.md#sign-an-app-out)
says. An account that signs in only through an identity provider has no password to confirm, and uses
the dashboard.

## Locked out

The sign-in page has the command with your address in it: **Forgot it?** after a wrong password, and
**Lost Your Codes?** under **Use a Recovery Code**. It runs on the control plane's server (whoever can
run commands there already has the server and its secret key, so this opens nothing new):

```bash
# Lost the phone and the recovery codes: two-step sign-in off, passkeys removed, signed out everywhere.
docker exec servera-server servera-server account reset-two-step you@example.com

# Forgot the password: a new random one is printed once, passkeys removed; change it after signing in.
docker exec servera-server servera-server account reset-password you@example.com
```

The second one also gives a password to an account that never had one: an administrator who signs in only
through an identity provider needs it to update Servera or to change its address. Where the account's
[address was changed](#your-email-address), both name the one it has now: run the command again with that.

Both remove every passkey of the account: one that somebody else added, or has on a stolen device, would
outlive the new password. Add yours again after signing in. A stolen device alone needs neither command
while you know your password ([Passkeys](#passkeys)).

Both are in the Activity Log. There is no reset by email: an installation has no mail server it can
count on.

## When a copy of the server's secrets got lost

A new password does not help when somebody has a copy of `/opt/servera/.env`, or an administrator with
a shell on the server leaves. One command gives the installation new secrets and signs everyone out:
[replacing the installation's secrets](disaster-recovery.md#replacing-the-secrets-of-the-installation).

## Tests

```bash
scripts/two-step-test.sh   # setup, sign-in with codes and recovery codes, replay, tokens,
                           # password change, sessions, and both server commands
node scripts/passkey-test.mjs   # passkeys through the real pages, with a hidden Chrome and a virtual
                                # authenticator (after `npm run build` in web/)
```
