# 0043. Workspace members and invitations

- **Status:** Accepted
- **Date:** 2026-12-11

## Context

Workspaces now group projects and decide who sees them ([ADR 0042](0042-workspaces.md)), and every
permission check already reads a member's role (owner, admin, member, viewer). But an installation
has one user, the one setup made: there is no way to bring anyone else in. A team, an agency with a
client, or a friend helping with a side project all need the same thing: someone gets access to one
workspace, with a role, without getting the installation.

Nothing of this may reach someone who works alone: no prompt, no step, no setting to answer.

## Decision

1. **An invitation is for an email address and a role in one workspace.** An owner or admin of the
   workspace makes it; an admin cannot invite an owner. It lasts 7 days, can be revoked, and is used
   once.
2. **The invitation is a link.** Making one returns a link with a secret (32 random bytes; only its
   SHA-256 is stored) for the inviter to send however they like. When the installation has SMTP set
   up (Settings → Notifications), Servera also emails it; without SMTP nothing is sent and nothing
   asks for it.
3. **Opening the link.**
   - Nobody has an account with that address: the page asks for a name and a password, creates the
     account (not an administrator) and signs it in, already a member.
   - Someone has: they sign in (two-step sign-in included), and the workspace is added.
   The address is the invitation's, so a forwarded link makes an account for the invited address,
   never another. The emailed link has a secret of its own and proves the address; the inviter's link does
   not, since they have it too (2026-12-24). There is still no open sign-up: an account comes from setup or an invitation.
4. **Members.** Workspace settings list its members and pending invitations. An owner or admin
   changes roles and removes members; only an owner grants or takes the owner role; a workspace
   always keeps an owner. Anyone can leave a workspace except its last owner. A removed member's API
   tokens lose that workspace with the membership.
5. **Every user has their own account settings** (password, two-step sign-in, sessions, API
   tokens), so Settings opens for everyone; the installation's panes stay the administrator's.

Not in this decision: making another user the installation's administrator, listing or deleting
accounts installation-wide, and single sign-on, which will create accounts and memberships the same
way an accepted invitation does.

## Alternatives considered

- **Open sign-up with approval.** It puts a sign-up page on every installation, which a self-hosted
  dashboard on the internet should not have by default.
- **Only email.** Most installations have no SMTP set up; a link works everywhere, and email is
  added where it can be.
- **Accept an invitation with any signed-in account.** A forwarded link would then give access to
  whoever holds it; tying it to the address keeps the inviter's choice.

## Consequences

- A migration adds `workspace_invites`.
- New API: members (list, change role, remove, leave) and invitations (create, revoke), and the
  public `GET /api/v1/invites/{token}` and `POST /api/v1/invites/{token}/accept`.
- The dashboard gets an invitation page (`/invite/{token}`) and a Members tab in workspace settings.
