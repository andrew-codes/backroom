# 0055 - doctor --config asks what up asks

Status: accepted (follow-up to the docs audit that found `doctor --config` passing definitions `up` refused). Extends 0022: its "Not covered" list is replaced by the one below. Ends the "Not done: `doctor --config` does not judge `display`" of 0053.

- Symptom: `doctor --config` exited 0 and `up` then refused. `display.scale: 2` on qemu, `network.mode: none` or a share mount on utm, a Windows guest with 1GiB of memory, a mount source that does not exist, a Proxmox node whose console refuses API tokens (Linux amd64 guest), half-set remote settings beside a local backend, and a state directory too long for a unix socket all did it. The reverse happened too: an image that only a registry holds failed `image`, though `up` pulls it.
- Cause: 0022 put three fields in the shared function and left the rest in each driver's `Create` or in copies inside `doctor`. The steps `up` takes before create (look for the VM on every backend, preflight the start, pull the image) were never asked at all, and only vz had a preflight.
- Rule: a yes from `doctor --config` means `up` does not refuse the definition for a reason that was readable when doctor ran. Scripts run `up` on that answer. Doctor gets it by calling what `up` calls, never by a second copy of the rule.

## Where each answer comes from

- Definition (`resources`, `network-mode`, `display`, `mounts`, `ports`, `provision`): `backend.CheckDefinition`, with the rules of every driver in `definition_rules.go`, which has no build tag. Each `Create` calls it through `FirstDefinitionError`. `TestEveryDriverRefusesWhatCheckDefinitionRefuses` runs each real `Create` and compares the words.
- `mounts` includes the sources: an unset `$VAR`, a missing path, or a file where a share needs a directory. `up` now refuses these before it creates the VM. Before, the hypervisor or the copy failed on a VM that already existed.
- `state-path`: `backend.CheckStatePath`, the unix socket length limit of the drivers that keep one in the VM's directory.
- `up-preflight`: the routed backend's `Status` and, when no backend has the VM, `PreflightStart`. These are the two calls `up` makes before it creates. `Status` asks every backend that has settings, so broken Proxmox settings fail an `up` on qemu, and so does this check. It is left out when the definition's own remote backend does not answer, and `PreflightStart` when a required check of the definition's own backend failed: the same reason would show twice.
- `PreflightStart` (`internal/backend/preflight.go`, and `vz.go`) now exists on every driver but utm. It refuses a taken host port on the drivers that bind the ports themselves (`portfwd.CheckFree` binds and lets go), a name the hypervisor already has, and Apple's limit of two running macOS guests. `Create` asks for the name with the same `checkNameFree`, because the answer can change in between.
- `guest-support` runs for every guest on a remote backend. Linux amd64 was skipped as needing nothing special, but the Proxmox console needs the same API token support for every guest.
- `image`: the macOS store, the bundle store, then `registry.Client.Inspect`, which resolves the reference and checks it as a pull does but reads only the manifest and the bundle's `manifest.json`. No disk data is downloaded and nothing is written to the store. A lookup the registry refuses fails the check with the words `up` would print.

## Limits

- Doctor judges the definition as a create would, also when the VM exists. `up` of an existing VM uses the stored record, so doctor can say no where `up` would only start it. `up-preflight` says that the VM exists.
- Not covered: free disk space and memory, whether the guest boots, and a VM directory left by a `backroom` that was killed during a create.
- Not covered on utm: a name UTM already has. Asking UTM anything starts the app, and doctor must change nothing.
- Ports are not checked where a taken one does not fail `up`, or is not known to: `hyperv` and `wsl2` replace a port proxy in the way, and `utm`, `virtualbox` and `container` hand the ports to their tool.
- Ports and names can change between doctor and `up`.
- The virtual size of a vhdx disk is inside the file. While the image is only in a registry, doctor cannot compare it with `resources.disk` for `hyperv`, and the `resources` check says so. `utm` needs the size of a raw disk only, which is in the registry's manifest.
- `bundleProblem` in `internal/doctor/config.go` still mirrors the drivers' image refusals (0022).

## Rejected

- Predicting in doctor which backends `up` would fail to ask, from their settings and the local VM records. It is a second copy of the router's search; calling the router is shorter and cannot differ.
- A dry run of `Create` behind doctor. Each driver mixes its checks with writes (the VM's directory, its disk, the hypervisor), so every one would need a second path.
