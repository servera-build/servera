# Servera on your own computer

Servera runs on Linux: its agent needs the kernel's WireGuard, iptables and Docker's host network.
On a Mac or a Windows PC it runs inside a small Ubuntu virtual machine; on Linux, directly when the
distribution is Ubuntu 24.04 or 26.04, and in a virtual machine otherwise.

| Your computer | How | Checked |
| --- | --- | --- |
| Mac (Apple Silicon or Intel) | An Ubuntu VM with [Lima](https://lima-vm.io) or [Multipass](https://canonical.com/multipass) | Lima on Apple Silicon, see below |
| Windows 10/11 | An Ubuntu VM with Multipass or Hyper-V | Not yet |
| Linux, Ubuntu 24.04 or 26.04 | Directly, as on a server ([installation](installation.md)) | Yes (it is the server platform) |
| Other Linux distributions | An Ubuntu VM (Multipass, or your distribution's virtualization) | Not yet |

## A Mac, with Lima

Lima installs without an administrator password (`brew install lima`) and runs Ubuntu with Apple's
own virtualization. Multipass works the same way once installed, but its installer asks for one.

1. Create and start the VM. Servera needs 2 GB of RAM and 20 GB of disk; give it room for your apps.
   The VM's ports 80 and 443 appear on your Mac as 8081 and 8444, so nothing already on your Mac's
   port 80 is in the way:

   ```yaml
   # servera.yaml
   base: template:ubuntu-24.04
   cpus: 4
   memory: 6GiB
   disk: 40GiB
   vmType: vz
   mounts: []
   portForwards:
     - guestPort: 80
       hostPort: 8081
     - guestPort: 443
       hostPort: 8444
     - guestPortRange: [1, 65535]
       ignore: true
   ```

   ```bash
   limactl create --name servera servera.yaml && limactl start servera
   ```

2. Install Servera inside it. For a try on your own Mac, `*.localhost` names need no DNS:

   ```bash
   limactl shell servera -- bash -c 'curl -fsSL https://get.servera.build | sudo bash -s -- \
     --panel-domain servera.localhost --apps-domain servera.localhost --tls none --yes'
   ```

   Open the link it prints with the port added: `http://servera.localhost:8081/setup#token=…`.
   Apps are at `http://<service>-<project>.servera.localhost:8081`.

3. Start it with your Mac: `limactl autostart enable servera`.

Measured on an Apple Silicon Mac (v0.1.0-rc.30): the VM was ready in about two minutes; the
installer took 62 seconds; Servera used about 0.8 GB of memory and 4.4 GB of disk before any app;
the Excalidraw template was live 5 seconds after it was added; after the VM was stopped and
started again (as when the Mac restarts), its app answered 9 seconds after the VM was up.

## Reaching it from the internet

A VM on your computer sits behind the computer and your router. Two ways to serve real domains from
it, both from the release after v0.1.0-rc.30:

- **It joins an installation that has a public server** (a small VPS is enough): the public server
  takes the traffic, and the VM runs what you move to it. Install with
  `--join … --no-public-address` ([multi-node guide](multi-node.md#a-machine-behind-a-router)).
- **It is the whole installation**, reached through a Cloudflare Tunnel: `--tunnel`, with your
  domain on Cloudflare ([installation](installation.md#a-first-server-with-no-public-address-cloudflare-tunnel)).

## What to know

- **A computer that sleeps stops serving.** The VM pauses with the Mac; its apps answer again when it
  wakes. On a server that joined an installation, its services wait for it instead of moving
  elsewhere, and a notification says they are down. A Mac that should serve all day needs sleep off
  (System Settings → Energy) or a desktop Mac.
- **Its disk is your computer's disk.** The VM's disk grows as apps write to it, up to its size;
  `limactl delete servera` gives it all back.
- **Backups still matter.** Configure off-site backups (Settings → Backups): a laptop is lost or
  replaced more easily than a server.
