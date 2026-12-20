# 0030 - UTM driver

Status: accepted (captain intent for issue 23). Implemented and unit-tested against a fake; not yet run against a real UTM (UTM was not installed on the build host).

## Evaluation

Source: UTM 5.x documentation and `Scripting/UTM.sdef` (the AppleScript dictionary). Question: can UTM meet the Backend contract without taking host focus?

| Capability | Result |
| --- | --- |
| create | yes: `make new virtual machine` with a QEMU configuration (drives, serial ports, network, display). A fixed drive given a `source` file is copied into the VM. |
| start, stop, delete | yes: `start`, `stop ... by request/force/kill`, `delete`. UTM asks for no confirmation. |
| clone, snapshot | yes: `duplicate`, `create snapshot`, `restore`, `delete snapshot`. QEMU snapshots work on any macOS; Apple VMs need macOS 27 and a stopped VM. |
| exec, file copy, IP | `execute`, `open file`, `query ip`, but only with the QEMU guest agent in the guest, only on the QEMU backend, with no tty, no stdin stream and no streaming output (the result is polled). Not usable for the contract's streaming exec, stdin and tty. |
| screenshot | `capture screen` to a PNG. QEMU backend: no visible window needed. Apple backend: the VM window must be open, which breaks the no-host-focus invariant. |
| input | `input scan code`, `input keystroke`, `input mouse click`; no pointer move without a click. |
| kernel boot | not exposed: no kernel, initrd or command line in the scripting dictionary. |
| network none | not exposed: modes are emulated, shared, host, bridged. |
| shared directory | not exposed by scripting (only a mode flag; the directory is chosen in the GUI). |
| headless | UTM.app is a GUI app that must be running. The VM needs no window on the QEMU backend. UTM shows in the Dock. Whether scripting steals focus is unverified. |

Versus the native `vz` driver (decision 0009, 0010): `vz` owns the Virtualization framework directly, has no GUI dependency, boots kernels directly and supports macOS guests. UTM adds emulated x86-64 guests on Apple silicon and QEMU devices without backroom shipping them, at the cost of a GUI dependency and the scripting limits above. They are complements, not replacements.

## Decisions

- Driver name `utm`, selected with `backend: utm`, offered on darwin only, never the default.
- QEMU backend only. Apple-backend UTM guests (macOS, Apple Linux) are not supported: no guest agent, serial is a PTY only, screenshot needs a window. The `vz` driver covers them. Windows is not supported either: its agent needs a virtio-serial port that scripting cannot add. These return `ErrNotSupported` (new in `backend.go`) and `docs/backends/utm.md` lists them.
- The guest channel is backroom's own agent on the first serial port, configured as a UTM TCP serial server on `127.0.0.1:<port>`. This reuses `agent.Client` (exec, streaming, stdin, tty, put/get, copy mounts, provision) unchanged. UTM's `execute` is not used.
- Images must boot their disk under UEFI (manifest with `disk`, no `kernel`, `qcow2` or `raw`), and their OS must run the agent on the first serial port. Direct-kernel bundles are refused at create and by `doctor --config`.
- State is `<home>/utm/<name>/vm.json`, separate from `vms/`, because the qemu driver would otherwise claim a UTM record. The UTM VM is `backroom-<name>`; UTM owns the disk.
- Snapshots and branches are UTM's (`create snapshot`, `duplicate`) and need a stopped VM, so they hold disk state only (matching decision 0017). A branch gets a fresh agent port through a configuration update.
- `Input` uses scan codes built from `internal/input` presses (`internal/utm/scancode.go`). `move` is `ErrNotSupported`.
- All AppleScript is built in `internal/utm` with every value passed through `quote`. The driver talks to it through `utmControl`, and host ports through `utmHost`, so tests use fakes.
- Doctor: `utm` is a host-wide backend on darwin (osascript, UTM.app, version 5 or newer) and scoped by `doctor --config` including the image check.

Later note (2026-12-17): the driver was run against a real UTM 5.0.9 on Apple silicon on 2026-12-04 with `scripts/verify-utm.sh`. Growing a qcow2 drive is still unverified; the list below is otherwise historical.

## Open until verified on a real UTM

Still never executed against a real UTM: the display hardware names (`virtio-vga`, `virtio-ramfb`), the serial port, NIC and drive edits in `internal/utm` (written as partial `update configuration` records that name one list element by index, since UTM drops list elements the record does not name), status normalisation (`normalizeStatus` maps raw `StSa`-style constants), and where `capture screen` can write under UTM's sandbox (`Screenshot` tries the state directory, then UTM's container). The captain runs `scripts/verify-utm.sh` on a Mac with UTM 5+ and reports on issue 103; the steps are in `docs/backends/utm.md`.
