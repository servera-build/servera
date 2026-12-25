# Extensions

An extension is an app that adds something to Servera: it shows a page of its own, and does what you let it
do. It runs in a container on your installation, like any other app
([ADR 0129](../adr/0129-extensions.md)). They are in **Settings → Extensions**, and only administrators see them.

Four are on Servera's own list. [Errors](https://github.com/servera-build/extension-errors) finds the errors in your logs that are
new since the last deploy, [Tripwire](https://github.com/servera-build/extension-tripwire) puts a fake key into your
services and tells you when a thief tries it,
[Neighbours](https://github.com/servera-build/extension-neighbours) lets two Serveras watch each other, and
[Temporary Build Servers](https://github.com/servera-build/extension-temporary-build-servers) rents a server while
something builds.

Extensions are a beta. [Write one](#write-one) is for authors.

## Install one

The ones whose code Servera has read are listed under **Reviewed by Servera**. Any other is installed with
**Install from an Address…**: the address of its Compose file. On GitHub that is the page of the file, in a
branch, a tag or a commit. With a branch you are offered its newer versions; a commit never changes.

Before anything is installed you see what it asks for:

- **Whether it was reviewed.** A blue seal says that Servera has read the code of exactly this version. An
  amber sign says that nobody at Servera has: install it only if you trust who made it. Point at either, or
  tap it, for what it means.
- **What it can do.** Everything that is not on this list is refused by Servera, whatever the extension tries.
- **Which projects it may see.** None is chosen for you.
- **What it runs**: a command or a user of its own that its file gives an image, and the variables that the file
  sets to a value of its own. Either can make a known image do something else.
- **Its settings**, such as a key of another service.
- **How many build servers it may add**, at a time and in an hour, when it adds any. You pay the provider for them, and
  Servera adds no more than you say.

Servera cannot limit what an extension does on the internet. What you let it see, it can send elsewhere.

If the extension changes between your reading and your pressing Install, nothing is installed: you see the
new list and decide again.

## Use it

An amber sign in the list marks one that nobody has reviewed.

Its page opens from the list, from Search by its name, and from **Needs You** when it has something to say.
Servera draws the page; the extension only says what is on it. Whose page it is stands on every page and in
every dialog.

A button works where you press it. When that takes longer, **Still working on it** appears, and you can
leave: it goes on, and a message says how it ended. When the extension has not been heard from for two
minutes its page shows the last it sent, with the time, and its buttons are off. After ten, **Needs You** says so.

Variables that an extension added to a service stand in the service's **Variables** under the extension's
name. Only the extension changes them.

## Change, update, remove

⋯ on its page has:

| | |
|---|---|
| **Settings…** | Its projects and settings, and how many build servers it may add. A secret is not shown again; leave it empty to keep it. Where it has several to choose from, **Add** and **Remove** them here |
| **Logs**, **Deployments** | Those of its container |
| **Go Back…** | To the version before the last update, with what you had filled in for it. Its data stays as it is now, and the newer version is offered again |
| **Remove…** | It takes back what it made first, then it goes. For a week it can be put back from [Recently Deleted](deleted.md), with its data |

**Update…** stands beside it once there is a newer version; Servera looks every six hours. A dot on **Settings** and
**Extensions** and a line behind **All fine** say so ([Is everything fine?](needs.md)). It shows what is different before
anything runs.

If it does not finish leaving, its page lists what is still there. **Remove Anyway…** removes it at once, and
what it made elsewhere stays there until you take it away. A build server that is still there costs money until you
delete it at its provider.

Its volume is [backed up](volumes.md#backups) every day, like any app's. A project that moves to another
workspace stays with the extensions that have it.

## Write one

An extension is a program in a container that calls Servera; Servera never calls it. It needs no public address
and no library, and any language will do. [`examples/extension`](../../examples/extension) is a whole one in 70
lines: it shows which services are down. Errors, Tripwire and Neighbours are larger ones, in Go. Everything it can call
and say, with every limit, is in [the contract](../architecture/extensions.md).

**While this is a beta the contract may still change.** What does is in the
[changelog](../../CHANGELOG.md).

### The file

A Compose file with one service and an `x-servera.extension`:

```yaml
x-servera:
  name: Night Lamp
  extension:
    contract: 1
    level: 1
    version: 0.1.0
    about: Shows which of your services are down, and says so.
    permissions: [services, needs]
    labels: { LAMP_NAME: Name of the lamp }

services:
  lamp:
    image: ghcr.io/someone/night-lamp:0.1.0
    environment:
      LAMP_NAME: ${LAMP_NAME:-Night lamp}
```

- **Permissions** are `services`, `logs`, `needs`, `own-variables` and `build-servers`. Ask for what you use: each is a line that a
  person reads before installing. With `build-servers` an extension
  [adds a server when a build waits](../architecture/extensions.md#what-an-extension-calls).
- **Settings** are the file's `${VARIABLES}`. One without a default has to be filled in, and one whose name says
  so, such as `LAMP_TOKEN`, is a secret. A form of a page never asks for a secret.
- **Where a person chooses what to use**, such as one of several providers, put the settings of each into
  `x-servera.extension.groups`, as in `groups: { Hetzner: [HETZNER_TOKEN] }`. Each is a line **Add Hetzner** then, and
  only what was added is asked for. Write such a setting `${HETZNER_TOKEN:-}`.
- **A variable with a value of its own**, such as `MODE: quiet`, is named on the install page, and in an update
  that changes it.
- **Data** goes into one volume. Give the folder to the image's user in the Dockerfile
  (`RUN mkdir /data && chown node /data`): a new volume takes that over, and a program that is not root can write.

### The program

It has `SERVERA_EXTENSION_URL` and `SERVERA_EXTENSION_TOKEN`, and does one thing in a loop:

1. **`POST /next`** with the cursor of the last answer, and `wait: 50`. It answers at once when something is new. Any
   call is a sign of life: two minutes without one, and the buttons of its pages are off.
2. **When `changed` names something, look at it anew** and send what follows from it. An event says only that; the
   list is the truth. The first answer names everything, and so does the one after an error, when you ask with
   an empty cursor.
3. **Do what was pressed**, once, and end it with `POST /presses/{id}`: `done` or `failed`, words for the person, and the
   pages as they are now. It has ten minutes.
4. **When `leaving` is true**, take back what you made, here and elsewhere, and call `POST /left`.

A 429 or 503 says in `Retry-After` when to come again. During an update the old and the new version run beside each other for
a moment, on the same volume, and only the new one is told anything. **Go Back** runs an old version on the data
of a newer one: let it read that.

### A page

`PUT /pages/home` is the first one. A page is data: what it means, not how it looks.

```json
{
  "state": { "is": "broken", "text": "1 down" },
  "main": "switch",
  "blocks": [
    { "id": "down", "kind": "rows", "title": "Down", "empty": "None", "rows": [
      { "id": "web", "title": { "service": "0198c1d2-7a10-7c3e-9b1f-2f6f0f3f1a01" }, "state": "broken",
        "value": { "time": "2026-12-25T13:40:00Z" }, "opens": { "service": "0198c1d2-7a10-7c3e-9b1f-2f6f0f3f1a01" } }
    ] }
  ],
  "actions": { "switch": { "label": "Turn Lamp Off" } }
}
```

[The contract](../architecture/extensions.md#a-page) has every block and field. A page that breaks a rule is refused
with 422, and `path` says where: `blocks[0].rows[2]`. An empty list says its `empty`, or `Nothing here`; with a
button to add something and no `empty` it says nothing.

### Try it

It runs on your computer against your own Servera. Sign in to the dashboard as an administrator, and ask for a token in the
browser's console. The id of a project is in its address:

```js
await (await fetch('/api/v1/extensions/development', {
  method: 'POST', headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ compose: `<the Compose file>`, projects: ['<id of a project>'] }),
})).json()
```

```bash
export SERVERA_EXTENSION_URL=<url> SERVERA_EXTENSION_TOKEN=<token>
node main.mjs
```

It is in Settings → Extensions then, as *In development*. The token works for 30 days. Ask again after a change of the
file: that replaces the installation and its token. Settings are not filled in here: set them as variables
yourself.

### Publish it

1. Push the image for `linux/amd64` and `linux/arm64` to a registry that everybody can read from.
2. Put the Compose file at an `https://` address, on GitHub or elsewhere, and give people that address. It is read
   without signing in.
3. A new version is a new file at the same address, so give the address in a branch. Raise `version` and
   the image's tag: what runs is the image's digest at the time somebody agreed. Installations find it within six
   hours, and a person sees what is different before it runs.

The ones that Servera has read come with Servera, each at one commit. There is no way yet to ask for that.
