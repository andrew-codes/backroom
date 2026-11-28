# 0003 - One native backend per OS

Status: accepted (captain).

- macOS: Apple Virtualization (`vz`). Windows: Hyper-V (`hyperv`). Linux: QEMU/KVM over QMP (`qemu`).
- Integrate with the platform hypervisor directly; do not shell out to wrapper tools or require a daemon we do not ship.
- Selected by GOOS file suffix, not a runtime flag. The scaffold ships stubs only.
