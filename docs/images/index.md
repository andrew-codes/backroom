---
title: Images
order: 4
---

# Images

An image is what a VM boots from. It lives in a local image store on each machine, never in your repository. Your `backroom.yaml` only [references it](../concepts/config-versus-image.md) by name and tag or digest. This repository ships no images, but it does ship a script that builds a minimal one.

## The image bundle

An image is a bundle, distributed as a tar or tar.gz archive with flat files:

| File | Meaning |
| --- | --- |
| `manifest.json` | Required. Describes how to boot the bundle |
| a kernel | Optional if the manifest names a bootable disk |
| an initramfs | Optional |
| a disk | Optional base disk: `qcow2` or `raw` for QEMU, `vhdx` for Hyper-V |
| a UEFI variable store | Optional, arm64 Windows images only |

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

- `arch` is `amd64`, or `arm64` for a Windows 11 ARM64 image. `os` is `linux` (the default) or `windows`; an `arm64` image must be `windows`. See [Windows 11 ARM64 on a Mac](windows-arm64.md).
- At least one of `kernel` or `disk` is required. With a kernel, QEMU boots it directly. A disk is attached as a copy-on-write overlay, so the base is never modified and each VM gets its own writable copy.
- File names must not contain path separators.
- The Hyper-V backend needs `"disk_format": "vhdx"` and ignores the kernel. See [Backends](../backends/index.md#build-a-hyper-v-image).
- Every image must run the backroom guest agent, or `up` times out waiting for the guest. The agent is `cmd/backroom-agent`. It serves requests on the guest's first serial port (`/dev/ttyS0`) and can be PID 1 of an initramfs or a service in a full distro.

## Build the minimal image

The minimal image is a distro Linux kernel plus an initramfs whose `/init` is the guest agent, with busybox for a shell and basic tools. It boots in seconds and has no network configuration and no persistent disk use.

On a Debian or Ubuntu amd64 machine with Go, `cpio` and `apt-get`:

```sh
sh images/minimal/build.sh minimal.tar.gz
```

It prints the archive's `sha256:` digest. On other machines, supply your own pieces:

```sh
KERNEL=/path/to/vmlinuz BUSYBOX=/path/to/static/busybox sh images/minimal/build.sh minimal.tar.gz
```

`KERNEL` is an x86-64 bzImage, `BUSYBOX` a static x86-64 busybox binary. `AGENT` can point at a prebuilt static `linux/amd64` `backroom-agent`.

## Import and use it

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

Under the state directory (`$BACKROOM_HOME`, else `~/.local/share/backroom` on Linux), in `images/`: extracted bundles in `blobs/<hex>/` and tag pointers in `refs/<name>/<tag>`. The digest is verified when you import, not on every use.
