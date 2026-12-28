---
title: Images
order: 4
---

# Images

An image is what a VM boots from. It lives in a local image store on each machine, never in your repository. Your `backroom.yaml` only [references it](../concepts/config-versus-image.md) by name and tag or digest. This repository ships no images, but it ships scripts that build the ones in the table below.

## Which image each backend boots

| Backend | Host | Boots | Build or get it |
| --- | --- | --- | --- |
| `vz` | Apple silicon Mac | a macOS guest, or an arm64 Linux bundle with a kernel or a raw disk | [macOS guests](../backends/macos.md), [Disk-backed arm64 Linux](linux-arm64-disk.md) |
| `qemu` | Linux, or macOS | a bundle with a kernel, or a `qcow2` or `raw` disk: Linux guests, and Windows 11 amd64 or ARM64 | `sh images/minimal/build.sh` (kernel bundle), [amd64 Linux disk](linux-amd64-disk.md), [Windows 11 amd64](windows-amd64.md), [Windows 11 ARM64](windows-arm64.md) |
| `hyperv` | Windows | a `vhdx` disk: Windows 11 amd64 or Linux amd64 (a kernel in the bundle is ignored) | [Windows 11 amd64](windows-amd64.md), [Backends](../backends/index.md#windows-hyper-v) |
| `libvirt` | Linux or macOS | a kernel bundle, a `qcow2` or `raw` disk of Linux amd64 or arm64, or Windows 11 amd64 (not arm64) | [libvirt](../backends/libvirt.md), [amd64 Linux disk](linux-amd64-disk.md) |
| `proxmox` | any, with a Proxmox host | a `qcow2` or `raw` disk of amd64: Linux, or Windows 11 amd64 (no kernel-only bundles) | [Proxmox](../backends/proxmox.md) |
| `firecracker` | Linux with KVM | a kernel bundle built for Firecracker (uncompressed kernel, agent on vsock), with an optional `raw` disk | `make firecracker-image`, [Firecracker](../backends/firecracker.md) |
| `utm` | Apple silicon Mac | a Linux `qcow2` or `raw` disk that boots under UEFI (no kernel) | [UTM](../backends/utm.md) |
| `virtualbox` | any, with the hypervisor installed | a `vdi`, `vmdk` or `vhd` disk, Linux or Windows | [VirtualBox](../backends/virtualbox.md) |
| `vmware` | any, with the hypervisor installed | a single-file `vmdk` disk, Linux or Windows | [VMware](../backends/vmware.md) |
| `wsl2` | Windows | a Linux root file system (`rootfs`) of the host's architecture | [WSL 2](../backends/wsl2.md) |
| `container` | macOS | an OCI Linux image | [container](../backends/container.md) |

The minimal bundle has a kernel and an initramfs and no disk, so only the backends that boot a kernel directly take it: `qemu` and `libvirt`. `firecracker` needs its own kernel and agent (see [Firecracker](../backends/firecracker.md)).

## The image bundle

An image is a bundle, distributed as a tar or tar.gz archive with flat files:

| File | Meaning |
| --- | --- |
| `manifest.json` | Required. Describes how to boot the bundle |
| a kernel | Optional if the manifest names a bootable disk |
| an initramfs | Optional |
| a disk | Optional base disk: `qcow2` or `raw` for QEMU, `vhdx` for Hyper-V, `raw` for `vz`, `rootfs` (a root file system archive) for WSL 2 |
| a UEFI variable store | Optional, arm64 images only |

```json
{
  "schema": 1,
  "arch": "amd64",
  "kernel": "vmlinuz",
  "initrd": "initrd.img",
  "cmdline": "console=tty0 rdinit=/init",
  "disk": "disk.qcow2",
  "disk_format": "qcow2"
}
```

- `arch` is `amd64` or `arm64`. `os` is `linux` (the default) or `windows`; a `windows` image is `arm64` for the `qemu` backend on a Mac, see [Windows 11 ARM64 on a Mac](windows-arm64.md), or `amd64` for the `qemu`, `proxmox`, `libvirt` and `hyperv` backends, see [Windows 11 amd64](windows-amd64.md), which has a scripted build and, on a Windows PC with Hyper-V, a one-command build from your ISO. An `arm64` Linux image runs on a Mac with the `vz` backend, see [Linux guests on a Mac](../backends/linux-on-macos.md), and on `libvirt`, natively on an arm64 host and emulated elsewhere.
- At least one of `kernel` or `disk` is required. With a kernel, QEMU boots it directly. A disk is attached as a copy-on-write overlay, so the base is never modified and each VM gets its own writable copy.
- File names must not contain path separators.
- The Hyper-V backend needs `"disk_format": "vhdx"` and ignores the kernel. See [Backends](../backends/index.md#build-a-hyper-v-image).
- The `firecracker` backend needs a `kernel` (an uncompressed `vmlinux` or `Image`) and takes a `raw` disk or none; `make firecracker-image` builds one, see [Firecracker microVMs](../backends/firecracker.md#images). Its agent serves on vsock port 1024.
- The WSL 2 backend needs `"disk_format": "rootfs"`: a tar, tar.gz or tar.xz of a Linux root file system, of the host's architecture, with no kernel and no guest agent. `images/wsl2/build.sh` makes one from a container image. See [Linux guests on Windows](../backends/wsl2.md#build-an-image).
- Every image except a WSL 2 one must run the backroom guest agent, or `up` times out waiting for the guest. The agent is `cmd/backroom-agent`. It serves requests on the guest's first serial port (`/dev/ttyS0`) and can be PID 1 of an initramfs or a service in a full distro. As PID 1 it clears background processes that have ended, and a second process of the agent serves the requests. In a guest of an older image each of them keeps its process number until the VM stops, so rebuild the image to change that. On an arm64 Linux guest under `qemu` it serves on the virtio-serial port named `org.backroom.agent.0` (`backroom-agent -dev /dev/virtio-ports/org.backroom.agent.0`, or the `/dev/vportNpM` that `/sys/class/virtio-ports/*/name` maps to it); the driver adds `backroom.agent=virtio-serial` to the kernel command line so a bundle that boots both ways can choose. An amd64 Linux image that sets `"agent_channel": "virtio-serial"` in its manifest gets the same port and command line under `qemu` instead of the serial port; the serial port is slow and can hang a loaded guest, so `images/minimal/build.sh` sets it. Only the `qemu` driver reads it. Under `vz` it serves on vsock port 1024.
- To use `mounts`, the guest kernel needs the `9p` and `9pnet_virtio` drivers loaded before the agent mounts anything (built in, or `insmod`ed by `/init`). The guest then needs nothing else: the agent does the `mount(2)` itself. `provision` steps need `/bin/sh` in a Linux guest (PowerShell in a Windows one). `cp` needs nothing in the image.

## Build the minimal image

The minimal image is a distro Linux kernel plus an initramfs whose `/init` is the guest agent, with busybox for a shell and basic tools. It boots in seconds and has no persistent disk use. Its `/init` loads the network and 9p drivers, brings up the network with DHCP and then becomes the agent.

On an Ubuntu amd64 machine with Go, `cpio`, `zstd` and `apt-get`:

```sh
sh images/minimal/build.sh minimal.tar.gz
```

It prints the archive's `sha256:` digest. On other machines, supply your own pieces:

```sh
KERNEL=/path/to/vmlinuz BUSYBOX=/path/to/static/busybox sh images/minimal/build.sh minimal.tar.gz
```

`KERNEL` is an x86-64 bzImage, `BUSYBOX` a static x86-64 busybox binary, and `KMODULES` the kernel's module directory (`usr/lib/modules/<version>`), from which the network and 9p drivers are taken; without it the guest has no network and no mounts. `AGENT` can point at a prebuilt static `linux/amd64` `backroom-agent`. The build also needs `zstd` for Ubuntu's compressed modules.

For an arm64 Linux guest on a Mac, `make linux-arm64-image` builds the equivalent image from Debian's arm64 kernel. See [Linux guests on a Mac](../backends/linux-on-macos.md). That image has no persistent disk. `make linux-arm64-disk-image` builds a disk-backed one with a desktop that keeps state across snapshot, restore and branch: see [Disk-backed arm64 Linux with a desktop](linux-arm64-disk.md).

For an amd64 Linux guest with a bootable disk, which the [Proxmox](../backends/proxmox.md) and [libvirt](../backends/libvirt.md) backends need, `make linux-amd64-disk-image` builds a Debian disk image that runs the agent on `ttyS0`: see [Bootable amd64 Linux disk image](linux-amd64-disk.md). The `minimal` image above is kernel-only, so it runs on libvirt (the kernel and initramfs are uploaded as pool volumes) but not on Proxmox.

For the amd64 Linux and Windows images for the Proxmox and Hyper-V verifications on a Mac, for the Ubuntu 24.04 KVM host check, and the commands that hand them over, see [Images for the Proxmox, Hyper-V and Linux host verifications](verification-runbook.md).

### Build on Linux

These are the steps of the [Linux getting-started guide](../getting-started/linux.md), in the folder its step 1 makes.

The minimal guest is a Linux kernel with an initramfs whose `/init` is the backroom guest agent, plus busybox for a shell. The script fetches the kernel, busybox and kernel modules from Ubuntu packages, so run it on an Ubuntu amd64 machine. On Debian, set `KERNEL` and `KMODULES` yourself as [described above](#build-the-minimal-image):

```sh
cd ~/backroom-demo
sh backroom/images/minimal/build.sh minimal.tar.gz
```

It prints the bundle's sha256 digest when it finishes.

Name the bundle in the local image store. The name is the one your definition will use:

```sh
backroom image import minimal.tar.gz minimal:1.0
```

Then go back to [step 4 of the Linux guide](../getting-started/linux.md#4-define-a-guest-once-per-project).

## Import and use it

To share a bundle through an OCI registry instead of a file, see [Registry images](registry.md).

```sh
backroom image import minimal.tar.gz minimal:1.0 --digest sha256:<digest printed by the build>
backroom image ls
```

The archive's sha256 is its digest. If `--digest` is given and differs, nothing is stored. Importing the same bytes twice stores them once. A config can then use either form:

```yaml
image:
  name: minimal
  tag: "1.0"
```

```yaml
image:
  name: minimal
  digest: sha256:<digest>
```

A digest wins over a tag. `backroom up` fails with `not_found` if the image was never imported.

## Where images are stored

Under the state directory (`$BACKROOM_HOME`, else `~/.local/share/backroom` on Linux, `~/Library/Application Support/backroom` on macOS and `%AppData%\backroom` on Windows), in `images/`: extracted bundles in `blobs/<hex>/` and tag pointers in `refs/<name>/<tag>`. The digest is verified when you import, not on every use.
