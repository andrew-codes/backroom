---
title: VirtualBox
order: 6
---

# VirtualBox

The `virtualbox` backend runs guests on [VirtualBox](https://www.virtualbox.org/) through its `VBoxManage` command line. It is a fallback for hosts where the native hypervisor is not available: an older Intel Mac, Windows Home, or a Linux host without KVM. Pick it with `backend: virtualbox` in `backroom.yaml`; it is never a default.

This backend was written against the `VBoxManage` documentation and a fake command runner. Only part of it has run on a live VirtualBox, see [Verifying on your host](#verifying-on-your-host).

## Requirements

- VirtualBox 7.0 or newer on an x86 host; 7.1 or newer for Linux guests on an Apple silicon Mac; 7.2 or newer on a Windows on Arm host and for Windows 11 Arm guests. `VBoxManage` is looked up in `BACKROOM_VBOXMANAGE`, then on `PATH`, then in the usual install location (`C:\Program Files\Oracle\VirtualBox` on Windows, `/usr/local/bin` on macOS). Install with `brew install --cask virtualbox`, `winget install Oracle.VirtualBox` or your Linux package manager.
- An [image](../images/index.md) with a `vdi`, `vmdk` or `vhd` disk (`disk_format` in the manifest) that runs the backroom guest agent on the first serial port (`ttyS0` on Linux, COM1 on Windows). A bare kernel and initramfs is not bootable here; use `qemu` for those. Convert a disk with `qemu-img convert -O vmdk disk.qcow2 disk.vmdk`.
- A guest of the host's own architecture. VirtualBox virtualizes and does not emulate: on an Apple silicon Mac or an Arm Windows machine it runs arm64 guests, elsewhere amd64 guests. `backroom doctor --config` fails `guest-arch` for a mismatch.

## What works

| Operation | Status |
| --- | --- |
| `up`, `down`, `status`, `ls` | works |
| `exec` (buffered and streaming), stdin, `--tty`, `cp`, `run` | works, through the guest agent |
| `screenshot` | works (`controlvm screenshotpng`) |
| `input key`, `input type` | works (`controlvm keyboardputscancode`) |
| `input click`, `input move` | not supported: exits 1 with `not_supported` |
| `snapshot`, `restore`, `branch` | works; a branch is a full copy, see below |
| `ports` | works, TCP and UDP, NAT port forwards bound to `127.0.0.1` |
| `mounts` | `mode: copy` only; a `mode: share` mount is refused at `up` with `not_supported` |
| `display` | not supported: a size or `scale: 2` is refused at `up` with `not_supported` |
| `provision`, `network.mode`, `stop_timeout` | works |
| `pause`, `resume` | not available: exits 2 with `not_implemented` |
| `pause --save`, `down --keep` | not supported: exits 1 with `not_supported` |

## How it works

- Each VM is registered in VirtualBox as `backroom-<name>`, with its files under `<state dir>/virtualbox/<name>/` (`vm.json`, `disk.<fmt>`, `vbox/`). `up` starts it with `--type headless`, so no window opens and no host focus is taken. backroom never touches a VirtualBox VM whose name does not start with `backroom-`.
- The disk is a full copy of the image's base disk made with `VBoxManage clonemedium`. `resources.disk` is not applied: the guest sees the base disk's size.
- The guest agent rides on COM1, which VirtualBox exposes to the host as a unix socket `<state dir>/virtualbox/<name>/agent.sock` (a named pipe `\\.\pipe\backroom-virtualbox-<name>` on Windows). No Guest Additions and no guest network are needed for `exec`, `cp` or `provision`. Keep the state directory path short: unix socket paths are limited to about 100 characters.
- A VM gets one NAT adapter, or none with `network.mode: none`. `ports` become NAT port forward rules `bk0`, `bk1`, ... on `127.0.0.1`.
- Arm64 guests and Windows guests use EFI (Windows also gets a TPM 2.0); amd64 Linux guests use BIOS.
- Every guest's hardware clock is on UTC (`--rtc-use-utc on`). For a Linux guest, see [Linux guest clock](#linux-guest-clock). For a Windows guest, see [Guest clock](../images/windows-amd64.md#guest-clock); that one has not been measured on a live VirtualBox.
- `snapshot` uses VirtualBox snapshots of a stopped VM, which hold disk state only. `restore` goes back to one and keeps it; `snapshot rm` merges it away. `branch` runs `clonevm` for the current state: a full copy with its own disk and no snapshots, not a copy-on-write layer, so a branch costs the disk's size.
- `down` powers the VM off, unregisters it and deletes its files. With `stop_timeout` it sends the ACPI power button first and waits that long.
- `up` waits for the guest agent for 2 minutes by default, and for 10 minutes for a Windows guest. Set `BACKROOM_BOOT_TIMEOUT` (a Go duration such as `20m`) to change the wait.

## Linux guest clock

A Linux guest shows the same moment as its host, whatever time zone the host is in. Linux reads the hardware clock as UTC by default, and backroom puts that clock on UTC on every VirtualBox version. VirtualBox 7.1 and newer do the same for a Linux guest on their own. VirtualBox 7.0 uses the host's local time instead, so a guest booted there by an earlier version of backroom was off by the host's UTC offset.

Measured on a Linux host with KVM, with the [amd64 disk image](../images/linux-amd64-disk.md) as a `vdi` and `network.mode: none`. Each value is the guest's clock against the host's right after `up`:

| VirtualBox | Host time zone | Earlier version | This version |
| --- | --- | --- | --- |
| 7.0.22 | UTC-5 | 18,002.1 s behind | 0.9 s behind |
| 7.0.22 | UTC+9 | 32,398.5 s ahead | 0.9 s behind |
| 7.2.24 | UTC-5 | 1.4 s behind | 1.5 s behind |
| 7.2.24 | UTC+9 | 0.9 s behind | 0.8 s behind |

A VM keeps the clock setting from `up`. A guest that an earlier version of backroom made, and a branch of it, keeps the old clock until `down` and `up`.

## Limits

- Pointer input has no `VBoxManage` command, and the alternatives would use the host's own pointer. `input click` and `input move` fail with exit code 1 and the code `not_supported`.
- A `mode: share` mount needs Guest Additions in the image; use `mode: copy`.
- No copy-on-write disk and no resize. Both are tracked as follow-up issues.
- A Windows guest's COM1 loses a request over about 4 KB. backroom sends files to it in 2 KB pieces and waits for the guest to confirm each one, so `cp` and `mode: copy` mounts deliver files of any size, slowly: about 5 KB/s into a Windows 11 guest and 1 KB/s out of it, measured on a Linux host. Put large data in the image, or fetch it from inside the guest.
- `exec` on a Windows guest refuses a request over about 3.8 KB (the command, its arguments and its environment together) with an error that names the limit. Put a long script in a file and `cp` it in.
- A guest takes one command at a time. A second `exec` or `cp` to the same guest waits up to a minute for its turn, then fails with `guest agent did not answer in 1m0s, so the request was not sent`. Nothing ran, so you can run it again once the first command ends.

## Verifying on your host

`up` with a copy mount, `exec`, and `cp` in both directions ran on VirtualBox 7.2 on a Linux host, with a Windows 11 amd64 guest. `up`, `exec` and `down` ran on VirtualBox 7.0.22 and 7.2.24 on a Linux host, with an amd64 Linux guest. Those VirtualBoxes were builds that use KVM in place of VirtualBox's own kernel driver. Everything else on this page, macOS and Windows hosts included, has run only against a fake `VBoxManage`.

With VirtualBox 7 installed and an image whose manifest has `disk_format` set to `vmdk` and the agent on `ttyS0`:

```sh
backroom doctor
backroom image import ./bundle.tar.gz demo:1
backroom doctor --config backroom.yaml        # backend: virtualbox
backroom up --config backroom.yaml
backroom exec demo -- uname -a
backroom screenshot demo --file shot.png
backroom input type demo "echo hi" && backroom input key demo enter
backroom down demo
```

If `up` fails inside VirtualBox, `VBoxManage list vms` and `VBoxManage showvminfo backroom-<name>` show what backroom created.
