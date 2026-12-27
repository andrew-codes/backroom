---
title: Pause, resume and display
order: 3
---

# Pause, resume and display

`backroom pause` and `backroom resume` freeze and continue a running VM, and the definition's `display:` section sets the guest screen. This page says how each driver does them and what a driver cannot do. The commands are in the [CLI reference](../cli/index.md#pause-and-resume) and the `display` fields in [config versus image](../concepts/config-versus-image.md#display).

## Pause and resume

A paused VM has stopped CPUs and keeps its memory in the host process, so `resume` continues with every guest process where it was. Nothing is saved to disk.

| Driver | How | Notes |
| --- | --- | --- |
| `qemu` (Linux and macOS hosts, every guest) | QMP `stop` and `cont` | The state is recorded in the VM's `vm.json`, so `status` reads it without opening QMP. `down` with `stop_timeout` sends `cont` first so the guest can act on the power-down. |
| `vz` (macOS hosts, macOS and Linux guests) | Virtualization framework pause and resume in the per-VM host process | `down` resumes the guest before it asks it to stop. |
| `container` (macOS hosts, Linux guests) | not supported: the container tool cannot freeze a container, so `pause` and `resume` fail with `not_supported` | Use `down`, or the `vz` or `qemu` backend. |
| `firecracker` (Linux hosts) | the Firecracker API, `PATCH /vm` with state `Paused` and `Resumed` | The state is recorded in the VM's `vm.json`. `down` with `stop_timeout` resumes the guest before it sends Ctrl+Alt+Del. |
| `hyperv` (Windows hosts) | `Suspend-VM` and `Resume-VM` | Hyper-V reports the state `Paused`. `down` resumes the guest before it asks it to shut down. A VM in Hyper-V's `Saved` state is a [saved VM](pause-to-disk.md), not a pause. |
| `wsl2` (Windows hosts) | not implemented: `pause` and `resume` exit 2 with `not_implemented` | Use `down`. |
| `virtualbox`, `vmware` | not implemented: `pause` and `resume` exit 2 with `not_implemented` | Use `down`. |
| `proxmox`, `libvirt` | not supported: `pause` and `resume` exit 1 with `not_supported` | Use `down`. |
| `utm` (macOS hosts, Linux guests) | not supported: the driver does not drive UTM's suspend, so `pause` and `resume` fail with `not_supported` | Use `down`, or the `vz` or `qemu` backend. |

A VM that is not running fails with `vm "<name>" is not running`.

While a VM is paused, `exec`, `cp`, `input` and `up` fail at once with the `paused` error (exit code 1) instead of hanging on a guest that cannot answer; on `hyperv`, `screenshot` does too. A command that already runs when you pause the VM stops with the guest. It continues after `resume`, and `exec` waits for it however long the pause is. `down` works. The `snapshot`, `restore` and `branch` verbs treat a paused VM as running: without `--stop` they refuse it, and `--stop` stops it and then runs the verb.

### The guest clock after a pause

If the guest's clock stands still while the VM is paused, it is behind real time by the length of the pause after `resume`. What `resume` does about it depends on the driver and the guest:

- `qemu`: QEMU holds the guest's clock still, so `resume` sets it to the host's time through the guest agent. A Linux guest gets `date -s` with the host's time rounded to the nearest second, which leaves its clock within half a second of the host's and adds well under a second to `resume`. A Windows guest takes several seconds, because PowerShell has to start in the guest. If a command that was running at the pause still holds the agent after 5 seconds, `resume` prints a warning and leaves the clock behind. The command itself goes on. Once it ends, `pause` and `resume` the VM again to set the clock.
- `vz` with a Linux guest: the Virtualization framework holds the guest's clock still too, so `resume` sets it the same way. After a pause of 20 or 60 seconds, the guest was at most 0.25 seconds off.
- `hyperv`: Hyper-V's time synchronization service sets the guest's clock, so backroom leaves it alone. After a pause of 20 seconds, a Linux guest was about 0.1 seconds behind. After a pause of 20 or 60 seconds, a Windows 11 guest was at most 0.22 seconds behind.
- `firecracker`: the guest's clock keeps running through the pause, so backroom leaves it alone. A Linux guest was 0.14 seconds behind the host before and after pauses of 20 and 60 seconds.
- `vz` with a macOS guest: backroom leaves the clock alone. After a pause of 20 seconds, the guest's clock was right.

A VM that [`pause --save`](pause-to-disk.md#what-the-guest-sees) wrote to disk has its clock set on `qemu`, `vz` and `hyperv`.

To keep a VM across a host reboot or the owning process dying, save it to disk instead (a plain `down` still deletes the VM, its disk and the saved state; `down --keep` keeps them): [`pause --save`](pause-to-disk.md).

## Display

The `display` section is applied when the VM is created, so it is fixed for that VM.

| Driver | `width` and `height` | `scale` |
| --- | --- | --- |
| `qemu`, amd64 Linux guest | `virtio-vga` with an EDID preferred mode in place of the std VGA card | `1` only |
| `qemu`, arm64 Linux guest | `virtio-gpu-pci,edid=on,xres=,yres=` | `1` only |
| `qemu`, Windows 11 amd64 guest | not supported: backroom neither sets nor verifies a size, and Windows' basic display driver keeps the mode the firmware picks | `1` only |
| `qemu`, Windows 11 ARM64 guest | not supported: `ramfb` has no size property and the firmware picks the mode | `1` only |
| `vz`, macOS guest | the graphics display's pixel size | `1` or `2`, as 72 or 144 pixels per inch (the default stays 1920x1080 at 144) |
| `vz`, Linux guest | the virtio-gpu scanout size | `1` only |
| `container` | not supported: a container has no display | `1` only |
| `firecracker` | not supported: a microVM has no display | `1` only |
| `hyperv` | `Set-VMVideo -ResolutionType Single` | `1` only |
| `wsl2` | not supported: a WSL 2 distro has no display | `1` only |
| `virtualbox`, `vmware`, `proxmox`, `libvirt` | not supported: backroom sets no size, and the guest's firmware and display driver pick it | `1` only |
| `utm` | not supported: UTM's scripting has no screen size setting | `1` only |

A setting a driver cannot apply fails `up` before anything is created, with the `not_supported` error:

```text
error: the qemu driver cannot apply display.scale 2, only up to 1: not supported
```

Cases that fail this way, which are every case in the tables marked not supported or `1` only:

- `display.scale: 2` on any driver except `vz` with a macOS guest. A HiDPI screen is a guest setting those drivers have no way to request.
- `display.width` and `display.height` on `qemu` with a Windows 11 guest (arm64 or amd64), on `virtualbox`, `vmware`, `utm`, `proxmox` and `libvirt`, and on `container`, `firecracker` and `wsl2`, which have no display.

The guest has to read the size. A Linux guest with the kernel's virtio-gpu driver does (the console and `screenshot` show the new size); one without keeps its own mode. A `screenshot` and the pointer coordinates of `input click` and `input move` are in the same pixels as `width` and `height`.
