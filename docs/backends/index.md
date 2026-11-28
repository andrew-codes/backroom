---
title: Backends
order: 5
---

# Backends

backroom talks directly to the hypervisor built into each operating system. The backend is chosen by the OS the binary is built for.

| OS | Backend | Name | Status |
| --- | --- | --- | --- |
| macOS | Apple Virtualization | `vz` | stub |
| Windows | Hyper-V | `hyperv` | stub |
| Linux | QEMU/KVM, controlled over QMP | `qemu` | works: up, down, status, list, exec, screenshot |

All backends implement the same operations: create, start, stop, delete, exec, copy, snapshot, clone (copy-on-write), status, screenshot and input.

Each backend must keep the host usable: input and screenshots target the guest only and never move the host cursor or take focus.

## Linux (QEMU/KVM)

Implemented today: create, start, stop, delete, exec, status, list and screenshot. Copy, snapshot, clone and input still return "not implemented", as do `mounts` and `provision` in the config (the VM is not created if the config uses them).

Requirements:

- `qemu-system-x86_64` and `qemu-img` on `PATH` (Debian and Ubuntu: `qemu-system-x86` and `qemu-utils`).
- Optional: read and write access to `/dev/kvm`. With it the guest uses KVM. Without it the guest runs under TCG software emulation, which works but is much slower. backroom picks one automatically.
- An x86-64 guest [image](../images/index.md) that includes the backroom guest agent.

How it works:

- Each VM is a detached `qemu-system-x86_64` process with no display window, so nothing appears on your desktop and no focus is taken. Its files live in `<state dir>/vms/<name>/`.
- The state directory is `$BACKROOM_HOME`, else `$XDG_DATA_HOME/backroom`, else `~/.local/share/backroom`. Keep it short: unix socket paths are limited to about 100 characters.
- The guest disk is a qcow2 overlay of the requested size over the image's base disk, if it has one.
- Port forwards from the config are bound to `127.0.0.1` on the host.
- `exec` talks to a small agent inside the guest over the guest's first serial port, which QEMU exposes as a unix socket on the host. No guest network is needed. `up` returns once the agent answers.
- `screenshot` uses QEMU's QMP `screendump` on a virtual VGA card, so it captures the guest display only.
- `down` powers the guest off immediately, like pulling the plug. VMs are ephemeral, so the guest does not get to flush.
- Set `BACKROOM_BOOT_TIMEOUT` (a Go duration such as `5m`) to change how long `up` waits for the guest. The default is 2 minutes.

## Requirements elsewhere

Requirements for the other backends will be listed when they are implemented. Expect hardware virtualization support on every platform and the Hyper-V feature on Windows.

## Building for other platforms

`make build-all` cross-compiles for macOS, Linux and Windows on amd64 and arm64.
