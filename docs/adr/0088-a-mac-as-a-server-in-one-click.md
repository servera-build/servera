# 0088. A Mac as a server, in one click

- **Status:** Accepted
- **Date:** 2026-12-20
- **Refines:** [0085 Servers without a public address](0085-servers-without-a-public-address.md), [0083 Deploy a dropped folder from the Mac](0083-deploy-a-dropped-folder-from-the-mac.md)

## Context

ADR 0085 lets a machine behind a router join an installation, and the guide "Servera on your own
computer" shows how on a Mac: install Lima, write a VM definition, start it, paste the join command
into it, turn on autostart, turn off sleep. Each step works; together they are an afternoon for a
developer and impossible for anyone else. The point is that a person's own computer, a Mac Studio on
a desk, becomes a server with one click: their AI projects run on its hardware and answer on the
installation's domains, without a VPS and without a terminal.

Servera's agent needs Linux (WireGuard, iptables, Docker's host network), so on a Mac it runs in a
Linux VM. The VM has to outlive the app's window and start at login, so something other than the
app runs it.

## Decision

### 1. The Mac app does it, with a sandboxed helper

Servera for Mac gets **Use This Mac** (Servers → This Mac, for an installation's administrator).
The work is done by **Servera Host**, a helper inside the app (`Contents/MacOS/ServeraHost`),
registered as a launch agent of the user with `SMAppService` (macOS shows it under Login Items). It
starts at login, keeps running while the app is closed, and is reached by the app over XPC on its
Mach service; only Servera for Mac, signed by Servera's team, may connect.

The helper is **sandboxed**, as the app is: macOS refuses to register an agent outside the sandbox
for a sandboxed app ("SMAppService target executable must be sandboxed because the app is
sandboxed"). Its entitlements are the virtualization entitlement and network client and server,
nothing more. Lima runs inside that sandbox (checked: create, start, SSH, the network), with two
limits that shape what follows:

- A sandboxed process binds Unix sockets only in its own container. Lima's sockets live in its home,
  and a socket path may not pass 104 bytes, ssh's control socket with its 17-byte suffix the longest.
  So the helper's bundle identifier, which names its container, is short: `build.servera.vm`
  (also its Mach service), the VM is `vm`, and its home is the container's `lima` folder:
  `~/Library/Containers/build.servera.vm/Data/lima/vm/ssh.sock.XXXXXXXXXXXXXXXX` is 82 bytes plus the
  user name. For a user name past 21 characters the home is the container itself. A short link
  outside the container does not help: Lima resolves it.
- A sandboxed process may not signal a process that an earlier run of itself started, and limactl
  stops a VM by signalling its host agent. After the helper restarts (a crash, an app update) it can
  no longer stop the VM that way; see 4.

### 2. The VM: Lima, inside the app

The helper runs **Lima** (Apache-2.0), bundled in the app: `limactl` and its templates and Linux
guest agents, in `Contents/Resources/lima` (`Contents/Helpers` may hold only code, and Lima finds its templates beside its binary). It is fetched at build time from Lima's release, pinned
by version and SHA-256, and signed with Servera's Developer ID, the hardened runtime and the
virtualization entitlement. Lima already does the hard parts: cloud images, cloud-init, Apple's
Virtualization framework (`vz`), the network, the disk. It ran Servera here from install to restart
(ADR 0085's verification, and a Lima binary re-signed this way created and started a VM). Writing a
VM manager on the Virtualization framework ourselves would be weeks, for the same result.

The VM runs Ubuntu 24.04, shares nothing from the Mac (no mounts), forwards no ports (a server
behind a router takes no traffic from the outside, ADR 0085), and has no containerd of Lima's own:
the installer brings Docker.

### 3. Joining

1. The app asks the installation for a join command for a server **behind a router**, named after
   the Mac (`tayfuns-mac-studio`), with the person's session (installation administrators only).
2. The helper creates and starts the VM with the CPUs, memory and disk the person chose (defaults:
   half the cores, a quarter of the memory up to 16 GB, 100 GB of disk, which grows only as used).
3. It runs the join command in the VM and reports each step: downloading Ubuntu, starting,
   installing, joined.

Nothing else differs from any server behind a router: services are moved to it and stay there.

Trying again after a failure keeps the VM and asks the installation for a new token for the same
server (a new server if that one was removed meanwhile). A first setup deletes a VM left from before,
so the resources asked for apply.

The join command now names the installation's version (`--version`). The installer's default,
`latest`, names only a stable release, so on a pre-release installation every join command, typed
or clicked, failed to pull its agent; this was found here.

For a development installation at `*.localhost`, the helper maps the name to the Mac
(`host.lima.internal`) in the VM, in Lima's resolver for its containers, and for curl, which answers
`*.localhost` with the loopback address itself.

### 4. Staying up

- **Login:** the helper starts the VM when the person logs in.
- **Sleep:** while the VM runs, the helper holds a power assertion that stops idle sleep (the
  display can still sleep). The person can turn it off; a sleeping Mac's services are down until it
  wakes, as ADR 0085 describes.
- **Stop / Start:** stops or starts the VM; the server shows offline or online. The helper stops the
  VM **from inside**: it stops Docker (the daemon stops its containers and, unlike `docker stop`,
  leaves them to start with it again), then powers the guest off; the host agent ends with the VM.
  That works whichever run of the helper started it (1). A VM shut down with Docker running had
  outlasted Lima's own wait.
- **Remove:** removes the server from the installation first (the API refuses while it still runs
  services or holds volumes, as for any server, and then the VM stays too), then stops and deletes
  the VM; the app waits for the helper to finish before it unregisters it.
- **A step cut short** (the helper quit, the Mac restarted): setting up or removing is shown as
  failed, to be tried again; starting and stopping are settled from what the VM is doing. Every
  minute, a VM that should run is started and one that should not is stopped.

### 5. What it is not

- **No GPU.** Apple's GPU (Metal) is not available inside the VM. Services that need a local model
  should reach one that runs on macOS itself, at `host.lima.internal`; the guide says so.
- **Not Windows, not Linux desktops.** A Linux machine joins directly with the join command. Windows
  needs its own app (Hyper-V or WSL), which is later work.

## Failure modes

| What happens | Effect | Why it is acceptable |
| --- | --- | --- |
| The Mac sleeps, or the lid closes | The VM pauses; the server goes offline; its services wait (ADR 0085) | The power assertion prevents idle sleep while serving; a closed laptop is the person's choice |
| The Mac restarts | The helper starts the VM at login; the server is back within a minute | Verified with Lima: an app answered 9 s after the VM booted |
| The person declines the login item | The helper cannot run; the app says so and opens Login Items | Nothing is half set up: the VM is created only after the helper runs |
| The download of Ubuntu fails | The step fails with the reason; trying again resumes | Lima caches the image once downloaded |
| The join command fails | The VM stays; the step shows the installer's output; trying again runs the join again | The installer is idempotent |
| The app is updated | The helper inside it is replaced; the VM and its state in the helper's container stay | launchd starts the new helper; it stops the VM from inside, without signals (4) |
| The helper quits in the middle of a step | Setting up or removing shows as failed; starting or stopping is settled at its next start | Each step's phase is saved before it starts |
| The app and helper are of different versions | Each reads the other's status, missing fields taking defaults | The status is JSON over XPC, decoded field by field |

## Alternatives considered

- **Our own VM manager on Apple's Virtualization framework:** no dependency, but cloud images,
  cloud-init, networking and disk handling are what Lima already does well.
- **Requiring Lima, Multipass or Docker Desktop to be installed:** a second install and a terminal,
  which is what this replaces; Multipass's installer also asks for an administrator password.
- **Running the agent in Docker Desktop:** its licence, and its VM is not built to be a server.

## Verified

On a Mac Studio (macOS 27) against a development installation: the helper registered, created the VM
(Ubuntu downloaded), installed Servera in it and joined within a few minutes; the server showed online
behind a router with the VM's CPUs and memory. Stop took a few seconds from a helper restarted after
it had started the VM; Start was back online within 10 s; trying again after a failed join rejoined
in 16 s; Remove left no VM, no server and no helper. The power assertion was held only while the VM
served.

## Consequences

- The Mac app grows by about 90 MB before compression (Lima for Apple Silicon and Intel, its
  templates and guest agents).
- Lima is a pinned dependency to update with its releases, as Sparkle is.
- A Mac becomes a server for anyone who can use the app, which is the point.
