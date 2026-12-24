# People and workspaces

A workspace holds projects and the people who work on them. An installation starts with one,
**Personal**, and someone who works alone never needs another or anyone in it: nothing asks. Make
more to keep things apart (work, side projects, experiments), and invite people to a workspace to
work on it together, one per team or client ([ADR 0042](../adr/0042-workspaces.md),
[ADR 0043](../adr/0043-workspace-members-and-invitations.md)).

## Switching, making, renaming

While you are alone in your only workspace, nothing names it. Once someone else is in it, its name stands
in the bar. With a second workspace or an invitation the name is a menu:

- **Join …**, when someone invited you to theirs;
- the workspaces you are in; pick one to switch to it. Inside a project they are in the menu of your
  account;
- **New Workspace…** (the installation's administrator) makes one, which you own, and switches to it;
  tick the GitHub accounts its members may deploy from. With one workspace it is in Search (⌘K) and in
  the ⋯ menu of the workspace in Settings → People.

Who is in it, its name and its logo are in **Settings → People**.

An empty workspace you own can be deleted in Settings → People; your last one stays.

A workspace can have a **logo**, shown next to its name in the bar and the menu; without one, the
name stands alone. Any image the browser can open works: it is cropped to its center and kept as a
256×256 PNG. The API takes a square PNG or JPEG of at most 256 KiB (`PUT
/api/v1/workspaces/{id}/logo`), never SVG, which can carry script.

A **project** can have an icon the same way: Project → Settings → General → **Icon**, for its
admins and owners (`PUT /api/v1/projects/{id}/logo`). It is shown next to the project's name
everywhere: on Projects, in the bar and in search. Without one, the name stands alone.

The dashboard remembers the workspace you chose, per browser. The projects page lists its projects,
and a new project, a Compose import or an import from Railway goes into it. Opening a project, from
search or a link, switches to the project's workspace. Search (⌘K) and the status in the bar cover
every workspace.

## Members and invitations

**Settings → People** lists who is in the current workspace and with which role:

| Role | Can |
| --- | --- |
| Viewer | See projects, deployments, logs and metrics; not variables, which hold secrets. |
| Member | Also read and change variables, deploy, and add services and domains. |
| Admin | Also invite people, change roles (not owners'), change project settings and add environments. |
| Owner | Everything: owners, deleting projects, and deleting the workspace. |

To invite someone, an owner or admin chooses **Invite People** and enters their email address and a
role. With an email server (Settings → Notifications), Servera emails the invitation; otherwise it is a
link, shown to copy and send however you like. It works for 7 days, once, and only for that address:

- with no account for the address, the link asks for a name and a password, and the new account
  (which does not administer the installation) is signed in, already in the workspace;
- with one, it asks to sign in, and the workspace is added to that account.

An installation that only runs [on your own computer](your-own-computer.md) has to be published first:
the link would open nowhere else.

The link is not the only way in for someone whose address is proven, by the link in an invitation's
email or by an [identity provider](sign-in.md): their open invitations wait at the top of the workspace menu (a dot on the workspace's name says so), with **Join** and a
decline button, and signing in through an identity provider joins them on its own
([sign-in](sign-in.md)). Without an email server or a provider, send them the link of each. A declined invitation leaves the workspace's pending ones, like a withdrawn
one.

An invitation that waits is in the same list. Its ⋯ menu says when it ends, and has **New Link** (the
one before stops working) and **Withdraw**. **Not mailed** beside it says that the email server did not take
the message: New Link gives you the link to send yourself. A person's ⋯ menu is where owners and admins change their
role and remove them; only an owner makes or unmakes an owner, and a workspace always keeps one. In
your own you find **Leave Workspace…**. There is no open sign-up: an account comes from setup, an
invitation or an [identity provider](sign-in.md).

Everyone has their own **Settings → You** ([your account](account-security.md)), with **Agents and
Tokens**, which reach the workspaces they are in, with their role there.

## Moving a project

Project → Settings → General → **Workspace**, shown once you have another workspace you own or
administer. Nothing the project runs changes: its services, domains, volumes, deployments and its
address in the dashboard stay as they are. Only who can see and change it does. What the Activity Log
says of it stays with the workspace it happened in.

## GitHub

The GitHub App, `SERVERA_GITHUB_TOKEN` and the GitLab, Gitea and Forgejo servers connected in
Settings → Sources ([guide](git-servers.md)) are the installation's. Each workspace uses the accounts
and servers the administrator gave it, with **Workspaces…** in the account's ⋯ menu there or when
creating the workspace: its members list, build, preview and auto-deploy the private
repositories of those accounts, and no others. Public repositories work in every workspace.

## What stays shared

Servers, and the installation's settings (updates, backup destinations, GitHub, Cloudflare,
notifications), belong to the installation, not to a workspace. They are managed by the
installation's **administrator**: the person who set Servera up. Owning a workspace does not make
anyone the administrator.

Project slugs are unique across the installation, as generated domains are made of them: a second
project called `api`, in any workspace, gets the slug `api-2`. Names under the installation's own
domain are generated; only the administrator picks one by hand.

Only the administrator sees the Servers page. Everyone else sees a server's name and state where
they pick one (moving a service), and cannot move a service onto a server taken out of placement.

## From the CLI and agents

`servera up --new --workspace "Side projects"` creates a project in a workspace, links the directory
and deploys it, and the MCP server's `list-workspaces` tool lists yours. The API: `POST /api/v1/workspaces`,
`PATCH /api/v1/workspaces/{id}`, `DELETE /api/v1/workspaces/{id}`,
`POST /api/v1/projects/{id}/move` with `{"workspaceId": "…"}`, and for members
`GET /api/v1/workspaces/{id}/members`, `POST /api/v1/workspaces/{id}/invites` with
`{"email": "…", "role": "member"}` (its answer holds the link's secret, once),
`PATCH`/`DELETE /api/v1/workspaces/{id}/members/{userId}` and
`DELETE /api/v1/workspaces/{id}/invites/{inviteId}`.

## Activity Log

**Settings → People → Activity Log** lists every change made in the workspace, newest first: who did
what, to which service or setting, in which project, and when
([ADR 0054](../adr/0054-audit-log.md)). Owners and admins see it. What an agent or a script did
stands under the name of its [token](api-tokens.md), and what [waited for a yes](ask-first.md) is there
with its answer. **Filter** narrows it by person and by kind
(services, deployments, variables, domains, databases…); an entry opens to what it recorded: names
and settings, never secret values. For the installation's administrator, its own entries are in the
same list: sign-ins, servers, settings and upgrades.

Through the API: `GET /api/v1/workspaces/{id}/audit-log`, 50 entries a page, `before` for the next
page, and `category` (several with commas), `actor` and `installation=true` to filter.

