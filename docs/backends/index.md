---
title: Backends
order: 4
---

# Backends

backroom talks directly to the hypervisor built into each operating system. The backend is chosen by the OS the binary is built for.

| OS | Backend | Name | Status |
| --- | --- | --- | --- |
| macOS | Apple Virtualization | `vz` | stub |
| Windows | Hyper-V | `hyperv` | stub |
| Linux | QEMU/KVM, controlled over QMP | `qemu` | stub |

All backends implement the same operations: create, start, stop, delete, exec, copy, snapshot, clone (copy-on-write), status, screenshot and input.

Each backend must keep the host usable: input and screenshots target the guest only and never move the host cursor or take focus.

## Requirements

Requirements will be listed per backend when each one is implemented. Expect hardware virtualization support on every platform, the Hyper-V feature on Windows, and KVM access plus QEMU on Linux.

## Building for other platforms

`make build-all` cross-compiles for macOS, Linux and Windows on amd64 and arm64.
