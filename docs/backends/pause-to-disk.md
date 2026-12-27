---
title: Pause to disk
order: 4
---

# Pause to disk

`backroom pause --save` writes a running VM's memory to disk and stops it. The VM then survives a host reboot, `backroom` being upgraded, or the process that owns the guest dying. It does not survive a plain `down`: `down` deletes the VM, its disk and everything with it, and a saved state is only valid for that VM's disk. [`down --keep`](#keeping-a-vm-with-down---keep) stops a VM and keeps it. `resume` (or `up`) starts it again where it left off, with every guest process still running. A plain [`pause`](pause-display.md) keeps the memory in the host process and loses it with the process.

```sh
backroom up                    # boot and prepare the guest
backroom exec demo -- ./warm-up.sh
backroom pause --save          # demo: saved
# ... reboot the host, or close the terminal, or wait a week ...
backroom resume                # demo: running, where it was
```

The VM's state is `saved`. It has no process and holds no host memory, only the memory file (about the size of the memory the guest actually used) next to the VM's disk.

## What works where

| Driver | `pause --save` | How |
| --- | --- | --- |
| `vz` (Apple silicon, macOS 14 or newer; Linux and macOS guests) | yes | The Virtualization framework's `saveMachineState` and `restoreMachineState`. The per-VM host process writes `saved/state` and exits. |
| `qemu` (Linux and macOS hosts, every guest) | yes | A QMP `migrate` to a file (QEMU 8.2 and newer, `exec:cat` before), then a start with `-incoming`. |
| `hyperv` (Windows hosts) | yes, without share mounts | `Save-VM`, which leaves the VM in Hyper-V's `Saved` state, and `Start-VM`. Run on a live Windows 11 Hyper-V host; see [what was verified](#what-was-verified). |
| `firecracker`, `container`, `utm`, `virtualbox`, `vmware`, `wsl2`, `proxmox`, `libvirt` | no | `pause --save` fails with the `not_supported` error. Planned: [firecracker](https://github.com/andrew-codes/backroom/issues/108), [utm, virtualbox and vmware](https://github.com/andrew-codes/backroom/issues/109), [proxmox and libvirt](https://github.com/andrew-codes/backroom/issues/110). |

`backroom doctor` has an optional `save-state` check for `vz` and `qemu`: it says whether this host can do it, and, for QEMU, whether the installed version saves straight to a file.

## Commands

| Command | On a saved VM |
| --- | --- |
| `pause --save [name]` | Saves a running (or paused) VM. A VM that is already saved is left alone. If saving fails the VM keeps running and the error says why. |
| `resume [name]`, `up [name]` | Start it again from the saved state, after checking that it still matches (below). They wait for the guest agent like any start. |
| `up --fresh [name]` | Discard the saved memory and boot the VM from its disk. Like every stop in backroom this is a power cut for the guest, which does not get to flush, so run `sync` in it before `pause --save` when you may want to boot its disk afterwards. |
| `status`, `ls` | Show `saved`. |
| `exec`, `cp`, `input`, `screenshot`, `pause` | Fail with the `saved` error (exit 1), which names `backroom resume`; on `hyperv`, `pause` fails with code `error` (`vm "<name>" is not running`) instead. |
| `snapshot`, `restore`, `branch` | Fail with the `saved` error, since they change the disk the memory belongs to. Pass `--stop` to discard the memory first. |
| `down` | Deletes the VM and its saved state. |
| `down --keep` | Leaves it as it is (see below). |

## Keeping a VM with `down --keep`

`backroom down --keep [name]` stops a running or paused VM the way `pause --save` does and does not delete it. Use it to free the host process (or to end a session) and come back later. It works wherever `pause --save` does (`vz`, `qemu`, `hyperv`); any other driver fails with `not_supported` and leaves the VM alone.

```sh
backroom down --keep           # demo: kept, saved
backroom ls                    # demo   saved
backroom resume                # demo: running, where it was
```

| What | While the VM is kept |
| --- | --- |
| Name | Stays taken. `up` with that name, `up demo` and `resume` all resume the kept VM and never make a second one. `branch` onto the name fails with `exists`, and the message says it is a kept VM and names `resume` and `down` |
| Disk and saved memory | Stay next to each other in the VM's directory until `resume`, `up --fresh` or `down` |
| Ports | Not held: nothing runs for the VM. They are bound again at `resume`, which fails like any start if another process took a port meanwhile |
| `ls`, `status` | `saved`. A kept VM is a saved VM, there is no separate state |
| `exec`, `snapshot`, `restore`, `branch` of it | Refused with `saved`, as for any saved VM |
| `resume`, `up` | Start it from the saved state, after the checks below; a mismatch is `saved_stale` and the VM stays kept |
| `up --fresh` | Discards the memory and boots the disk; the VM stays |
| `down` (no `--keep`) | Deletes the VM, its disk and the saved state |
| `down --keep` again | Does nothing. A stopped VM is left stopped; there is no memory to save |

`stop_timeout` is not used by `--keep`: nothing is shut down, the memory is written. If the save fails (for example a mounted share on `qemu`) the VM keeps running and the error says why, as for `pause --save`.

## When a saved state is refused

A guest's memory only fits the exact disk, firmware and machine it came from. Before `resume` or `up` starts anything, backroom checks that none of them changed, and refuses with the `saved_stale` error (exit 1) when one did. The saved state is kept, never deleted behind your back, and the error names every reason:

```text
error: saved state does not match the vm: "demo": disk.qcow2 changed since it was saved (restored, snapshotted or written); the saved state was kept and not used; run `backroom up --fresh demo` to discard it and boot the VM from its disk
```

| What changed since the save | Result |
| --- | --- |
| The VM's disk, UEFI variables, auxiliary storage, TPM state or boot files were written, restored or replaced | `saved_stale` |
| On `qemu` and `hyperv`, the image the disk is layered on was replaced (`image import` over the same name) | `saved_stale` |
| The machine settings (CPUs, memory, devices, display, switch) differ, or QEMU was upgraded | `saved_stale` |
| A `snapshot`, `restore` or `branch` was tried | refused with `saved`; nothing changed |
| `backroom.yaml` was edited | nothing: a definition is read when the VM is created, so an existing VM is unaffected. Remake the VM with `down` and `up`, which also deletes its saved state |
| The state file is missing, or its manifest is damaged or from another driver | `saved_stale` (`vz`, `qemu`, `hyperv`) |
| A state left by a save that was interrupted, or a missing manifest (`vz` and `qemu`) | ignored and removed; the VM boots from its disk |

On `vz`, a state that the macOS framework itself refuses to restore (another macOS version) fails the start with the framework's error and keeps the state. A locked screen fails it too; see [A locked Mac](#a-locked-mac). On `hyperv`, a `Saved` VM that backroom did not save (`Save-VM` by hand, or Hyper-V Manager) is refused the same way, since backroom cannot tell its disk is unchanged.

Once a state is restored it is spent: the manifest is removed before the guest runs again, so no state ever points at a disk the guest has since written to.

### A locked Mac

On `vz`, unlock the Mac's screen before you save a VM and before you start it again. macOS encrypts a saved state with a key in the Secure Enclave, and withholds that key while the screen is locked. backroom then tells you to unlock the screen. The Secure Enclave's own error, `-25308`, appears only in the Mac's system log.

| Command | Error on a locked Mac | What backroom keeps |
| --- | --- | --- |
| `pause --save`, `down --keep` | `failed to save with error “permission denied”` | The VM, still running |
| `resume`, `up` on a saved VM | `failed to restore with error “permission denied”` | The saved state |

If you see one of these errors, unlock the screen, then run the command again. A retry fails the same way until the screen is unlocked. Not every lock blocks it. On one Mac the save worked with the screen locked, and only `resume` failed. On another, with macOS 27.3.1, both still worked 20 minutes after the screen saver locked the screen. A Mac that runs unattended, such as a CI runner, must stay unlocked while it saves and resumes guests.

A damaged state, or one from another machine setup, fails with `failed to restore with error “invalid argument”` instead. Unlocking the screen does not help there; `backroom up --fresh` boots the VM from its disk.

## What the guest sees

- The guest clock continues from the moment it was saved, so left alone it would run behind real time by however long the VM was saved. `resume` and `up` therefore set it to the host's time through the guest agent once the agent answers (`date -s @<seconds>` on a Linux guest, with the host's time rounded to the nearest second, `Set-Date` on a Windows one), on `vz` and `qemu`, and for a Linux guest on `hyperv`. It needs no time service in the image. PowerShell takes several seconds to start in a Windows guest, so `resume` waits for it, and the guest asks for the host's time only once PowerShell runs. On `hyperv`, Hyper-V's time synchronization service sets a Windows guest's clock, so backroom does not. If the clock cannot be set (no `date` that accepts `-s`, or an agent that does not answer within a minute) backroom prints a warning and the start still succeeds, with the clock behind. backroom does not step a macOS guest on `vz`. Its clock was about 24 seconds behind right after a `resume` from a 23-second save, and the guest corrected it by itself within 5 seconds. A plain boot is not stepped, only a restore. For a `pause` without `--save`, see [Pause, resume and display](pause-display.md#the-guest-clock-after-a-pause).
- Network connections the guest had are gone. On `vz` and `hyperv` the guest keeps its address; if the host's NAT network changed (after a reboot) it needs a new lease.
- `ports` forwards are bound by the host again at `resume`.
- `mounts` in copy mode and `provision` steps do not run again; they are in the saved memory.

## Limits

- `qemu`: a host folder (share mode `mounts`) that the guest has mounted blocks the migration. QEMU says so, `pause --save` fails with a hint, and the guest keeps running. Use a copy mode mount, or `pause` without `--save`.
- `vz`: a virtio-fs share (a Linux guest's share mode `mounts`) that the guest had mounted may show stale directory entries after `resume`, because the host side of the share is made again. Unmount and mount it again in the guest (`umount /mnt/share; mount -t virtiofs backroom /mnt/share`).
- `vz`: saving a VM and starting it again both need the Mac's screen unlocked. See [A locked Mac](#a-locked-mac).
- `hyperv`: a VM with share mode `mounts` cannot be saved (`not_supported`): the guest mounted them with a throwaway password that backroom never keeps, so they would not work after a restore.
- `vz` and `qemu` on macOS cannot restore a state saved by a different macOS or QEMU version; the state is refused or the framework fails the start, and `up --fresh` boots the disk.
- A saved VM keeps its memory file on disk until `resume`, `up --fresh` or `down`.

## What was verified

| Host | Guest | Result |
| --- | --- | --- |
| macOS 27, Apple silicon | arm64 Linux image on `vz` | Live: marker and a background process survived `pause --save` and `resume`; a touched boot file was refused with `saved_stale` and `up --fresh` booted fresh; `kill -9` of the host process of a running VM lost its memory and `up` booted fresh; a saved VM refused `snapshot`; a virtio-fs share did not prevent a save, and needed a remount in the guest afterwards |
| macOS 27, Apple silicon, QEMU 11.1.3 with `hvf` | arm64 Linux image on `qemu` | The same, plus a 9p share mounted in the guest made the save fail cleanly while the guest kept running |
| macOS 27, Apple silicon, QEMU with `hvf` | Windows 11 ARM64 image on `qemu` (no TPM under `hvf`) | Live, 2026-12-02: `scripts/verify-save-state.sh -g windows` passed every step |
| Ubuntu 24.04.5 amd64, KVM, 2026-12-14 | amd64 Linux disk image on `qemu` with KVM | Live: `scripts/verify-save-state.sh` passed every check on the disk image, 30 of 30 in 38 s, on the host described in [Check 3 of the verification runbook](../images/verification-runbook.md#check-3-ubuntu-2404-amd64-host-with-kvm) ([tracking](https://github.com/andrew-codes/backroom/issues/111)) |
| Ubuntu 24.04 amd64, KVM, QEMU 11.1.2, 2026-12-21 | Windows 11 amd64 image on `qemu` | Live: `scripts/verify-save-state.sh -g windows` passed every check. The guest clock was 0.2 seconds behind the host's after `resume` |
| Windows 11 PC with Hyper-V, 2026-12-21 | Windows 11 amd64 image on `hyperv` | Live: the guest clock was at most 0.34 seconds behind after `resume`, with no clock step from backroom, after `pause --save` and a plain `pause` |
| macOS 27.3.1, Apple silicon, 2026-12-27 | arm64 Linux image on `vz`, and on `qemu` 11.2.0 with `hvf` | Live: `scripts/verify-save-state.sh` passed every check on both |
| macOS 27.3.1, Apple silicon, 2026-12-27 | macOS 27.3.1 guest on `vz` | Live, by hand: a background process and the boot time survived `pause --save` and `resume`; `exec` and `snapshot` were refused with `saved`; `down --keep` then `up` continued the guest; a touched `aux.img` was refused with `saved_stale` and `up --fresh` booted fresh. `scripts/verify-save-state.sh` does not support a macOS guest |
| Windows 11 VM with nested Hyper-V, 2026-12-16 | amd64 Linux disk image and Windows 11 image on `hyperv` | Live: the PowerShell steps below passed on both: `pause --save`, `exec` and `snapshot` refused with `saved`, `resume` brought back the marker, `down --keep`, a touched `disk.vhdx` refused with `saved_stale` and `up --fresh` booted fresh, a share refused with `not_supported`, and the port forward worked again after `resume` |
| macOS 27, Apple silicon, 2026-12-02 | arm64 Linux disk image on `vz`, and on `qemu` 11.1.3 with `hvf` | `down --keep`: `scripts/verify-save-state.sh` passed every check on both, including the new `down --keep` step (VM `saved` in `ls`, no process, a repeat `down --keep` a no-op, `exec` and `branch` refused with `saved`, `resume` brought back the marker and the background process). The host port forward was bound while running and released after `down --keep` on both |
| Every driver | | The guest clock step after a restore is covered by unit tests with fake agents (success, an agent that never answers, a failing exec: warns and the start succeeds). `scripts/verify-save-state.sh` checks it live (see below) |

`scripts/verify-save-state.sh -c backroom.yaml` runs the whole round trip (including `down --keep` and a resume) against the real binary on the host you run it on and prints PASS or FAIL per check. Among them: the guest clock after `resume` is within a few seconds of the host's (`-s SECONDS` sets the allowed difference, 5 by default), which only holds if the clock was stepped, since the guest was saved for longer than that. Run it with a definition for each driver you care about:

```sh
make build
export PATH="$PWD/bin:$PATH"
scripts/verify-save-state.sh -c backroom.yaml
```

### A Windows guest on a Mac

The script works the same against a Windows guest. It detects one (`cmd /c ver` answers) or takes `-g windows`. Windows has no memory-only file, so it plants its marker as the command line of a background PowerShell; the power cut of `up --fresh` takes that process away, which shows the memory is gone. A Windows guest on a Mac runs [without a TPM](../images/windows-arm64.md#no-tpm-on-a-mac), so its saved-state manifest fingerprints the overlay disk, the image disk and the UEFI variable store, and the TPM state only on a host where the guest has one. It needs the image imported as `win11-arm64` ([build it](../images/windows-arm64.md)) and this `backroom.yaml` in a scratch directory (the script deletes the VM it names at the start and the end):

```yaml
version: 1
name: win-save
backend: qemu
image:
  name: win11-arm64
  tag: "1"
resources:
  cpus: 4
  memory: 8GiB
  disk: 64GiB
```

```sh
/path/to/backroom/scripts/verify-save-state.sh -b /path/to/backroom/bin/backroom -g windows
```

The guest takes minutes to boot, and `pause --save` writes about the memory the guest used.

For Hyper-V, in PowerShell with a definition in the current directory:

```powershell
backroom up
backroom exec demo -- sh -c 'echo marker > /tmp/m; nohup sleep 100000 >/dev/null 2>&1 &'
backroom pause --save                 # demo: saved; (Get-VM backroom-demo).State is Saved
backroom exec demo -- true            # fails with code saved
backroom resume                       # demo: running
backroom exec demo -- cat /tmp/m      # marker
backroom pause --save
(Get-Item "$env:APPDATA\backroom\vms\demo\disk.vhdx").LastWriteTime = Get-Date   # stands in for any write to the disk
backroom resume                       # fails with code saved_stale
backroom up --fresh                   # boots from the disk
backroom down
```
