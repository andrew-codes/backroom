---
name: backroom-teardown
description: Use at the end of any backroom work, and whenever a run was interrupted or failed, to delete every guest, snapshot and leftover VM so nothing leaks disk, memory or ports. Includes a safe cleanup pattern for scripts.
---

# Tear down backroom guests

backroom guests are ephemeral, but they only go away when you delete them. A guest you leave running holds its memory, CPUs, disk and forwarded host ports. Delete what you started, verify the list is empty, and never delete a guest you did not start.

## Which backend and guest

`down`, `ls` and `snapshot rm` work on every backend: `vz` (macOS and arm64 Linux guests on a Mac), `qemu` (Linux host, including Windows 11 amd64, and Windows 11 ARM64 or arm64 Linux on a Mac), `firecracker` (Linux host with KVM), `hyperv` (Windows host), `wsl2` (Linux guests on a Windows host), `container` and `utm` (macOS hosts), and `virtualbox` and `vmware`. Verified live on a Linux guest on `vz`; the others are from the project docs. `ls` finds VMs of every backend. The remote backends `proxmox` and `libvirt` also work with `down`, `ls` and `snapshot rm`; a guest they leaked (a job killed before `down`) is removed by TTL with `backroom reap --dry-run`, then `backroom reap`.

## On a Windows guest

Verified live on a Windows guest on 2026-12-01 for these steps: `ls`, `snapshot ls` and `down` of a missing VM reporting `not_found`. Not verified: `down <name>`, `snapshot rm` and `reap`, because they delete the guest or its snapshots. Every command here runs on the host and does not care about the guest's OS. Only the `./run-tests` line in the script pattern is Unix: use `cmd /c` or `powershell` for a Windows guest.

## Prerequisites

None beyond a working `backroom`. `backroom doctor` is not needed to delete.

## Steps

1. See what exists:

   ```sh
   backroom --output toon ls
   ```

   `{"vms": [{"vm": {"id", "name"}, "state": "created|running|stopped|paused|saved|unknown"}]}`. On `vz` the state is `starting`, `stopping` or `error` at times. An empty list is `{"vms": []}`.

2. Delete each guest you own:

   ```sh
   backroom --output toon down <name>
   ```

   Prints `{"deleted": true, "name": "<name>"}`, exit 0. It stops the guest and removes its files. A name that does not exist exits 1 with `{"error": {"code": "not_found"}}`, so treat `not_found` as already cleaned.

   `down` with no name deletes the VM named in the definition file (`-c backroom.yaml`). It never deletes other VMs.

3. Delete saved disk snapshots you no longer need:

   ```sh
   backroom snapshot ls <vm>
   backroom snapshot rm <snapshot> <vm>
   ```

   They go away with the VM on `vz`. On `qemu` and `hyperv` shared layers are removed once no VM, snapshot or branch uses them, so deleting a VM never breaks a branch.

4. Verify:

   ```sh
   backroom ls          # prints only the header "NAME  STATE" when empty
   ```

   Verified live: after `down`, `ls` was empty.

## How `down` stops a guest

- Most drivers power off right away, like pulling the plug, and the guest does not flush. `vz` first asks the guest to shut down: up to 5 seconds for a Linux guest and up to 60 seconds for a macOS guest, then it forces the guest off. A signed-in macOS guest does not act on the request today (BACK-220), so its `down` takes 60 seconds and cuts its power. To stop it cleanly, run `backroom exec <name> -- shutdown -h now` first and wait until `ls` shows `stopped`.
- With `stop_timeout: 30s` in the definition, `down` first asks the guest to shut down and waits up to that long, then forces it off. That setting is read only when the VM you remove is the one the `-c` definition names. A `down` of a different VM uses the driver default (`vz` waits 5 seconds for a Linux guest). A driver that cannot ask a guest to stop fails with exit 2 and leaves the VM alone.

A paused VM (see `backroom pause`) is still a VM: `down` removes it, and the stop works from the paused state on every driver (verified live on `qemu` and `vz`). Do not leave a VM paused and forget it, because it keeps its memory until you `down` it. A VM saved with `backroom pause --save` has no process but keeps its memory file on disk and shows as `saved`; `down` removes both, `down --keep` stops a running VM into that saved state and keeps it, and `up --fresh` discards only the memory.

## Leaks to look for

| Source | What leaks | Fix |
| --- | --- | --- |
| `run --keep` | the guest named in `kept <vm>; remove it with: backroom down <vm>` on stderr | `backroom down <vm>` |
| `run` killed hard (SIGKILL) | a `<name>-run-xxxxxx` guest | `backroom ls`, then `down` it. Ctrl-C and SIGTERM clean up themselves (exit 130, verified) |
| `up --wait` probe failure | the VM stays running on purpose so you can look at it | inspect, then `down` |
| `branch` and `snapshot` | stopped branch VMs and snapshots | `down` each branch, `snapshot rm` each snapshot |
| failed `provision` | the VM is stopped, not deleted | `down` it |
| `pause` and no `resume` | the VM stays in `ls` as `paused`, holding its memory | `down` it, or `resume` it first |

## A cleanup pattern for scripts

Delete only the guests this script started. Do not blanket-delete everything in `ls` on a machine other agents or people also use.

```sh
set -u
VMS=""
cleanup() {
  for v in $VMS; do backroom down "$v" >/dev/null 2>&1 || true; done
}
trap cleanup EXIT INT TERM

VMS="lx1"          # register before `up`: it can fail after creating the VM
backroom up --wait
backroom --output toon exec lx1 -- ./run-tests
```

The `|| true` in `cleanup` makes a `not_found` (the VM was never created) harmless.

## Exit codes

| Result | Meaning |
| --- | --- |
| `down` exit 0 | deleted |
| exit 1, code `not_found` | no such VM (already gone) |
| exit 1, other | the delete failed; the message names the VM; retry `down <name>` |
| exit 2 | the driver cannot honour `stop_timeout`; remove the setting or use a driver that can |

## Leaked remote guests

A guest on a remote hypervisor (`backend: proxmox` or `libvirt`) outlives your process if it is killed before `down`. Every one carries an owner and an expiry (`BACKROOM_REMOTE_TTL`, 8 hours by default). `backroom reap --dry-run` lists the expired guests of every owner, `backroom reap` deletes them, and `backroom reap --owner <name> --all` deletes every guest of one owner, expired or not. Exit 2 means no remote backend is configured.

## Never take the host's focus

`down` is headless like everything else. Do not open a hypervisor console to check on a guest.

## State on disk

Guest files live under the state directory: `$BACKROOM_HOME`, else `~/Library/Application Support/backroom` (macOS), `$XDG_DATA_HOME/backroom` or `~/.local/share/backroom` (Linux), `%AppData%\backroom` (Windows). Do not delete files by hand while a guest runs. After `down` the VM directory is gone; the image store stays, so no re-import is needed.
