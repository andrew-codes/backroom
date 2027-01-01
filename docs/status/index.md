---
title: What works today
order: 8
---

# What works today

backroom is early. **Supported** means the combination is built and covered by automated tests. **Verified** means it has also been run on a real host, and the cell gives the date, the release or commit, and how it ran. A run proves what it names, not every command. The [backends page](../backends/index.md) lists the commands each backend has.

`*` marks the default backend of a host.

## macOS, Apple silicon

| Backend | Guest | Supported | Verified |
| --- | --- | --- | --- |
| [`vz`](../backends/linux-on-macos.md)\* | arm64 Linux | Yes | 2026-12-27, commit [`3e993da`](https://github.com/andrew-codes/backroom/commit/3e993da9a410c9184372e27012e0b0993c573c90): `make test-vz-linux-integration`, `scripts/vz/verify-linux.sh` and `scripts/verify-save-state.sh` on macOS 27.3.1 |
| [`vz`](../backends/macos.md)\* | macOS | Yes | 2026-12-27, commit [`3e993da`](https://github.com/andrew-codes/backroom/commit/3e993da9a410c9184372e27012e0b0993c573c90): `scripts/vz/verify-local.sh` and `make test-vz-integration` on macOS 27.3.1 with a macOS 27.3.1 guest, covering `up`, `status`, `ls`, `exec`, `screenshot`, the two-guest limit and `down`. By hand the same day: mounts, `provision`, `display`, `pause`, [`pause --save`](../backends/pause-to-disk.md#what-was-verified), snapshot and branch. Also the same day, on the change that fixed black screenshots (commit not recorded): both runs again, and screenshots that show the desktop, also with the Mac locked, with its screen saver on, with its display asleep and for a guest started over SSH |
| [`qemu`](../images/windows-arm64.md) | Windows 11 ARM64 | Yes | 2026-12-02, commit [`5ad3ca0`](https://github.com/andrew-codes/backroom/commit/5ad3ca06e68046345c5c413e62395538519f680d) (release not recorded): `scripts/verify-guides-windows.sh` against a real guest, with the skipped steps listed under [Verified on](../../installable_skills/README.md#verified-on). 2026-12-25, commit [`a900ed9`](https://github.com/andrew-codes/backroom/commit/a900ed9b42ba1a95903723a05272c177cf8d90f6): `up` and `exec` on QEMU 11.2.0, on an image built with release 1.3.1 |
| [`qemu`](../backends/index.md) | arm64 Linux | Yes | 2026-12-27, commit [`3e993da`](https://github.com/andrew-codes/backroom/commit/3e993da9a410c9184372e27012e0b0993c573c90): `TestE2EArm64LinuxGuestOnQEMU` and `scripts/verify-save-state.sh` on QEMU 11.2.0 ([record](../backends/pause-to-disk.md#what-was-verified)). 2026-11-29, pull request [#100](https://github.com/andrew-codes/backroom/pull/100): `TestE2EArm64DiskImageStateOnQEMU`, covering `up`, `exec`, snapshot, restore and branch |
| [`libvirt`](../backends/libvirt.md) | arm64 Linux | Yes | 2026-11-29, commit [`fb2de01`](https://github.com/andrew-codes/backroom/commit/fb2de0135c405182e439b37d6f327eccdeff7804): `scripts/verify-remote-guest.sh` on a local libvirt session with libvirt 12.9 |
| [`utm`](../backends/utm.md) | Linux that boots its disk under UEFI | Yes | 2026-12-04, pull request [#159](https://github.com/andrew-codes/backroom/pull/159): `scripts/verify-utm.sh` on UTM 5.0.9 ([result](https://github.com/andrew-codes/backroom/issues/103)). Growing a qcow2 drive is not verified |
| [`container`](../backends/container.md) | Linux from an OCI image | Yes | No run on record |

## Windows, x64

| Backend | Guest | Supported | Verified |
| --- | --- | --- | --- |
| [`hyperv`](../backends/index.md#windows-hyper-v)\* | Windows 11 | Yes | 2026-12-20, release 1.3.0: the [Windows guide](../getting-started/windows.md) commands on a Windows 11 PC, with an Enterprise evaluation ISO |
| [`hyperv`](../backends/index.md#windows-hyper-v)\* | x86-64 Linux | Yes | 2026-12-22, commit [`41dc902`](https://github.com/andrew-codes/backroom/commit/41dc90201511a80c83e7cdc02d0be1194e281eae): the `hyperv` CI workflow boots a guest on a Windows runner. `ports` and share `mounts` ran once, on 2026-12-20 on a Windows 11 PC. The Linux steps of the Windows guide have not been run as written from start to finish |
| [`wsl2`](../backends/wsl2.md) | Linux of the host's architecture, no display | Yes | 2026-12-20, release 1.3.0: the Windows guide's WSL 2 steps (`up`, `exec`, `down`). 2026-12-16, release 1.2.1 at commit [`0f30f71`](https://github.com/andrew-codes/backroom/commit/0f30f71d2e71d1087e7507a04a44d0bdfc1546bc): the WSL 2 documentation steps and `ports` |

[winget](https://github.com/microsoft/winget-pkgs/tree/master/manifests/a/andrew-codes/backroom/1.3.1) lists backroom 1.3.1. Install it with `winget install --id andrew-codes.backroom --exact --source winget`.

Installing from the [Chocolatey community repository](https://community.chocolatey.org/packages/backroom) (`choco install backroom`) was run on 2026-12-24, release 1.3.0, on a GitHub-hosted Windows runner with an administrator account: `choco install backroom` from the public source, `backroom version` (printed 1.3.0), `choco uninstall backroom`, then a check that no `backroom` command, shim or `PATH` entry was left. The guide's Chocolatey lines have not been run as written on a Windows PC.

## Linux, x64 with KVM

| Backend | Guest | Supported | Verified |
| --- | --- | --- | --- |
| [`qemu`](../backends/index.md#linux-qemukvm)\* | amd64 Linux | Yes | 2026-12-24, commit [`fa7664b`](https://github.com/andrew-codes/backroom/commit/fa7664ba29c51f052fa4048b335c8521de224b3d): the `e2e (linux qemu)` CI job, which runs on every pull request |
| [`qemu`](../images/windows-amd64.md#run-it-with-the-qemu-driver)\* | Windows 11 amd64 | Yes | 2026-12-15, pull request [#171](https://github.com/andrew-codes/backroom/pull/171): a live guest ran `exec`, `cp`, snapshots, pause to disk, screenshot, input, mounts and ports |
| [`libvirt`](../backends/libvirt.md) | amd64 Linux, Windows 11 amd64 | Yes | 2026-12-21, pull request [#214](https://github.com/andrew-codes/backroom/pull/214): `scripts/verify-remote-guest.sh` on a local libvirt session, for both guests |
| [`virtualbox`](../backends/virtualbox.md) | Windows 11 amd64 | Yes | 2026-12-21, pull request [#220](https://github.com/andrew-codes/backroom/pull/220): `up`, a copy mount, `exec` and `cp` only, on a VirtualBox 7.2 build that uses KVM |
| [`virtualbox`](../backends/virtualbox.md) | amd64 Linux | Yes | 2026-12-29, pull request [#267](https://github.com/andrew-codes/backroom/pull/267): `up`, `exec` and `down` only, with the network off, on VirtualBox 7.0.22 and 7.2.24 builds that use KVM |
| [`firecracker`](../backends/firecracker.md) | Linux of the host's architecture, no display | Yes | No run on record |

## Other combinations

These are supported and have no run on record.

| Host | Backend | Guest | Supported | Verified |
| --- | --- | --- | --- | --- |
| Linux or macOS | [`libvirt`](../backends/libvirt.md) on a host over the network | amd64 and arm64 Linux, Windows 11 amd64 | Yes | No run on record |
| Linux | [`libvirt`](../backends/libvirt.md) | arm64 Linux | Yes | No run on record |
| Linux | [`qemu`](../backends/index.md#linux-qemukvm) | arm64 Linux | Yes | No run on record |
| Any | [`proxmox`](../backends/proxmox.md) | amd64 Linux, Windows 11 amd64 | Yes | No run on a Proxmox node |
| Any | [`virtualbox`](../backends/virtualbox.md) on macOS or Windows, or with an arm64 guest | Guests from a vdi, vmdk or vhd image | Yes | No run on record |
| Any | [`vmware`](../backends/vmware.md) | Guests from a single-file vmdk image | Yes | No run on record |

## Builds with no guide

Each release also has archives for Intel Macs, Windows on ARM and arm64 Linux. No getting-started guide covers them and no run on them is on record.

## Known limits

- backroom ships no images (you build or import them).
- `cp` works on every backend except `vz`, and is slow on `hyperv` (a few hundred bytes per second).
- At most two macOS guests run at once.
- On `vz`, [`pause --save` and `resume`](../backends/pause-to-disk.md#a-locked-mac) of a saved VM need the Mac's screen unlocked.
- Hyper-V pointer input is not in CI and was checked live on a Windows 11 guest's sign-in screen.
- Hyper-V keyboard input is tested in CI.
- Hyper-V snapshots passed 20 of 20 steps on a real Windows host, without reading the data back after a restore.
- Hyper-V share mounts ran once with the amd64 Linux image on a Windows 11 PC with Hyper-V (2026-12-20), and CI does not exercise them.
- The disk-backed image from `make linux-arm64-disk-image` is checked by the Go tests `TestVZLinuxDiskIntegration` and `TestE2EArm64DiskImageStateOnQEMU`, which skip without their image variable.

## Windows guests

Most commands in the [agent guides](../../installable_skills/README.md) run in a Linux guest. On a Windows guest:

- Works: `up`, `exec` (flags such as `--env` and `--dir` go before the VM name, with `cmd /c ...` or `powershell -NoProfile -Command ...`), `cp`, `screenshot`, `input`, `ls`, `down`, copy mounts, `snapshot`, `branch`, `run`, `--env`, `--dir`.
- Unix-only, do not run in a Windows guest: `sh -c`, `nohup ... &`, `runuser`, `grep`, `mount`, `make` and the `xcalc` example. Use `cmd` or PowerShell. There is no `sh`, `git` or `curl` by default (`curl.exe` and `tar.exe` ship with Windows 11).
- Rejected: `--user` and `user:` (Windows guests run as the agent's own account), `mode: share` mounts and `owner`.
