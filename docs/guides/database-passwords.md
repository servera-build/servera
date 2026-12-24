# Database passwords

Servera can replace the password of a database created from its templates (PostgreSQL, MySQL,
Redis/Valkey, MongoDB) without manual steps, the equivalent of Railway's *reset database password*.

- **Dashboard:** database → Settings → Password → **Reset…**
- **MCP:** `reset-database-password`, then `get-database-password-rotation-progress`.
- **API / CLI:** `servera api POST "/services/<id>/database/reset-password?environment=<env>"` and
  `GET …/database/password-rotation`.

It needs the project admin role and a running database. Each rotation is in the Activity Log.

## What happens

1. A new 32-character random password is set **inside the running database** (Postgres:
   `ALTER USER` over the container's local socket; MySQL: `ALTER USER` for `root@%` and
   `root@localhost`; Valkey: `CONFIG SET requirepass`; MongoDB: `changeUserPassword`). The password
   is sent on standard input, never on a command line. If this fails, nothing else changes.
2. The password variable (`POSTGRES_PASSWORD`, `MYSQL_ROOT_PASSWORD`, `REDIS_PASSWORD`,
   `MONGO_INITDB_ROOT_PASSWORD`) gets the new value, and every variable of the environment that
   contains the old password **literally** (for example a hand-written connection string) is updated
   too. References such as `${{Postgres.DATABASE_URL}}` follow automatically. If saving fails, the
   old password is put back in the database.
3. The database is redeployed (its container environment carries the password, which backups and
   `servera connect` use), and so is every service whose variables reference the database or
   contained the old password, each with its current code.

A backup from before the change can still be restored: the database keeps its new password.

## Impact

Connections opened before the change keep working. New connections from a dependent service use the
old password until that service's redeploy finishes, usually well under a minute; plan rotations
outside peak traffic if that matters. Clients outside Servera (through a [TCP proxy](tcp-proxy.md),
local tools) must read the new password from the variables.

Progress (steps, updated variables, redeployed services) is kept in the control plane's memory for
the latest rotation of each database.
