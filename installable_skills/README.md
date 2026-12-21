# Installable agent guides for backroom

These guides teach a coding agent how to use backroom, the CLI that defines and controls ephemeral local VMs. They are for agents that run backroom, not for people changing backroom itself. Contributors read `agent-docs/`. Humans read `docs/`.

## Start here

| I want to... | Guide | Skill file |
| --- | --- | --- |
| Run and drive a desktop app in a throwaway guest without taking my focus | `test-desktop-app` | [SKILL.md](test-desktop-app/SKILL.md) |
| Run several guests at once and keep them from colliding | `parallel-guests` | [SKILL.md](parallel-guests/SKILL.md) |
| Delete every guest and snapshot, and stop leaks | `teardown` | [SKILL.md](teardown/SKILL.md) |
| Write or fix a `backroom.yaml` | `author-config` | [SKILL.md](author-config/SKILL.md) |

An index for language models is in [`llms.txt`](../llms.txt).

## Install

Each folder is one self-contained skill: only that folder is copied when you install it, so a `SKILL.md` never points at a file outside its own folder. Install them with the [`skills`](https://github.com/vercel-labs/skills) package:

```sh
npx skills add andrew-codes/backroom --skill backroom-test-desktop-app
```

Run `npx skills add andrew-codes/backroom --list` to see all four (`backroom-test-desktop-app`, `backroom-parallel-guests`, `backroom-teardown`, `backroom-author-config`). Or copy a folder by hand:

```sh
cp -R installable_skills/test-desktop-app ~/.claude/skills/backroom-test-desktop-app
```

Each `SKILL.md` has `name` and `description` front matter, so any agent that reads that format can load it. The table below is the repo-level record of verification.

## What works today

| Host | Guests | Backend |
| --- | --- | --- |
| macOS, Apple silicon | macOS, arm64 Linux | Apple Virtualization (`vz`, the default) |
| macOS, Apple silicon | arm64 Linux, Windows 11 ARM64 | QEMU (`backend: qemu`) |
| macOS, Apple silicon | Linux that boots its disk under UEFI | UTM (`backend: utm`, run on UTM 5.0.9 on 2026-12-04; qcow2 drive growth not yet verified) |
| Linux | amd64 and arm64 Linux, Windows 11 amd64 | QEMU |
| Windows | Windows and Linux, x86-64 | Hyper-V |
| Windows | Linux, host architecture | WSL 2 (`backend: wsl2`), headless with no display: no `screenshot` or `input` |
| macOS, Apple silicon | Linux guests from an OCI image | Apple's `container` tool (`backend: container`), no `screenshot` or `input`; not run live for this table |
| Linux with KVM | Linux of the host's architecture | Firecracker (`backend: firecracker`), headless: no `screenshot`, `input` or share mounts; not run live for this table |
| Any | Guests from a vdi, vmdk or vhd image | VirtualBox (`backend: virtualbox`), not yet run on a live host |
| Any | Guests from a single-file vmdk image | VMware Fusion or Workstation (`backend: vmware`), not yet run on a live host |
| any | amd64 Linux and Windows 11 disk images (and arm64 on libvirt) on a Proxmox or libvirt host you reach over the network | `proxmox`, `libvirt` (`backend: proxmox` or `libvirt`, settings from the environment) |

Known limits: backroom ships no images (you build or import them); `cp` works on every backend except `vz`, and is slow on `hyperv` (a few hundred bytes per second); at most two macOS guests run at once; Hyper-V pointer input is not in CI and was checked live on a Windows 11 guest's sign-in screen; Hyper-V keyboard input is tested in CI; Hyper-V snapshots passed 20 of 20 steps on a real Windows host, without reading the data back after a restore; Hyper-V share mounts ran once with the amd64 Linux image on a Windows 11 PC with Hyper-V (2026-12-20), and CI does not exercise them. The disk-backed image from `make linux-arm64-disk-image` is checked by the Go tests `TestVZLinuxDiskIntegration` and `TestE2EArm64DiskImageStateOnQEMU`, which skip without their image variable. The rest comes from `docs/`.

## Verified on

Each row is one guide on one host and guest. Only a pasted run of `scripts/verify-guides-windows.sh` (or a live run) moves a row off `not yet verified`. No Windows row is fully verified: each lists the steps the script skips, with the reason (`verified except:` when every other check passed, `partial:` with counts otherwise).

| Guide | Host | Guest | Backend | Result | Date | backroom version |
| --- | --- | --- | --- | --- | --- | --- |
| test-desktop-app | macOS, Apple silicon | Windows 11 ARM64 (10.0.26300.9457, `images/windows-arm64`) | `qemu` | verified except: `input type` and `click` (not verified, they change the guest app) and `xcalc`, `runuser`, `mount -t virtiofs` (Unix-only); every other check passed, including `input key shift+home` | 2026-12-02 | - |
| parallel-guests | macOS, Apple silicon | Windows 11 ARM64 (10.0.26300.9457, `images/windows-arm64`) | `qemu` | partial: 4 passed, 0 failed, 1 skipped, not verified (`snapshot create`, `branch`, `restore` stop the guest) | 2026-12-01 | - |
| teardown | macOS, Apple silicon | Windows 11 ARM64 (10.0.26300.9457, `images/windows-arm64`) | `qemu` | partial: 3 passed, 0 failed, 1 skipped, not verified (`down <name>`, `snapshot rm`, `reap` delete the guest or its snapshots) | 2026-12-01 | - |
| author-config | macOS, Apple silicon | Windows 11 ARM64 (10.0.26300.9457, `images/windows-arm64`) | `qemu` | verified except: `provision` with `shell: cmd` or `powershell`, and `mount` mode, `ports`, `display`, `ready` (not verified, they need a new VM definition); every other check passed, including `exec --env` and `exec --dir` | 2026-12-02 | - |

The `backroom version` was not recorded in the pasted output. The test-desktop-app and author-config rows are from a rerun of `scripts/verify-guides-windows.sh -c backroom.yaml win-test` on the Apple silicon Mac (QEMU, hvf) against Windows 10.0.26300.9457, dated 2026-12-02 (UTC; the run was the evening of 2026-12-01 EST). The captain reported that all checks passed; the earlier `input key`, `exec --env` and `exec --dir` failures now pass. The parallel-guests and teardown rows are from the 2026-12-01 run.

To record a run, replace `not yet verified` with `pass`, or `fail: <step>` with the failing step, and fill the date and `backroom version`. Add a row per new host, guest and backend (macOS guests and Hyper-V are still unrun). A `SKIP` in the script output is not a pass: write the skipped steps in the Result cell.

### Check a Windows guest

Run this on the host, after `backroom up` has booted the guest (here `win-test`):

```sh
scripts/verify-guides-windows.sh -b bin/backroom -c backroom.yaml win-test
```

It runs the Windows-applicable commands of every guide and prints `PASS`, `FAIL` or `SKIP` per step and per guide. It never stops or deletes the guest, and it removes its scratch directory. Leave `-c` out to skip the host-side `config validate`, `doctor --config` and the `run` check (which boots a second guest).

### Windows guests

Most commands in the guides run in a Linux guest. On a Windows guest:

- Works: `up`, `exec` (flags such as `--env` and `--dir` go before the VM name, with `cmd /c ...` or `powershell -NoProfile -Command ...`), `cp`, `screenshot`, `input`, `ls`, `down`, copy mounts, `snapshot`, `branch`, `run`, `--env`, `--dir`.
- Unix-only, do not run in a Windows guest: `sh -c`, `nohup ... &`, `runuser`, `grep`, `mount`, `make` and the `xcalc` example. Use `cmd` or PowerShell. There is no `sh`, `git` or `curl` by default (`curl.exe` and `tar.exe` ship with Windows 11).
- Rejected: `--user` and `user:` (Windows guests run as the agent's own account), `mode: share` mounts and `owner`.

## Every guide starts the same way

Run `backroom doctor` first. It changes nothing and exits 0 when at least one backend is ready. Use `--output toon` for anything you parse, and read `exit_code` from `exec` and `run` results.
