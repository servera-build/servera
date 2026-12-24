# 0124. A project saved as a template

- **Status:** Accepted
- **Date:** 2026-12-24
- **Relates to:** [0030 Stacks](0030-stacks.md), [0040 Templates are Compose files](0040-templates-as-compose-files.md),
  [0014 servera.ts](0014-servera-ts.md), [0051 Sealed variables](0051-sealed-variables.md)

## Context

Who makes the same kind of project again and again (an app, a worker, Postgres, Redis, a few shared
variables) makes its services, settings and references by hand each time. `servera config pull` and
`config apply` come close, but they are only in the CLI, leave the values of variables out, and say
nothing of which of them the next project needs anew. The built-in templates come with the release.

## Decision

**Save as Template…** in a project's settings saves one environment as a template of the workspace. It
stands under **+ → Template** before the built-in ones.

1. **A template is a snapshot in the control plane's database**, encrypted whole: the services with
   their settings, the paths of their volumes, whether they had a domain, and their variables. Changing
   the project later does not change it, and it changes no project made from it.
2. **Secrets are never saved.** For each value the person decides: keep it, generate a new one, or ask
   for it when the template is used. A secret cannot be kept, and the server refuses to. A value is one
   when its variable is sealed or named like one, when it is a connection string with a password in it,
   when it is the password of a database of the project, or when another secret is written out in it
   (one of at least 12 characters, with letters and digits, or 16: a shorter one could be any word).
   Such a value is named and never shown.
   - A new secret has the form of the last one (hex, base64 or letters, and as long), for apps insist
     on it. Only the form is saved.
   - Variables that hold the same secret share one, so that an app and its worker still agree.
   - A sealed variable is sealed in the copy as well.
   - What an app makes up for itself (`JWT_SECRET`, `SESSION_KEY`) and database passwords are generated
     unless something else is chosen; a key from elsewhere (`STRIPE_API_KEY`) is asked for.
3. **A copy leads to itself.** References stay references, and lead to the new services under the names
   those got. What was written out is turned into references when it is saved: the project's own domains,
   also in the requests of cron jobs, and the passwords of its databases. A private name that is written
   out (`http://api:3000`, `DB_HOST=db`), in a variable, a request or a command, is written anew when that
   service is called otherwise. What a project from Railway names by `RAILWAY_*` and `.railway.internal`
   ([ADR 0068](0068-railway-names-for-imports-only.md)) gets the names every project has.
4. **What belongs to one project stays with it**: data, custom domains, TCP proxies, the choice of a
   server, standbys. A service that had a domain gets a generated one, behind sign-in if it was; one
   that had none stays inside the project.
5. **It is the workspace's.** Admins save and delete, since they decide which values everyone gets.
   Members use. A token limited to projects or a role does neither. An agent's token that asks first asks before it deletes one ([ADR 0108](0108-ask-first.md)).
6. **All services or none are made**, with their variables, in one transaction. Then they get their
   domains and are deployed. An uploaded app has no source that could be saved: it waits for an upload. A
   shared variable that the project has already keeps its value, since its own services read it.

## Alternatives considered

- **A Compose file, as the built-in templates are:** Compose has no word for functions, cron jobs,
  repositories with their branches and watch paths, backups or scaling. A template that loses half of a
  project in silence is worse than none.
- **`servera.json` as the stored form:** it names variables but not where their values come from, and what
  it holds is a contract with people's files. The stored form can change with a migration.
- **Trusting the person to spot the secrets:** one that is missed goes to every project from then on.
- **Templates of the whole installation:** they would show one workspace's values to the others.

## Consequences

- Settings are saved as they are. A secret written into a start command or a request's header, where a
  variable belongs, goes into the template. Whoever can use the template could read it in the project too.
- A secret in a variable whose name and value do not tell is offered to be kept, and shown to the admin
  who saves it.
- The CLI and the MCP server save, list, add and delete them too. Of two templates with one name, a
  built-in one goes first there, so that a script does not change its meaning when somebody saves one.
