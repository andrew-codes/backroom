---
title: VMware
order: 7
---

# VMware

The `vmware` backend runs guests on VMware Fusion (macOS) or VMware Workstation (Windows and Linux) through `vmrun`. Like `virtualbox`, it is a fallback for hosts where the native hypervisor is not available, and it is never a default. Pick it with `backend: vmware` in `backroom.yaml`.

This backend was written against the `vmrun` documentation and a fake command runner. VMware Workstation Pro on Linux started a Windows guest from it once, but the guest agent did not answer. No run has reached a guest yet, see [Verifying on your host](#verifying-on-your-host).

## Requirements

- VMware Fusion 13 or newer, or VMware Workstation Pro 17 or newer. VMware Player has no snapshot or clone commands and is not supported. `vmrun` is looked up in `BACKROOM_VMRUN`, then on `PATH`, then in the install location (`/Applications/VMware Fusion.app/Contents/Library/vmrun` on macOS, `C:\Program Files (x86)\VMware\VMware Workstation` on Windows). Download VMware Fusion or Workstation Pro from [the VMware product page](https://www.vmware.com/products/desktop-hypervisor/workstation-and-fusion). The Homebrew cask and the winget package for them are gone.
- backroom passes `-T fusion` on macOS and `-T ws` elsewhere. Set `BACKROOM_VMWARE_PRODUCT` to `ws` or `fusion` to override.
- An [image](../images/index.md) with a single-file `vmdk` disk (`disk_format: vmdk`) that runs the backroom guest agent on the first serial port (`ttyS0` on Linux, COM1 on Windows). Convert a disk with `qemu-img convert -O vmdk -o subformat=monolithicSparse disk.qcow2 disk.vmdk`.
- A guest of the host's own architecture, as on VirtualBox.

## What works

| Operation | Status |
| --- | --- |
| `up`, `down`, `status`, `ls` | works |
| `exec` (buffered and streaming), stdin, `--tty`, `cp`, `run` | works, through the guest agent |
| `snapshot`, `restore`, `branch` | works; a branch is a full clone |
| `mounts` | `mode: copy` only; a `mode: share` mount is refused with `not_supported` |
| `provision`, `network.mode`, `stop_timeout` | works; `stop_timeout` needs VMware Tools in the guest, else the VM is forced off when the time ends |
| `screenshot` | not supported: exits 1 with `not_supported` |
| `input` | not supported: exits 1 with `not_supported` |
| `ports` | not supported: a definition with `ports` is refused at `up` with `not_supported` |
| `display` | not supported: a size or `scale: 2` is refused at `up` with `not_supported` |
| `pause`, `resume` | not implemented: exits 2 with `not_implemented` |
| `pause --save`, `down --keep` | not supported: exits 1 with `not_supported` |

## How it works

- Each VM is a `.vmx` file that backroom writes to `<state dir>/vmware/<name>/<name>.vmx`, with display name `backroom-<name>`. `up` runs `vmrun start ... nogui`, so no window opens and no host focus is taken. A VM is running when `vmrun list` names its `.vmx`.
- The disk is a plain copy of the image's base disk (`disk.vmdk`). `resources.disk` is not applied.
- The agent rides on COM1, which the `.vmx` wires to a serial pipe in server mode: a unix socket `<state dir>/vmware/<name>/agent.sock`, or the named pipe `\\.\pipe\backroom-vmware-<name>` on Windows. No VMware Tools and no guest network are needed for `exec`, `cp` or `provision`.
- A VM gets one NAT adapter, or none with `network.mode: none`. Arm64 guests and Windows guests use EFI; arm64 guests use an NVMe disk and the others SATA.
- Every guest's hardware clock is on UTC (`rtc.diffFromUTC = "0"`). Without that line, VMware starts the clock of a new VM on the host's local time, as its [timekeeping paper](https://www.vmware.com/docs/vmware_timekeeping) says. Linux reads the clock as UTC by default, so a Linux guest shows the same moment as its host in any time zone. For a Windows guest, see [Guest clock](../images/windows-amd64.md#guest-clock). backroom writes the setting, but no guest clock has been measured on a live VMware.
- A VM keeps the clock setting from `up`. A guest that an earlier version of backroom made, and a branch of it, keeps the old clock until `down` and `up`.
- `snapshot`, `restore` and `snapshot rm` use `vmrun snapshot`, `revertToSnapshot` and `deleteSnapshot` on a stopped VM. `branch` runs `vmrun clone ... full`.
- `up` waits for the guest agent for 2 minutes by default, and for 10 minutes for a Windows guest. Set `BACKROOM_BOOT_TIMEOUT` (a Go duration such as `20m`) to change the wait.
- VMware's serial pipe takes one connection at a time. `up` keeps the same one until the guest answers. A second command waits up to a minute for its turn, then fails without running.
- `down` powers the VM off with `vmrun stop hard` and deletes it with `vmrun deleteVM`.

## Limits

These are the reasons the unsupported operations fail:

- `screenshot`: `vmrun captureScreen` needs VMware Tools and a guest user's password, which backroom never holds.
- `input`: `vmrun` has no keyboard or pointer command.
- `ports`: forwards are global settings of the host's NAT service, not per VM, and `vmrun` cannot set them.
- `display`: backroom sets no screen size, so the guest's firmware and display driver pick it.
- `mode: share` mounts need VMware Tools (`vmhgfs-fuse`) in the image.

If `up` or `exec` gives up before the guest reads its serial port, VMware can keep that connection and refuse every later one. The error then names `connection refused`. Run `backroom down` and `backroom up` to get a new port.

A Windows guest has two more limits, because its COM1 loses a request over about 4 KB:

- backroom sends files to it in 2 KB pieces and waits for the guest to confirm each one, so `cp` and `mode: copy` mounts are slow. The speed on VMware has not been measured; [VirtualBox](virtualbox.md#limits) carries about 5 KB/s. Put large data in the image, or fetch it from inside the guest.
- `exec` refuses a request over about 3.8 KB (the command, its arguments and its environment together) with an error that names the limit. Put a long script in a file and `cp` it in.

A VNC based screenshot and input path is a follow-up issue. Use `virtualbox` or `qemu` when you need those.

## Verifying on your host

No guest has answered on a real VMware yet. With Fusion or Workstation installed and a `vmdk` image:

```sh
backroom doctor
backroom image import ./bundle.tar.gz demo:1
backroom doctor --config backroom.yaml        # backend: vmware
backroom up --config backroom.yaml
backroom exec demo -- uname -a
backroom down demo
```

The generated `.vmx` is in `<state dir>/vmware/<name>/<name>.vmx`; open it in VMware if a VM does not boot.
