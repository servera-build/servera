# Architecture Decision Records

Every decision that is expensive to reverse gets a short record here: the context, the
decision, the alternatives and the consequences. Accepted records are not rewritten; a later
record supersedes an earlier one.

| # | Title | Status |
|---|---|---|
| [0001](0001-hosting-provider.md) | Hosting provider for the first production node | Accepted |
| [0002](0002-operating-system.md) | Host operating system | Accepted |
| [0003](0003-language-and-stack.md) | Language and stack | Accepted |
| [0004](0004-orchestration.md) | Orchestration: our own node agent on Docker Engine | Accepted |
| [0005](0005-edge-proxy.md) | Edge proxy and TLS: Caddy driven by the agent | Accepted |
| [0006](0006-builds.md) | Builds: BuildKit with Railpack or Dockerfile | Accepted |
| [0007](0007-data-durability.md) | Data durability | Accepted (staged rollout) |
| [0008](0008-control-plane-state.md) | Control-plane state in PostgreSQL | Accepted |
| [0009](0009-networking.md) | Private networking | Accepted (refined by 0011) |
| [0010](0010-license.md) | License: Apache-2.0 | Accepted |
| [0011](0011-multi-node.md) | Multi-node: WireGuard mesh, routed subnets, proxies | Accepted |
| [0012](0012-cli-and-mcp.md) | CLI and MCP server mirror Railway's | Accepted |
| [0013](0013-config-as-code.md) | Config as code: servera.json and railway.json | Accepted (amended by 0014) |
| [0014](0014-servera-ts.md) | servera.ts: typed configuration compiled to servera.json | Accepted |
| [0015](0015-releases-and-upgrades.md) | Release images and safe upgrades | Accepted |
| [0016](0016-build-isolation.md) | Build isolation | Accepted |
| [0017](0017-object-storage.md) | Object storage: S3-compatible buckets on Garage | Accepted |
| [0018](0018-deployment-variable-snapshots.md) | Deployments keep an encrypted copy of their variables | Accepted |
| [0019](0019-services-per-environment.md) | A service may exist in some environments only | Accepted |
| [0020](0020-central-log-store.md) | A central store for runtime logs | Accepted |
| [0021](0021-upgrade-compatibility.md) | Upgrade compatibility rules | Accepted |
| [0022](0022-one-click-upgrades.md) | One-click upgrades from the dashboard | Accepted (amended) |
| [0023](0023-cloudflare-dns.md) | Setting up custom domains through Cloudflare's API | Accepted |
| [0024](0024-brand-mark.md) | The brand mark | Accepted |
| [0025](0025-moving-from-railway.md) | Moving from Railway: a kept move, a guided cutover, Move Back | Accepted |
| [0026](0026-database-browser.md) | The database browser runs inside the database's container | Accepted |
| [0027](0027-database-images.md) | Servera's database images, declared extensions, stable collation and rebuilds | Accepted |
| [0028](0028-stable-service-addresses.md) | Every service has one stable private address | Accepted |
| [0029](0029-pinned-images-and-version-catalog.md) | Pinned images, image updates and the version catalog | Accepted |
| [0030](0030-stacks.md) | Stacks: ready-made projects of self-hosted apps | Accepted (amended by 0040) |
| [0031](0031-surviving-a-node-loss.md) | Surviving the loss of a node: image copies, spread replicas, automatic recovery | Accepted |
| [0032](0032-postgres-high-availability.md) | Highly available Postgres: a standby, and when failover may be automatic | Accepted |
| [0033](0033-automatic-takeover.md) | Automatic takeover of a Postgres database, decided by a majority | Accepted |
| [0034](0034-account-security.md) | Two-step sign-in, passwords, sessions and recovery | Accepted |
| [0035](0035-volume-backups.md) | Backups of app volumes | Accepted |
| [0036](0036-mysql-point-in-time-recovery.md) | Point-in-time recovery for MySQL and MariaDB | Accepted |
| [0037](0037-tls-for-tcp-proxies.md) | TLS for databases reached through a TCP proxy | Accepted |
| [0038](0038-docker-compose-import.md) | Importing a Docker Compose file | Accepted (amended by 0080, 0081, 0132) |
| [0039](0039-removing-deleted-volumes.md) | Removing the data of deleted volumes | Accepted, in part superseded by 0100 |
| [0040](0040-templates-as-compose-files.md) | Templates are Compose files | Accepted |
| [0041](0041-pull-request-previews.md) | Pull request previews | Accepted |
| [0042](0042-workspaces.md) | Workspaces | Accepted |
| [0043](0043-workspace-members-and-invitations.md) | Workspace members and invitations | Accepted |
| [0044](0044-gitlab-gitea-forgejo.md) | GitLab, Gitea and Forgejo | Accepted |
| [0045](0045-previews-and-ci-on-every-git-host.md) | Previews and Wait for CI on every Git host | Accepted |
| [0046](0046-openapi-from-declared-routes.md) | The OpenAPI document, built from declared routes | Accepted |
| [0047](0047-wal-archive-size-and-pitr-setting.md) | The WAL archive's size, and point-in-time recovery as a setting | Accepted |
| [0048](0048-static-builder.md) | A static builder | Accepted |
| [0049](0049-phones-and-tablets.md) | The dashboard on phones, unfolded phones and tablets | Accepted |
| [0050](0050-private-registries.md) | Private container registries | Accepted |
| [0051](0051-sealed-variables.md) | Sealed variables | Accepted |
| [0052](0052-liveness-checks.md) | Liveness checks | Accepted |
| [0053](0053-automatic-image-updates.md) | Automatic image updates in a window | Accepted |
| [0054](0054-audit-log.md) | Reading the audit log | Accepted |
| [0055](0055-cron-runs.md) | Cron run history | Accepted |
| [0056](0056-change-sets.md) | Change sets | Accepted |
| [0057](0057-environment-sync.md) | Environment sync | Accepted |
| [0058](0058-domains-behind-sign-in.md) | Domains behind sign-in | Accepted |
| [0059](0059-approving-pull-requests-from-forks.md) | Approving pull requests from forks | Accepted |
| [0060](0060-overlap-and-draining.md) | Overlap and draining | Accepted |
| [0061](0061-wildcard-domains.md) | Wildcard domains | Accepted |
| [0062](0062-connection-pooling.md) | Connection pooling | Accepted |
| [0063](0063-rate-limits-and-the-edge-image.md) | Rate limits and the edge image | Accepted |
| [0064](0064-github-deployments.md) | Deployments on GitHub | Accepted |
| [0065](0065-sign-in-with-an-identity-provider.md) | Sign in with an identity provider | Accepted |
| [0066](0066-sleeping-previews.md) | Sleeping previews | Accepted |
| [0067](0067-functions.md) | Functions | Accepted |
| [0068](0068-railway-names-for-imports-only.md) | Railway's names for imported projects only | Accepted |
| [0069](0069-update-notice-and-release-notes.md) | An update notice on Projects, and the running version's notes | Accepted |
| [0070](0070-one-click-upgrade-of-every-server.md) | One click upgrades every server, and the dashboard stays with it | Accepted |
| [0071](0071-control-plane-postgres-major-upgrades.md) | Control-plane PostgreSQL major upgrades | Accepted |
| [0072](0072-internal-security-review.md) | Internal security review before 1.0 | Accepted |
| [0073](0073-groups-scim-and-saml.md) | Groups, SCIM and SAML | Accepted |
| [0074](0074-github-organization.md) | The servera-build organization | Accepted |
| [0075](0075-iphone-app-and-push-relay.md) | The iPhone app and its push relay | Accepted |
| [0076](0076-previous-data-retention.md) | Keeping only the latest previous data of a database on each server | Accepted |
| [0077](0077-phone-notifications.md) | Phone notifications: grants, encryption and what a phone receives | Accepted (extended by 0082) |
| [0078](0078-root-directory-watch-scope.md) | A push deploys a service with a root directory only when it changes that directory | Accepted |
| [0079](0079-paired-apps-confirm-the-password.md) | A paired app reaches the dashboard-only settings after confirming the password | Accepted |
| [0080](0080-s3-servers-in-compose-files-become-buckets.md) | An S3 server in a Compose file becomes a bucket | Accepted |
| [0081](0081-container-user-working-directory-and-shared-memory.md) | A service's user, working directory and shared memory | Accepted |
| [0082](0082-mac-notifications-through-the-relay.md) | Mac notifications through the relay | Accepted |
| [0083](0083-deploy-a-dropped-folder-from-the-mac.md) | Deploy a dropped folder from the Mac | Accepted |
| [0084](0084-a-persons-picture.md) | A person's picture | Accepted |
| [0085](0085-servers-without-a-public-address.md) | Servers without a public address | Accepted |
| [0086](0086-an-installation-with-no-public-server.md) | An installation with no public server: Cloudflare Tunnel | Accepted |
| [0087](0087-seeding-previews-from-a-chosen-backup.md) | Starting previews' databases from a chosen backup | Accepted |
| [0088](0088-a-mac-as-a-server-in-one-click.md) | A Mac as a server, in one click | Accepted |
| [0089](0089-moves-that-cannot-fail-halfway.md) | Moves that cannot fail halfway | Accepted |
| [0090](0090-a-move-shows-its-steps.md) | A move shows its steps | Accepted |
| [0091](0091-the-cli-in-step-and-a-server-from-the-start.md) | The CLI in step, and a server from the start | Accepted |
| [0092](0092-the-cli-looks-like-the-dashboard.md) | The CLI looks like the dashboard | Accepted |
| [0093](0093-the-installers-open-with-the-mark.md) | The installers open with the mark | Accepted |
| [0094](0094-a-free-name-for-every-installation.md) | A free name for every installation | Accepted |
| [0095](0095-moving-the-installations-domains.md) | Moving the installation's domains | Accepted |
| [0096](0096-streams-that-outlive-edge-reloads.md) | Streams that outlive edge reloads | Accepted |
| [0097](0097-the-public-door.md) | The public door: publishing from a computer at home | Accepted |
| [0098](0098-from-your-computer-to-a-server.md) | From your own computer to a server | Accepted |
| [0099](0099-a-private-installation-on-your-mac.md) | A private installation on your Mac | Accepted |
| [0100](0100-deleted-things-can-be-put-back.md) | Deleted things can be put back | Accepted |
| [0101](0101-one-state-one-list.md) | One state, and one list of what needs you | Accepted |
| [0102](0102-three-places.md) | Three places, one Add, and settings by intent | Accepted |
| [0103](0103-coming-closer.md) | One bar at every distance, and coming closer instead of a panel | Accepted |
| [0104](0104-servera-updates-itself-in-a-window.md) | Servera updates itself in a window, within the series it runs | Accepted |
| [0105](0105-the-first-visitor.md) | The first visitor of every deploy is Servera | Accepted |
| [0106](0106-one-planner-for-every-folder.md) | A folder is planned on the server, and made whole or not at all | Accepted |
| [0107](0107-undo-for-dropped-tables.md) | Undo for dropped tables | Accepted |
| [0108](0108-ask-first.md) | Ask first | Accepted |
| [0109](0109-no-request-is-lost-to-a-reload.md) | No request is lost to a reload of the edge | Accepted |
| [0110](0110-an-image-brings-its-volume.md) | An image brings its volume | Accepted |
| [0111](0111-passkeys.md) | Passkeys | Accepted |
| [0112](0112-a-release-waits-for-the-checks.md) | A release waits for the checks, and does not repeat them | Accepted |
| [0113](0113-publishing-a-private-installation.md) | Publishing a private installation | Accepted |
| [0114](0114-apps-kept-from-the-mac-they-run-on.md) | Apps kept from the Mac they run on | Accepted |
| [0115](0115-moving-the-home.md) | Moving the home | Accepted |
| [0116](0116-replacing-the-installations-secrets.md) | Replacing the installation's secrets | Accepted |
| [0117](0117-the-agent-knows-its-control-plane.md) | The agent knows its control plane | Accepted |
| [0118](0118-cron-jobs-that-send-a-request.md) | Cron jobs that send a request | Accepted |
| [0119](0119-a-login-that-can-only-read.md) | A login that can only read | Accepted |
| [0120](0120-build-servers.md) | Build servers | Accepted |
| [0121](0121-moving-from-dokploy.md) | Moving from Dokploy: a reader of its own, one importer | Accepted |
| [0123](0123-copying-data-from-dokploy.md) | Copying the data from Dokploy: one command that sends it here | Accepted |
| [0124](0124-a-project-saved-as-a-template.md) | A project saved as a template | Accepted |
| [0125](0125-switching-from-dokploy.md) | Switching from Dokploy: the cutover there is, with one command | Accepted |
| [0126](0126-undo-for-lost-tables-on-mysql.md) | Undo for lost tables on MySQL and MariaDB | Accepted |
| [0127](0127-a-private-address-for-buckets.md) | A private address for buckets | Accepted |
| [0128](0128-administrators-of-the-installation.md) | Administrators of the installation | Accepted |
| [0129](0129-extensions.md) | Extensions: apps with few rights, and screens that Servera draws | Accepted |
| [0130](0130-a-passkey-confirms-risky-steps.md) | A passkey confirms risky steps | Accepted |
| [0131](0131-what-stays-the-same.md) | What stays the same from 1.0 on | Accepted |
| [0132](0132-a-command-written-as-a-list.md) | A command written as a list runs without a shell | Accepted |
| [0133](0133-extensions-add-build-servers.md) | An extension can add build servers | Accepted |
| [0134](0134-limits-per-workspace.md) | Limits per workspace | Accepted |
| [0135](0135-replica-autoscaling.md) | Replicas that follow the CPU | Accepted |
| [0136](0136-visitors-over-ipv6.md) | Visitors over IPv6 come with their own address | Accepted |
| [0137](0137-certificates-for-names-of-several-servers.md) | Certificates for a name that leads to several servers | Accepted |
| [0138](0138-shared-volumes.md) | A volume that several services share | Proposed |

## Template

```markdown
# NNNN. Title

- **Status:** Proposed | Accepted | Superseded by NNNN
- **Date:** YYYY-MM-DD

## Context
## Decision
## Alternatives considered
## Consequences
```
