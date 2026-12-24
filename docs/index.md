---
title: backroom
order: 0
---

# backroom

backroom is a cross-platform command line tool that defines and controls ephemeral virtual machines on your local machine. It lets several agents test software in parallel without stealing focus from the host, so you can keep working while tests run.

It is a single Go binary and talks directly to the platform hypervisor: Apple Virtualization on macOS, Hyper-V on Windows (and WSL 2 distros for Linux guests there), QEMU/KVM on Linux. VirtualBox and VMware are available on every OS as a fallback.

The tool and the way you customize a VM are separate from the VM image. Your repository holds a small `backroom.yaml`. The image is built or fetched on its own.

> **Status:** early. The Linux, Windows and macOS backends run real VMs. On macOS, Windows 11 ARM64 guests run on QEMU. The default Apple Virtualization backend runs macOS and arm64 Linux guests headless. The optional `utm` backend runs Linux guests through UTM; it was run against UTM 5.0.9 on Apple silicon on 2026-12-04, and growing a qcow2 drive is not yet verified.

## Contents

- [Getting started](getting-started/index.md)
- [Getting started on a Mac](getting-started/macos.md): Homebrew install, the Linux, macOS and Windows images, and running guests
- [Getting started on Windows](getting-started/windows.md): install, build images and run Windows and Linux guests
- [Concepts](concepts/index.md), including [config versus image](concepts/config-versus-image.md)
- [CLI reference](cli/index.md)
- [Images](images/index.md)
- [Backends](backends/index.md)
- [Contributing](contributing/index.md)
- [CI runners](runners/index.md)

## License

backroom is released under the MIT license. See the [LICENSE](../LICENSE) file.
