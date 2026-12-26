# 0022. One-click upgrades from the dashboard

- **Status:** Accepted, built 2026-12-09 (brought forward from M12 when the repository opened)
- **Date:** 2026-12-08

## Context

[ADR 0021](0021-upgrade-compatibility.md) made upgrades safe and tested, but they still need a
terminal: Settings → Updates shows `sudo /opt/servera/upgrade.sh`. Many people who run Servera will
not be comfortable on a server's shell, and an upgrade they put off is a security fix they do not
get.

ADR 0021 rejected an Upgrade button because the control plane would restart itself mid-upgrade and
could not roll itself back. That holds only if the control plane runs the upgrade. It does not have
to: it can start it, and something that survives its restart can run it.

Other self-hosted platforms do this. Coolify shows an Upgrade button when a new version is out,
offers automatic updates on a schedule, and restarts its own containers from a background script.
Its issue tracker also shows the failure mode to design against: an upgrade started from the
button that never finishes, with nothing on screen saying why.

## Decision

1. **The button starts, a separate container upgrades.** Settings → Updates gets **Upgrade to
   vX.Y.Z**. The control plane asks the agent on its node to start a one-off **upgrader** container
   from the new release's agent image, with the Docker socket and `/opt/servera` mounted. It runs
   the same `upgrade.sh` as the command line (backup, stack hand-over, health wait, automatic
   rollback). The upgrader is neither the control plane nor the agent, so it keeps running while
   both restart. One upgrade at a time: the upgrader holds a lock file in `/opt/servera`.
2. **Progress survives the restart.** The upgrader writes its steps and outcome to
   `/var/lib/servera/upgrade-status.json` and its log next to it. The dashboard shows the steps
   (backing up, switching, checking), loses the connection for a few seconds, reconnects to the
   new version and shows the result: "Now on v0.3.0", or "The upgrade failed and Servera went back
   to v0.2.1", with the reason and the log. A started upgrade always ends in one of those two
   screens; a status that stops changing for longer than the timeout is shown as failed, with the log.
3. **Only official releases, only by an owner.** The API accepts a version, never an image name. The
   image comes from the configured registry and must pass the cosign signature check, and the
   version must be newer than the running one (going back stays a command-line action). The
   owner confirms with their password (and a current code, with two-step sign-in on: ADR 0034); the request, its outcome and who made it go to the audit log.
4. **Said before, not discovered after.** Before the button is pressed the dashboard shows the
   release notes and their upgrade notes, whether the edge restarts (requests refused for about a
   second), and whether a deploy is running; with one running it offers to upgrade when it ends.
5. **Nodes follow.** After the control plane, the dashboard upgrades each other node's agent one at a
   time through the same upgrader (`--agent-only`) and stops at the first failure. This replaces
   upgrading worker nodes by hand.
6. **Automatic upgrades are a later, separate choice:** off by default, patch releases only, in a
   maintenance window the owner sets, built on the same path.

## Alternatives considered

- **The control plane runs the upgrade:** it would stop itself mid-way and could not roll back.
- **A systemd unit on the host, triggered by the dashboard:** also survives restarts, but needs a
  host-side channel the installer must create and keep in sync; the agent can already start
  containers.
- **Keep the command line only:** safe, but leaves the people least at home on a server without
  upgrades, which is a security problem of its own.

## Consequences

- Someone who takes over an owner's session can also upgrade Servera, but only to a newer,
  signed, official release, after the owner's password: no arbitrary code.
- The agent gains one narrow ability: start the upgrader from a signed release image.
- The progress screen is the hard part, and the part to test: a failed upgrade, a rollback, a
  browser closed mid-way, two owners pressing at once.
- `scripts/upgrade-path-test.sh` gains a run started from the API instead of the shell.

## Amendment (2026-12-09): how the images are trusted

Point 3 asked the upgrader to check the cosign signature. cosign in the agent image would add a
large tool to every node for one check, so the trust runs the other way: the release workflow
verifies the signatures of the images it built, then publishes them **by digest** in the release's
`images.txt`. The control plane reads that file from the configured release feed (GitHub, over
HTTPS), accepts only lines that name Servera's server and agent images pinned by `sha256` digest,
and the upgrader pulls exactly those digests. A changed image cannot match a digest; a release can
only be published by the repository's workflow. Upgrades of releases without `images.txt` stay
command-line upgrades.

In practice: the upgrader finds the installation directory from the compose project label of the
agent's own container, mounts it and `/var/lib/servera` at their host paths, and runs on the host's
network, where `upgrade.sh` checks the control plane at `127.0.0.1:8080`. The agent image gained
bash, curl and the Docker CLI with compose for it. Worker nodes are upgraded by the control plane
in the background, one at a time, each waited for until its agent reports the new version.
`scripts/upgrade-path-test.sh` upgrades a VM with the button through the API, to a release served
from a registry and a release feed in the VM, and to a broken one that must go back.

## Amendment (2026-12-26): the installer goes by the same list

An outside review noted that the installer looked at the signature only where cosign happened to be installed, and went on
when it did not verify. It now compares what it pulled with the release's `images.txt` as well, and stops before anything
of the images runs when they differ, or when cosign is there and refuses. The list comes from GitHub and the images from
the registry, so whoever can change only one of them is noticed. cosign itself is still not required: it would be a large
download for every server, and an installation would then depend on Sigstore's services being in reach. When GitHub cannot
be reached, the installer says so and goes on, and images from a file or from one's own registry are the choice of whoever
names them. `upgrade.sh` run by hand with `--version` still trusts the registry's tag.
