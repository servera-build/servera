# Logs

**Logs** in a project shows every service of the selected environment in one stream; **Logs** in a
service shows that one. Lines are kept centrally (ADR 0020): they outlive redeploys and are
searchable over the whole retention period, 7 days by default (`SERVERA_LOG_RETENTION=720h` keeps
30). The same store feeds the lines someone put on [Health](observability.md), `servera logs`
([full screen](cli.md#full-screen) with `-i`) and the MCP `get-logs` tool.

A service with a domain also has its **Requests** here: see [HTTP logs](http-logs.md).

## Reading

- **The newest line is the last one**, and new ones follow by themselves. Scroll up and the list
  stays where you read, with older lines coming as you go; **Newest** brings you back.
- **A line** says the time, in a project the service, and the message; the fields of structured
  (JSON) lines follow as `name=value`. A red bar marks an error and what belongs to it.
- **Press a line** for all of it beside the list: its fields, its level, the deployment and replica
  that wrote it, and the lines its service wrote just before and after. A stack trace, or anything
  else a program wrote over several lines at once, opens as one. Pressing a field finds the lines
  that say the same, or leaves them out. ↑ and ↓ go from line to line, Escape closes. ⋯ copies a link
  to the line, or the line as JSON.
- **The bars** above show how much was written when, errors in red. Press one to go into it, or drag
  over some.
- **⋯** has the rest: **Download…**, **Wrap Lines**, and what a line shows besides its message
  (**Service**, **Replica** where something runs more than once, **Fields**). A service's logs lead
  to the same place in all of them with **Show All Services**.

## Range

Logs begin with the last hour. Where little is written they look further back by themselves, up to
30 days, and the control says how far. Choose the last hour, 6 hours, 24 hours or 7 days there, or
**Custom…** for two days and times in your time zone; ✕ leaves the range again.

## Search

Press `/` to get to the search; it runs as you type. Typing `@` suggests what can be asked for: the
tags below, the fields seen in recent structured lines, and their values.

| Query | Finds |
|---|---|
| `timeout` | lines whose message contains "timeout" (case-insensitive) |
| `"connection reset"` | a phrase |
| `@service:api` | one service, by name |
| `@level:error` | a level: `debug`, `info`, `warn`, `error` |
| `@deployment:3f2a` | a deployment, by id or its beginning |
| `@replica:api-1` | a replica (container), by name or its beginning |
| `@stream:stderr` | where it was written: `stdout` or `stderr` |
| `@route:/api/*` | a field of structured lines; `*` is a wildcard |
| `@userId:` | lines that have the field at all |
| `-@level:info` / `-healthcheck` | not |
| `a b` or `a AND b` | both |
| `a OR b` | either; AND binds tighter |

## Levels

A line's level is the one it gives itself. A structured line has it in its `level`, `severity`,
`lvl` or `levelname` field (pino's numbers and MongoDB's letters too). A plain line has it where
its logger wrote it: `ERROR`, `[error]`, `level=error`, `error:`, or **Error** as its first word;
the name of a failure at the head of a message (`TypeError: …`, `panic:`, `Traceback`) counts too.
A line that names no level is **info**.

The stream says nothing about it: PostgreSQL, MySQL, nginx and many others write their whole log to
stderr. The word alone is not enough either: `GET /error 200` and `Error handler registered` are no
errors.

## Download

**Download…** in ⋯ saves every line of the search and range, the newest 50,000 of them at most, as
plain text, JSON (one object per line) or CSV, or copies them.

## API

```
GET /api/v1/projects/{id}/logs?environment=&q=&from=15m&until=&limit=200&before=<cursor>&after=<cursor>
GET /api/v1/projects/{id}/logs/histogram?environment=&q=&from=&until=&steps=60
GET /api/v1/projects/{id}/logs/attributes?environment=
GET /api/v1/projects/{id}/logs/{logId}/context?environment=&n=50
GET /api/v1/services/{id}/logs?environment=&tail=200[&follow=false]
```

`?services=id,id` narrows any of the project queries to some services. The service endpoint
answers with the last `tail` lines and then, unless `follow=false`, streams new ones as
server-sent `logs` events.

`from` and `until` take RFC 3339 times or durations back from now (`15m`, `24h`). Lines come
oldest first; `before` pages to older lines, `after` returns newer ones (live tail). Cursors come
back as `oldest` and `newest`.
