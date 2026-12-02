# 0038 - Pause to disk

Status: accepted (captain intent for issue 76). Adds to 0029, which left saving to disk as a sub-issue.

## Verb and states

- `backroom pause --save [name]` writes the VM's memory and device state to disk and stops the VM. State `saved` (`backend.StateSaved`) is a VM with no process whose memory is on disk. `status` and `ls` show it.
- `backroom resume [name]` and `backroom up [name]` on a saved VM start it again from the saved state, where it left off. `resume` checks the state with `Status` and calls `Start`; the drivers' `Resume` stays the in-memory one. Both wait for the guest agent, like a start.
- `backroom up --fresh` discards the saved state (it calls `Stop`, which is the discard) and boots the VM from its disk. It does nothing on a VM that is not saved. It is the only way past a refused or stale state; backroom never discards saved memory on its own.
- `pause` without `--save` is unchanged: a freeze in memory that does not survive a restart (0029).

## Interface

- Optional interface `backend.StateSaver { SaveState(ctx, id) error }`, not a method of `Backend`. Adding it to `Backend` would break every driver, including the ones other branches add; a driver without it answers `pause --save` with `ErrNotSupported` (`Router.SaveState` and `saveVM` in `internal/cli/pause.go`), which `docs/backends/pause-to-disk.md` lists per driver. Restore is `Start`, so there is no second method.
- Errors: `backend.ErrSaved` (JSON code `saved`, exit 1) from anything that needs a running guest (`exec`, `cp`, `input`, `screenshot`, `pause`) and from `snapshot`, `restore` and `branch`; `backend.ErrSavedStale` (code `saved_stale`, exit 1) from `Start` when the state no longer matches. Both name `resume` or `up --fresh <vm>`.
- `Stop` on a saved VM discards the saved state (the guest is powered off, like a stopped one). `Delete` removes it with the VM. `--stop` on `snapshot`, `restore` and `branch` therefore discards it, and the refusal says so.

## What a saved state is valid for

A guest's memory only fits the exact disk, firmware and machine it came from. `internal/savedstate` holds the manifest (`saved.json`) and the check; every driver uses it.

- The manifest is written last and atomically, after the guest process has exited and the disk is quiet. A state file with no manifest is an interrupted save: never used, swept by the next start or save. A manifest that cannot be read is `ErrSavedStale`, not "no state".
- It records the driver, a digest of the machine settings and the identity (size and modification time in nanoseconds) of every file the memory depends on. `Start` verifies all of it before anything runs and refuses with one reason per mismatch.
- Machine settings: vz hashes CPUs, memory, mounts, network, display, MAC, guest OS and boot command line (not port forwards, which the host process binds); qemu hashes the whole qemu command line plus the qemu version; hyperv hashes CPUs, memory, switch and display.
- Files: vz `disk.img`, `aux.img`, `efi-vars`, `hwmodel`, `machine-id`, `kernel`, `initrd`; qemu `disk.qcow2`, `vars.fd`, the TPM state, and the image's base disk, kernel and initramfs by absolute path; hyperv `disk.vhdx`, the layer under it and the image's base disk.
- Consumed on restore: the manifest is removed after the state is loaded and before the guest runs again, since from then on it writes to its disk. Nothing restores twice, and a crash after that point leaves no state that points at a changed disk.

How the other features interact:

- Snapshot, restore and branch change the disk the memory belongs to, so they refuse a saved VM (`ErrSaved`); a branch would also be a second VM claiming one memory image. A VM is restored from a snapshot only after `--stop` discards the memory.
- A changed definition never reaches an existing VM (0025: `up` starts it as it was created), so editing `backroom.yaml` does not invalidate a saved state. Remake the VM with `down` and `up`. Saved state does not survive `down`: `down` deletes the VM, its disk and everything with it, and a saved state is only valid for that VM's disk. `down --keep` stops a VM and keeps it and its saved state (0044).
- A changed image does not either on vz (the disk is a clone) and is caught elsewhere: qemu and hyperv overlay the image's disk, so replacing it changes the fingerprint and the state is refused.
- Mounts: vz saves with a virtio-fs share attached (the guest remounts it after a restore), and the qemu copy mode keeps working. A qemu share mounted in the guest (9p) blocks migration; QEMU's own refusal is shown with a hint and the guest keeps running. A hyperv share cannot be saved (its throwaway SMB password is never kept), so `SaveState` returns `ErrNotSupported` before touching the VM.

## Drivers

- vz (macOS 14, arm64, Linux and macOS guests): `vzctl.OpSave` makes the host process pause the guest, call `saveMachineStateToPath` into `saved/state.tmp`, sync and rename it, and then end itself without a shutdown. The driver waits for the process to exit, fingerprints the disk and writes the manifest. A failed save resumes the guest. Restore is `backroom-vzhost run --restore <file>`: `restoreMachineStateFromURL`, remove the manifest, resume. A Linux guest needs the same `VZGenericMachineIdentifier` on every boot or the framework answers "invalid argument", so the host process creates `machine-id` on the first boot and reuses it. The host's DHCP lease carries on from the saved moment.
- qemu (Linux and macOS hosts): QMP `stop`, `migrate` to `file:<vm>/saved/state` (QEMU 8.2 and newer) or `exec:cat > file` (older, tried when the first is refused as an unknown protocol), poll `query-migrate`, then `quit`. Restore starts qemu with the same command line plus `-incoming <uri> -S`, waits for `query-status` `paused`, removes the manifest, sends `cont`. On macOS every qemu process runs with `OBJC_DISABLE_INITIALIZE_FORK_SAFETY=YES`: a `-daemonize`d qemu aborts in the Objective-C runtime the moment a migration runs otherwise. A restored guest skips `setup` (mounts, copies and provisioning are in its memory).
- hyperv: `Save-VM` leaves the VM in Hyper-V's `Saved` state, the state itself is Hyper-V's; backroom adds the manifest and removes the host side of the port forwards. `Start-VM` restores it; the forwards are made again once the guest reports its address, and the manifest goes once `Start-VM` returned. A `Saved` VM with no manifest (someone ran `Save-VM` or Hyper-V Manager) is refused as stale because backroom cannot tell its disk is unchanged. `Stop` on a saved VM runs `Remove-VMSavedState`. Not run on a Hyper-V host (none here); the scripts are parsed by `TestGeneratedScriptsParse` and the driver is tested against the fake control.
- Not done, each a sub-issue: firecracker (its snapshot API, #108), utm, virtualbox and vmware (their own save-state commands, #109), proxmox (`qm suspend --todisk`) and libvirt (`managedsave`, #110), the live runs listed below (#111). The container driver cannot (its tool cannot freeze a container). They return `not_supported`.

## Guest clock after a restore (issue 112)

A restored guest's clock continues from the moment it was saved. `stepGuestClock` (`internal/backend/guestclock.go`) sets it to the host's time through the existing agent `exec`: `date -s @<unix seconds>` for a Linux guest, `powershell.exe ... Set-Date -Date ([DateTimeOffset]::FromUnixTimeSeconds(<n>).LocalDateTime)` for a Windows one. One helper serves vz, qemu and hyperv; each driver calls it right after the agent answers on a restore and not on a plain boot. The guest OS comes from the image manifest (qemu, hyperv) or the vz spec. Failure never fails the start: an exec error, a non-zero exit or no answer within `clockStepTimeout` (20s) prints `warning: ...` on stderr through `guestClockWarn`. A macOS guest on vz has no step. It needs no time service in the image.

## Checks

- `backroom doctor` has an optional `save-state` check: vz needs Apple silicon and macOS 14, qemu reports whether the installed version saves straight to a file (8.2 and newer) or through `cat`. Neither makes a backend not ready.
- `scripts/verify-save-state.sh [-c backroom.yaml] [-b backroom] [-g linux|windows] [-t FILE] [-s SECONDS]` runs the whole round trip on the host it runs on: marker in guest memory (a Windows guest holds it in a background PowerShell command line) and a running process, `pause --save`, `exec` and `snapshot` refused as `saved`, `resume`, checks that both survived, then the guest clock is within a few seconds of the host's (`-s`), then a stale state (touch of the file named by `-t`) is refused and `up --fresh` discards it.

## Live results (this Mac, Apple silicon, macOS 27, arm64 Linux image, QEMU 11.1.3 with hvf)

- vz and qemu: marker file and a background process survived `pause --save` and `resume`; `kill -9` of the host process of a running VM lost its memory and `up` booted fresh; `touch` of a dependent file was refused with `saved_stale`, the state kept, and `up --fresh` booted from the disk; `snapshot` of a saved VM was refused; `pause` then `pause --save` then `resume` worked; `down` of a saved VM removed it; a 9p share mounted in a qemu guest made the save fail with a hint while the guest kept running; a vz virtio-fs share did not prevent a save, but a share the guest had mounted showed stale directory entries after the restore until it was mounted again (documented; `TestVZLinuxIntegration` remounts).
- Windows 11 ARM64 guest on qemu with hvf (no TPM), 2026-12-02: `scripts/verify-save-state.sh -g windows` passed every step.
- Not run: macOS guests on vz (no macOS image here), Hyper-V, QEMU on Linux with KVM.
