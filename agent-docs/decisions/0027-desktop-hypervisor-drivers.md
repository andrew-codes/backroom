# 0027 - VirtualBox and VMware desktop hypervisor drivers

Status: accepted (captain intent for issue 21; the issue said "low priority, evaluate demand first").

## Evaluation

Demand: the issue names two hosts the native drivers cannot serve, older Intel Macs (vz needs Apple silicon for macOS guests, Intel macOS 13+ runs Linux only) and Windows Home (no Hyper-V role). A Linux host without KVM is a third. There is no usage data to weigh, so the cost was weighed instead: both tools have a stable command line, the guest agent already runs over a serial port, and one generic driver serves both. Decision: build both, as separate selectable drivers (`virtualbox`, `vmware`) over one shared driver and one runner layer.

Contract check, per operation, against the tools' documented command lines (neither is installed on the build Mac, so nothing below ran live):

| Operation | VirtualBox (`VBoxManage`) | VMware (`vmrun`, `.vmx`) |
| --- | --- | --- |
| create, start, stop, delete, status, ls | `createvm`, `startvm --type headless`, `controlvm poweroff`, `unregistervm --delete`, `list vms`, `list runningvms`, `showvminfo` | write `.vmx`, `start nogui`, `stop hard`, `deleteVM`, `list` |
| exec, stream, stdin, tty, cp | guest agent on COM1 (`--uart1 0x3F8 4 --uartmode1 server <sock>`) | guest agent on COM1 (`serial0.fileType = pipe`, `serial0.pipe.endPoint = server`) |
| screenshot | `controlvm screenshotpng` | none: `captureScreen` needs VMware Tools and a guest password |
| input key, type | `controlvm keyboardputscancode` (set 1 scan codes) | none: no vmrun command |
| input click, move | none without the host pointer | none |
| snapshot, restore, delete snapshot | `snapshot take, restore, delete` | `snapshot`, `revertToSnapshot`, `deleteSnapshot` |
| branch | `clonevm` (full) | `clone ... full` |
| ports | NAT port forward `--natpf1` | none: global NAT settings of the host |
| share mounts | needs Guest Additions | needs VMware Tools |
| stop_timeout | ACPI power button | `stop soft` (needs Tools) |

Exec, streaming, stdin, tty and cp are met on both because the transport is the same backroom agent every other driver uses, not Guest Additions or VMware Tools. That is what keeps the drivers inside the contract: the image already has to run the agent. Neither tool needs the host's focus: `startvm --type headless` and `vmrun start nogui` open no window, and `VBoxManage controlvm` talks to the VM process.

Gaps are typed, not stubbed: `backend.ErrNotSupported` (shared with `desktop.ErrNotSupported`) maps to error code `not_supported` and exit code 1, and `docs/backends/virtualbox.md` and `vmware.md` list each case. VMware screenshot and input would need the undocumented `RemoteDisplay.vnc.*` options and a VNC client; that was left out and filed as a follow-up. VirtualBox pointer input has no command and was left out the same way.

## Design

- `internal/hostcmd`: `Runner` (run one command, return stdout, `*Error` carries its output), `ExecRunner`, and `Finder` (override variable, PATH, install locations; vmrun and VBoxManage are often not on PATH). Every tool call goes through `Runner`, so tests use a fake that records exact command lines.
- `internal/desktop`: `Control`, the per-tool operations, and `ErrNotSupported`. `internal/vbox` and `internal/vmware` implement it, with pure builders and parsers (`.vmx` text, scan codes, `list` output).
- `internal/backend/desktop.go`: one `desktopBackend` over any `Control`. It owns the record (`vm.json`, `id == name`), the agent client, first-boot copy mounts and provision, and the Backend semantics. `desktop_default.go` builds the two. Building never fails and never runs the tool, so a host without them still routes every other driver; `List` skips the tool when no VM of the driver exists.
- Both register on every OS through `desktopDrivers()` in `Routed()`, next to `optionalDrivers()`. They are never the default.
- Agent channel: unix socket `<vm dir>/agent.sock` (the hypervisor is the server end and creates it on start), or named pipe `\\.\pipe\backroom-<driver>-<name>` on Windows reached by `hyperv.DialPipe`. The 100 character socket path limit applies.
- Disks: manifest `disk_format` gains `vdi`, `vmdk` and `vhd`. VirtualBox takes all three, VMware a single-file `vmdk`. A VM gets a full copy of the base disk (`clonemedium` on VirtualBox, a file copy on VMware). `resources.disk` is not applied.
- Snapshots use the tool's own snapshot of a stopped VM. The record (`diskChain.Snapshots`) keeps names, times and the first-boot flags, which a restore sets back, as on the layered drivers. A branch is a full clone: the source's settings are copied, then the agent socket is re-pointed and inherited port forwards are dropped. It does not share layers, so no `layers/` directory is involved.
- Guests must match the host architecture: both tools virtualize. `doctor --config` fails `guest-arch` otherwise.
- Config: `backend: virtualbox` and `backend: vmware`. `doctor` lists both on every OS as optional backends (never the default); `doctor --config` checks the tool, the image's disk format and architecture, `mounts` modes and, on VMware, `ports`.

## Not done

- Live verification: the host this was built on has neither tool. The PR lists the exact commands to run on a host that does. Command spellings that changed in VirtualBox 7.1 (hyphenated `--uart-mode1`) keep the older spelling, which 7.1 still accepts.
- Copy-on-write disks and resize on either tool, VNC screenshot and input on VMware, pointer input on VirtualBox, share mounts and VMware ports: follow-up issues.
