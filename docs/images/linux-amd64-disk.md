---
title: Bootable amd64 Linux disk image
order: 5
---

# Bootable amd64 Linux disk image

`make linux-amd64-disk-image` builds an amd64 Debian guest that boots from a raw disk and runs systemd and the backroom guest agent on the guest's first serial port (`ttyS0`). It is the image the [Proxmox](../backends/proxmox.md) and [libvirt](../backends/libvirt.md) backends need, because they boot a disk that the hypervisor can read, and it also runs on the local `qemu` driver.

## Build and import

You need Go and Docker running `linux/amd64` containers: any amd64 Linux host, or Docker Desktop on a Mac, where the build runs under emulation and takes a few minutes. The disk is assembled inside a Debian container, so the host needs no root, loop devices or e2fsprogs.

```sh
make linux-amd64-disk-image                                         # writes bin/linux-amd64-disk-image.tar.gz
bin/backroom image import bin/linux-amd64-disk-image.tar.gz linuxdisk:amd64
```

The build prints the archive's `sha256:` digest. Packages come from a pinned `snapshot.debian.org` date, so a rebuild installs the same package versions. The archive stays out of git and expands to a 4 GiB sparse raw disk. Override the build with `DEBIAN_MIRROR`, `DEBIAN_SUITE`, `DISK_SIZE`, `AGENT` and `BASE_IMAGE` (see the header of `images/linux-amd64-disk/build.sh`).

## Build on Linux

These are the steps of the [Linux getting-started guide](../getting-started/linux.md), in the folder its step 1 makes. You need Docker and `make` as well.

```sh
cd ~/backroom-demo/backroom
make linux-amd64-disk-image
backroom image import bin/linux-amd64-disk-image.tar.gz linuxdisk:amd64
```

Then go back to [step 4 of the Linux guide](../getting-started/linux.md#4-define-a-guest-once-per-project).

## What is in it

- A GPT disk with a 1 MiB BIOS boot partition, a 64 MiB EFI system partition and an ext4 root labelled `root`. GRUB is installed for both firmware paths, so the same disk boots under SeaBIOS (the Proxmox and libvirt default) and under UEFI (`BACKROOM_PROXMOX_BIOS=ovmf`). It needs neither setting and no particular machine type: leave `BACKROOM_PROXMOX_BIOS` unset and the default `i440fx` machine works.
- Debian with the current amd64 kernel, systemd, DHCP through `systemd-networkd`, `curl`, `sudo` and an unprivileged `builder` account (uid 1000, passwordless `sudo`). `root` has no password and nothing logs in on the console.
- The Hyper-V integration daemons (`hyperv-daemons`). `hv_kvp_daemon` reports the guest's address, which Hyper-V `ports` and `mode: share` mounts need. A udev rule starts the daemons only when a Hyper-V VMBus device appears, so they do not run on a guest without one. One run on a Windows 11 PC with Hyper-V (2026-12-20) showed ports and shares working with this image.
- The SMB client tools (`cifs-utils`, which brings Python 3). The agent does not use them: it mounts a share through the kernel's CIFS driver.
- The guest agent as `backroom-agent.service`, serving on `/dev/ttyS0`. The kernel command line is `console=tty0`, and the serial login prompt is masked, so nothing else writes to the agent's port. A command line with `console=ttyS0` would corrupt the agent protocol; `doctor --config` and the remote drivers refuse a kernel-only bundle that sets one.
- On first boot the guest grows its root partition and filesystem to the VM's disk, so `resources.disk` larger than 4 GiB gives you the space. The root is the last partition: keep that when changing the layout.
- The ACPI power button is honoured, so `stop_timeout` shuts the guest down cleanly through Proxmox or libvirt.
- No display stack. The kernel console is on the virtual display (`tty0`); both libvirt and Proxmox can screenshot it.

## Use it on Hyper-V

The `hyperv` backend boots a VHDX. `make linux-amd64-hyperv-image` converts this image's disk and writes `bin/linux-amd64-hyperv-image.tar.gz`, a bundle whose manifest says `disk_format: vhdx` (it needs `qemu-img`):

```sh
make linux-amd64-hyperv-image                                       # prints sha256:<digest>
```

Copy the archive to the Windows host and import it there. The disk boots on a generation 2 VM, with Secure Boot off, through the standalone loader at `\EFI\BOOT\BOOTX64.EFI`, and the agent serves on `ttyS0`, which Hyper-V exposes as the named pipe backroom reads. The VHDX is 4 GiB, and Hyper-V cannot grow a differencing disk, so use `resources.disk: 4GiB` or less (build a bigger base with `DISK_SIZE`). `mode: share` mounts and `ports` need the guest's address, which `hv_kvp_daemon` from the image's `hyperv-daemons` reports to Hyper-V. The agent mounts the share through the kernel's CIFS driver, so it does not need `cifs-utils`. One run on a Windows 11 PC with Hyper-V (2026-12-20) showed both working with this image, and `snapshot create --stop`, `snapshot ls` and `snapshot rm` worked on it; CI does not exercise ports or shares. `exec`, `screenshot`, `snapshot`, `restore` and `branch` do not need the daemon. See the [verification runbook](verification-runbook.md).

## Build on a Windows PC

These are the steps of the [Windows getting-started guide](../getting-started/windows.md), in the demo folder it creates.

These steps were run from start to finish on 2026-12-25 on Windows 11 Pro (25H2) with nested virtualization, from the image build to removing the guest.

The Debian disk builder runs in a privileged Linux container, then `qemu-img` converts the disk to VHDX. Its image includes Hyper-V integration daemons and the kernel CIFS driver for ports and shares. The image recipe is in the source, not the archive. Get the source at the v1.3.1 tag:

```powershell
git clone --config core.autocrlf=false --depth 1 --branch v1.3.1 https://github.com/andrew-codes/backroom.git linux-source
wsl -d Ubuntu -- bash -lc 'sudo apt-get update && sudo apt-get install -y make qemu-utils golang-go'
wsl -d Ubuntu --cd "$demo\linux-source" -- make linux-amd64-hyperv-image
backroom image import .\linux-source\bin\linux-amd64-hyperv-image.tar.gz debian:hyperv
```

Use your distribution's name instead of `Ubuntu` if `wsl --list --verbose` shows a different name. Install the Go version required by `linux-source/go.mod` if the distribution's package is older. The build needs Docker available to that WSL distribution. The command downloads Debian packages and can take several minutes.

Then go back to [step 4 of the Windows guide](../getting-started/windows.md#4-define-a-guest-once-per-project).

## Run it

On a remote hypervisor, set the host's connection settings as described on its page, then:

```yaml
version: 1
name: lab1
backend: proxmox            # or libvirt
image: {name: linuxdisk, tag: amd64}
resources: {cpus: 2, memory: 2GiB, disk: 8GiB}
```

```sh
backroom doctor --config backroom.yaml
backroom up --wait
backroom exec lab1 -- uname -a
backroom down
```

`up` uploads the disk to the hypervisor once, keyed by its digest. On Proxmox it goes through the API into the import storage and each guest is created from it with `import-from` (the disk travels wrapped in an OVA, see [Proxmox](../backends/proxmox.md#how-the-disk-reaches-proxmox)); on libvirt `virsh vol-upload` puts it in the storage pool and each guest gets a copy-on-write volume over it. The first `up` sends 4 GiB (sparse on disk, but the upload sends every byte), so expect minutes on a slow link; the next `up` from the same image sends nothing.

`images/linux-amd64-disk/verify-remote.sh <proxmox|libvirt> <bundle>` runs the whole path through the real CLI and checks each step; the Proxmox and libvirt pages show how to run it.

On the local `qemu` driver, `backend: qemu` runs the same image. On an Apple silicon Mac there is no x86 acceleration, so it boots under software emulation and takes a few minutes; `make e2e-amd64-disk` does that and checks the root device, the console, the root growth, and snapshot, restore and branch.
