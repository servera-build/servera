# Is everything fine?

Servera answers that question in one place. A dot and a few words stand at the end of the bar on every
page, in the dashboard and the apps:

| It says | It means |
|---|---|
| **All fine** | Nothing is broken, nothing waits for you, and all of it was checked in the last minutes |
| **2 need you** | Two things are broken or will break without you |
| **Cannot check** | Servera cannot say. It does not answer itself, a server does not, or a check is too old |

Open it and you see the list. When it is empty you see what was checked instead: services, addresses,
backups and disks.

While Servera itself does not answer, the page you have open stays readable but claims nothing: its dots
turn grey, and a service says when Servera last answered. It catches up by itself once it is back.

## The list

Every row is one thing that is true now: what it is, since when, and why. Choose it to get to where it
is fixed. When it is fixed, the row leaves by itself. There is nothing to mark as read.
One cause is one row: while a server does not answer, the services, backups and test restores on it
are not listed one by one.

What is broken comes first, then what waits for you. In a project, its own rows come before the others.

| Dot | Examples |
|---|---|
| Red: broken now | An agent [waits for your yes](ask-first.md). A service is down. A server does not answer. An address does not open. One request in ten fails. [Tables disappeared](lost-tables.md) from a database |
| Amber: waits for you | A disk that will be full within days. A backup that failed. A variable that points at nothing. A Postgres database that has not said for half an hour which tables it has. A pull request from a fork that runs only when you run it |

While nothing needs you there may be **one suggestion** under what was checked: an update of Servera
or of an extension is ready, a database has a newer image, your account has neither two-step sign-in nor a passkey.
Suggestions are not counted, and never stand beside trouble.

An update also puts a small dot on **Settings**, and there on **Updates** or **Extensions**, whatever else the list says.

**Not Now** hides a row for 30 days, only for you. What is broken, or stops a project from working,
cannot be put aside and does not have it. For an update, it takes the dot in Settings away too. That a disk fills up soon is a forecast and can be hidden; that it
is almost full is measured, and shows all the same.

**Extensions** that may notify you add up to three lines of their own, in their own words; the extension's
name stands with each. Administrators see them. An installed extension that has not called Servera for ten
minutes, although it should be running, is a line too. So is one whose app is down or did not deploy.

You see what concerns you: the projects you can open and, if you are an administrator, the servers and
the installation.

## What is watched

| | How often |
|---|---|
| Services, servers, disks, memory, RAID and disk health | as it happens, at most 30 seconds later |
| The storage your buckets are in | every minute: one minute without an answer |
| Requests that fail (5xx), per service | every 30 seconds: ten or more, and a tenth of all, in the last 10 minutes |
| Your domains: the DNS record, the certificate and a connection | every 10 minutes |
| Backups: each schedule, the copy elsewhere, the buckets, the weekly test restore | when they run |
| Tables of Postgres databases that disappear or are emptied | every minute, and it takes two looks |
| Disk space | a forecast from the last days, shown when a disk fills up within 14 days: after three days of measurements, while it still fills up, at the slower pace of the week and the last day |
| Alerts you set, cron jobs, webhooks and channels that do not deliver | as it happens |
| Variables, image updates and old database versions | when a project changes, and every 10 minutes |

Pull-request previews are left out: a preview that crashed is not your installation being down.

Servera checks itself from the inside. If the line to your server is cut, it cannot tell you; the
dashboard and the apps say **Cannot reach** then. To be woken when nobody is looking, add a
[notification channel](alerts.md).

## From a terminal, a script or an agent

```bash
servera status          # this project's services, then the list
servera open 2          # opens where the second row is fixed
servera status --json   # the same for a script: services and needs
```

Agents get it from the `get-status` tool ([MCP](mcp.md)). The API answers `GET /api/v1/needs`; the change
stream says `needs` when it changed. `POST /api/v1/needs/snooze` is Not Now.

Why it works this way: [ADR 0101](../adr/0101-one-state-one-list.md).
