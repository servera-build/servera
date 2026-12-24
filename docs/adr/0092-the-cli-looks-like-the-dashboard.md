# 0092. The CLI looks like the dashboard

- **Status:** Accepted
- **Date:** 2026-12-21
- **Refines:** [0012 CLI and MCP](0012-cli-and-mcp.md)

## Context

The CLI printed what a script would read, also to people: tables lined up with `tabwriter`, which
counts colour codes as width, so a coloured header pushed every row out of line; a choice was a
numbered list to type a number into; `servera up` streamed the whole build log; `servera logs` was
the bare line, all of stderr in red, one service at a time; `status` did not say which server a
service runs on, which matters now that a Mac can be one (ADR 0088). Nothing looked like the
dashboard.

TUI kits were weighed. tui-sdk.dev is TypeScript and needs Node: it cannot live in a Go program.
Charm's libraries (Lip Gloss, Huh, Bubbles, Bubble Tea, MIT) are Go, widely used, and draw in
place without taking the terminal over.

## Decision

1. **Charm v2** (`charm.land/lipgloss/v2`, `huh/v2`, `bubbles/v2`, `bubbletea/v2`) draws the
   screens, in a small package `internal/cli/tui`: the dashboard's tokens for a light and a dark
   terminal (asked of the terminal once; `SERVERA_THEME=light|dark` overrides), its words for
   states, a dot and a word and never colour alone.
2. **For people only.** A command draws its screen when stdout is a terminal (and `TERM` is not
   `dumb`); piped, with `--json`, `--ci`, or from the MCP server it prints the plain text it always
   did, so scripts are not broken. Colours go through Lip Gloss's writer, which shows what the
   terminal can (true colour, 256, 16) and none under `NO_COLOR`. Commands, flags and their
   meaning do not change (Railway parity, ADR 0012).
3. **What changes in a terminal:**
   - every table: aligned by what shows, a hairline under the header;
   - `list`, `node list` (how each server is reached, its size) and `status` (a SERVER column when
     there is more than one; in plain output too);
   - choices (`link`, environment, database, a move's target): arrow keys, `/` to filter, the
     answer left on screen;
   - `up`: its steps redrawn in place (packed, uploaded, built, started) with how long each took,
     the build's last lines in a quiet box, the whole of them when it fails, then where it is live;
   - `service move` (new; the dashboard's and MCP's move): its steps and the copy's progress;
   - `logs`: a time column (with the day when the lines go back further), the service column when
     several stream together (`servera logs` in a project with several services now shows all of
     them instead of refusing), a level read from the line itself (JSON, Postgres, Redis, `[warn]`,
     `Error:`, errno names), JSON lines as message and fields, stack frames under their message;
     `--http` in aligned columns;
   - `login`, `version`, `upgrade`, `redeploy` and the update notice.
4. **`servera logs -i`**, a full-screen viewer like the dashboard's log page (filter, pause, jump to
   errors, a line's context), on Bubble Tea and the project log endpoints that exist. It leaves the
   mouse to the terminal, so text can still be selected there.

## Alternatives considered

- **Charm v1.** Its modules are deprecated in favour of v2; starting there means a migration soon.
- **Writing it by hand.** Width that ignores colour codes, a filterable list and in-place redraws
  are what the kit is for.
- **A full-screen app for everything.** It takes the terminal and its scrollback away; most
  commands are one look.

## Consequences

- The CLI grows by about 3 MB (24.4 to 27.2 MB stripped), mostly Bubble Tea v2, which Huh draws with.
- Every new command that prints for people uses `internal/cli/tui` and keeps a plain path.
- A terminal that answers neither the background query nor its fallback waits up to two seconds
  once; `SERVERA_THEME` skips the question.
