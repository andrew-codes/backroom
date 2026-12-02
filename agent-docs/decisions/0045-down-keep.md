# 0044 - down --keep: stop a VM and keep its saved state

Status: accepted (captain intent for issue 117: the verb is `down --keep`). Builds on 0038, which left "stop but keep the saved state" as a follow-up.

## Verb

- `backroom down --keep [name]` saves a running or paused VM to disk (`backend.StateSaver.SaveState`, the same call as `pause --save`) and leaves it. The VM is not deleted. Plain `down` is unchanged and still deletes the VM and its saved state.
- It is a CLI composition, not a new driver method: no driver changes, and every driver that has `pause --save` (vz, qemu, hyperv) gets it. A driver without `StateSaver` fails with `backend.ErrNotSupported` (JSON code `not_supported`, exit 2) before anything is touched, even for a VM that is already stopped, so the flag means the same thing on every driver. The CLI backend is the `Router`, which always implements `StateSaver`, so the check asks the optional `backend.StateSaveChecker` (`Router.CanSaveState`, which touches nothing) and `requireSaver` prefixes the error with the command (`down --keep` or `pause --save`).
- Idempotent: a VM that is already `saved` is left alone, and a `stopped` or `created` VM (no process, no memory) is left as it is and reported as kept. An unknown VM is `not_found`. If the save fails the VM keeps running and the error says why (0038).
- Output: text `demo: kept, saved`; JSON `{"name", "deleted": false, "kept": true, "state"}`. Plain `down` keeps its `{"name", "deleted": true}`.
- `stop_timeout` does not apply to `--keep`: nothing is shut down, the memory is written. It is not read.

## What stays while a VM is kept

- Name: the VM keeps its name and it stays taken. `up` with that definition's name (or `resume`, or `up <name>`) resumes the kept VM, which is what 0025 already does for any existing VM; it never makes a second one. A `branch` onto the name fails with `exists`, and the message says the name is a kept VM and names `backroom resume <name>` and `backroom down <name>` (`keptNameHint`). Other creates already fail with `ErrExists`; `up` only creates when the name is unknown.
- Disk, saved memory, firmware state and manifest: untouched, in the VM's directory, as for `pause --save`. They are only valid together (0038); snapshot, restore and branch of the kept VM are refused with `saved`, `up --fresh` discards the memory.
- Ports: no process holds them. The host side of the forwards is released on every driver (vz and qemu: the host process exits; hyperv: removed at `SaveState`) and made again at resume. Another VM may use the host port meanwhile; the resume then fails like any start with a port in use.
- Memory: none held. Disk use is the VM's disk plus the memory file, until `resume`, `up --fresh` or `down`.
- `ls` and `status` show `saved`. Nothing else distinguishes a kept VM from one saved with `pause --save`: they are the same state, so there is no new `kept` state, no new error and no second set of docs for the lifecycle.
- A later `up` or `resume` is the 0038 restore, with the same `saved_stale` refusal.

## Not done

- A flag on `up` or a `stop` verb: the captain chose `down --keep`.
- Keeping a VM on drivers without pause to disk (stop without delete): `down --keep` refuses there rather than quietly meaning something weaker.

## Live results

Recorded in `docs/backends/pause-to-disk.md` (what was verified); only runs that happened are listed there.
