# 0008 - Per-guest backend selection and Windows guests on macOS

Status: accepted (captain intent for issue 35). Refines 0003: "one native backend per OS" becomes "one default backend per OS, overridable per guest".

- `backroom.yaml` gets an optional `backend` (`vz`, `hyperv`, `qemu`). Empty means the platform default, so existing configs behave as before. The field names a driver, not a guest OS: the config stays free of image contents.
- `backend.Routed()` returns a `Router` that holds the default driver plus the optional drivers of the platform. `Create` uses `Config.Backend`; other calls probe the drivers with `Status` and use the owner. A name unknown to every driver is `ErrNotFound`, even when the default is a stub. `Default()` still returns the platform default alone.
- The qemu driver builds on darwin as well as linux. Accelerator: HVF on macOS when the guest matches the host architecture, KVM on Linux amd64, else TCG.
- Apple Virtualization cannot run Windows, so a Windows guest on a Mac is QEMU with HVF on Apple silicon. Only Windows 11 ARM64 is supported: `arch: arm64` images must have `os: windows`. Linux arm64 guests are not supported by the qemu driver yet (the agent reads `ttyS0`, arm64 virt uses a PL011 console).
- arm64 machine: `virt,gic-version=3`, edk2 UEFI in two pflash units (code from QEMU, a per-VM copy of the vars), `ramfb` so `screendump` needs no guest driver, virtio disk and network (the image carries the virtio-win drivers), TPM 2.0 from `swtpm` over a unix socket (`--terminate`, so it exits with QEMU).
- Guest channel for Windows is a virtio-serial port (`org.backroom.agent.0`), not a UART: Windows has no inbox driver for the PL011, virtio-win has `vioserial`. The same JSON protocol runs on it. `backroom-agent.exe` is the one Windows agent of decision 0007: it opens the port given by `-dev`, default `\\.\COM1` for Hyper-V. The QEMU image build starts it with `-dev \\.\Global\org.backroom.agent.0` (`agent.PortName`). There is no fallback between the two.
- backroom does not ship or download Windows. The image is a ready-to-boot qcow2 disk (VHDX converted with `qemu-img`) in a bundle; an install ISO is never a runnable image. `images/windows-arm64/` builds the disk from a user-supplied ISO with Packer and wraps it with `make-bundle.sh`. The image is not sysprepped (ephemeral CoW copies, never domain joined).
- Windows boot is slow, so the default boot wait is 10 minutes for Windows images.
- The integration test is `darwin && arm64`, needs `BACKROOM_E2E_WINDOWS_IMAGE` and has no hosted CI job.
