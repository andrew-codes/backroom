# 0044 - up and run roll back a created VM whose start failed before boot

Status: accepted (captain intent: issue 121, `up` leaves a created VM behind when start is refused or fails, on every driver).

- Rule, in `internal/cli` (`rollbackCreated`): when `up` or `run` created the VM in this call and `Start` fails before the guest ran, the CLI deletes the VM with its disk and state directory and returns the start error unchanged. A VM that existed before the call is never touched, and `up <name>` never creates, so it never rolls back.
- Telling the two kinds of failure apart: a driver marks a failure after the guest was launched with `backend.Booted(err)` (`backend.GuestBooted` reads it). Unmarked errors mean refused or failed before boot. Marked: the guest never answered its agent, a copy mount or provision step failed, the guest process died right after launch, a restore from saved state failed. Those VMs stay, even when the driver stopped the guest itself, so the failure can be debugged.
- A second guard: the CLI skips the delete when `Status` reports the VM running or paused, whatever the error says. Never remove a live guest.
- A driver that can know a refusal up front still prefers `backend.StartPreflighter` (decision 0009 for `vz`), which avoids the create entirely. The rollback is the catch-all for what cannot be known before starting.
- A driver that adds a new failure point after launching the guest must wrap it with `backend.Booted`, or `up` will delete a VM someone wanted to look at.
- `run --keep` does not keep a VM that was rolled back, and prints no `kept` line. A failed delete prints a warning with `backroom down <name>` and returns the start error.
- Why not decide from `Status` alone: qemu, hyperv, utm, wsl2, desktop and remote stop the guest themselves when the agent never answers, so the VM looks `created` again although the guest ran.
