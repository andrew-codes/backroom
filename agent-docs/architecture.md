# Architecture and invariants

## Packages

- `internal/config` - pure; no I/O except `Load`. No dependency on other internal packages.
- `internal/backend` - the `Backend` interface and one driver per OS. Depends on `config`, plus on `agent`, `image`, `paths` and `qemu` for the Linux driver and `agent`, `image`, `paths` and `hyperv` for the Windows driver.
- `internal/image` - local image store (import, digest check, resolve) and the bundle manifest. Depends on `config` only.
- `internal/agent` - guest control protocol (JSON lines over a serial port): host `Client`, guest `Serve`, Linux-only tty and PID 1 init. `cmd/backroom-agent` is the guest binary.
- `internal/qemu` - platform-neutral QEMU pieces: QMP client, argv builder (amd64 q35 and arm64 virt), UEFI firmware lookup, PPM to PNG. No process management.
- `internal/hyperv` - platform-neutral Hyper-V pieces: PowerShell script builders (`PowerShell`), the `Runner` that executes them, RGB565 to PNG, and `DialPipe` (Windows only). Nothing else may build PowerShell text.
- `internal/paths` - state directory layout (`$BACKROOM_HOME`).
- `internal/cli` - the only package that prints. Depends on `config`, `backend`, `image`, `paths`, `version`.
- `cmd/backroom` - calls `cli.Execute`. Contains no logic.

## Invariants

- `Config` has no image data. `ImageRef` is `name` plus `tag` and/or `digest`. Resolution to a path happens at run time via `backend.CreateSpec.ImagePath`.
- `Parse` rejects unknown YAML fields and reports all validation problems at once (`*config.ValidationError`).
- The platform default driver is chosen only by the file-name suffix `_darwin.go`, `_windows.go`, `_linux.go`. `unsupported.go` covers every other GOOS. Each defines `Default() (Backend, error)`; it must keep returning the default (`TestDefaultMatchesGOOS`).
- `internal/vzstore`, `internal/vzctl`, `internal/vzhost`, `internal/ipsw` - macOS driver parts, all pure Go and tested everywhere. `vzstore` is the on-disk layout and the two-guest limit, `vzctl` the host control protocol, `vzhost` the host process logic behind `Framework` and `Machine`, `ipsw` the restore image cache. The driver itself is `internal/backend/vz*.go` (portable, behind `vzSys`); only `Default` and the real `darwinSys` are `_darwin.go`.
- Linux guests on macOS run on the same `vz` driver (decision 0010): `internal/backend/vz_linuxguest.go` creates them from an arm64 Linux bundle in the shared image store, `vzhost.PlanLinux` resolves what to boot, `cmd/backroom-vzhost/linux_darwin.go` builds the machine, and `backroom-agent -vsock-port 1024` (`agent.ListenVsock`) is the in-guest side. `vzstore.Spec.GuestOS` tells the two kinds apart, and the two-guest limit counts macOS guests only.
- `cmd/backroom-vzhost`, `cmd/backroom-agent` (darwin) - cgo bindings only. Keep logic out of them; they are excluded from coverage.
- The CLI uses `backend.Routed()`, a `Router` over the default plus `optionalDrivers()` (qemu on darwin and linux). `Create` picks the driver named by `config.Backend`, else the default. Every other call finds the owner by `Status`; a real `ErrNotFound` beats a stub's `ErrNotImplemented`. See decision 0008.
- Drivers embed `stub` for what they do not implement. The Linux `qemu` driver implements create, start, stop, delete, exec, copy, status, list and screenshot, plus `mounts`, `provision` and `ports` from the config (decision 0012); snapshot, clone and input stay stubbed. The Windows `hyperv` driver implements the same set, in `hyperv.go` (portable, driven through the `hypervControl` interface) with only `Default()` in `hyperv_windows.go`. `vz` implements create, start, stop, delete, exec, status, list, screenshot and input. Stub drivers embed `stub` and return errors wrapping `ErrNotImplemented`. Replace methods one at a time; keep `stub` for the rest. The qemu driver (`qemu.go`) builds on linux and darwin; per-OS bits are `qemu_linux.go` (`/proc` pid check, KVM) and `qemu_darwin.go` (`ps` pid check, HVF); the arm64 Windows guest bits are in `qemu_winguest.go`.
- Guest input (`Input`, `Screenshot`) must never move the host cursor or take host focus. Reject any implementation that does.
- `run` (`internal/cli/run.go`) is create, start, exec and delete over the `Backend` interface, with no driver support needed. The guest is named `<name>-run-<hex>` (trimmed to 63), the delete runs on a context detached from the interrupt (`context.WithoutCancel`, 2 minute cap) and always runs unless `--keep`, and Exec is raced against the interrupt because a driver may not honour cancellation. Exit codes: the guest's, 130 on SIGINT or SIGTERM. Keep it driver-agnostic.
- Errors: text mode prints `error: <msg>` to stderr; JSON mode prints `{"error":{"code","message","details"}}` to stderr. Exit codes: 0 ok, 1 error, 2 not implemented.
- stdout carries only the command result. Diagnostics go to stderr.
- `exec` exits with the guest command's exit code via `exitError`; `Execute` returns it without printing.
- Images are bundles (`manifest.json` plus flat files), content-addressed by the sha256 of the archive as imported. `CreateSpec.ImagePath` is the extracted bundle directory. Bundle entries are flat regular files only; keep it that way, it is the path traversal defence.
- An arm64 image is a Windows 11 guest (`manifest.os == windows`, qemu only) or an arm64 Linux guest (`manifest.os` linux or empty, vz or qemu; a Mac defaults to vz, `backend: qemu` picks qemu). vz rejects Windows. A Windows 11 arm64 guest: UEFI pflash (a per-VM copy of the vars in `vars.fd`), `ramfb`, swtpm (`tpm.sock`, `swtpm.pid`), and the agent on a virtio-serial port named `agent.PortName` that the Windows `backroom-agent.exe` opens. An arm64 Linux guest on qemu uses `-device virtio-gpu-pci`, UEFI pflash only when the bundle has no kernel, and the agent on a virtio-serial port named `agent.PortName` (`/dev/vportNpM`, found through `/sys/class/virtio-ports/*/name`); the driver adds `qemu.AgentCmdlineArg` to the kernel command line so an image knows to use it instead of vsock. amd64 guests keep the UART channel below.
- Agent file transfer (`put`, `get`) streams a tar of one top-level entry in `agent.ChunkSize` requests keyed by a transfer id; the receiver applies `cp` rules. Both directions treat the stream as untrusted: `extractTar` refuses names that leave the destination, special files, and paths through a symlink. `OpMount` mounts in the agent with `mount(2)`, so the image needs no `mount` binary. `agent.OpenChannel` keeps a virtio-serial port open across host connections: closing it makes the guest drop what the host sends next.
- The guest agent is on the guest's first UART (`ttyS0`) exposed by QEMU as `<vm>/agent.sock`. The kernel's console must not use it. Every image must run the agent.
- A VM is `ID == Name`, validated as a DNS-label. State lives in `<home>/vms/<name>/` (`vm.json`, `disk.qcow2`, sockets, `qemu.pid`, `qemu.log`). Liveness is the pidfile plus a `/proc/<pid>/cmdline` check, never the pidfile alone.
- Hyper-V: a VM is `backroom-<name>` in Hyper-V (`hyperv.HostName`) and `<home>/vms/<name>/` on disk (`vm.json`, `disk.vhdx`, `hv/`). The guest agent rides on COM1 as the named pipe `\\.\pipe\backroom-<name>` through `agent.Client.Dial`. Only `hyperv.PowerShell` talks to Hyper-V, and every value in a script goes through `quote`. Hyper-V cmdlets are not exercised off Windows; unit tests use a fake `hypervControl` or a recording `Runner`.
- Unix socket paths are limited to about 100 chars; the driver refuses a state dir that would exceed it.

## Backend interface

`internal/backend/backend.go` is the contract: Create, Start, Stop, Delete, Exec, Copy, Snapshot, Clone (copy-on-write), Status, List, Screenshot, Input. Change it only with a decision record.
