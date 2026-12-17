# 0053 - Every driver applies or refuses display and owner

Status: accepted (follow-up to the docs audit that found the drop). Extends the rule of 0029 to `owner`. Refines 0014.

- Symptom: `up` with `display: {width: 1024, height: 768, scale: 2}` exited 0 on utm, virtualbox, vmware, wsl2, proxmox and libvirt. A real libvirt guest came up with its firmware's 720x400 screen. `owner` on a `mode: copy` mount was dropped on vz, so the files kept the agent's account.
- Cause: 0029 put `checkDisplay` in qemu, vz, hyperv, container and firecracker only, and no test asked the other drivers. 0014 left `owner` on vz undone, and nothing refused it.
- Rule: a driver applies a display setting and the `owner` of a copy mount, or refuses the definition before it creates anything. It never ignores one.
- Display: the six drivers call `checkDisplay` at create with max scale 1. wsl2 has no display. UTM's scripting definition has no size property. The other four give the guest a standard display card, and its firmware and display driver pick the size. `scale: 1` alone stays accepted, as 0029 says.
- `owner` on vz: `checkVZOwner` refuses it with `ErrNotSupported` (exit 1), not `ErrNotImplemented` (exit 2), as utm's `pause` does. It runs inside `checkVZDefinition`, so `doctor --config` reports it too (0022). The other `owner` refusals, on Windows guests, keep their messages and the plain `error` code.
- Not done: applying `owner` on vz. The agent runs as root and `copyMount` already runs `chown` for the other drivers, so it is possible; drop the refusal in that change.
- Not done: `doctor --config` does not judge `display`, on any driver.
- Test: `TestEveryDriverAppliesOrRefusesDisplayAndOwner` (`internal/backend`) runs the real `Create` of every driver and guest with every mix of size, scale and owner. An accepted setting must be in the saved record. A refusal must leave the state directory as it was and reach no hypervisor. The test fails while a name in `config.Backends` has no row in `driverCases`, so add a row with a new driver.
