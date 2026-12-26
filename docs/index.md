---
title: backroom
order: 0
---

# backroom

backroom is a cross-platform command line tool that defines and controls ephemeral virtual machines on your local machine. It lets several agents test software in parallel without stealing focus from the host, so you can keep working while tests run.

It is a single Go binary and talks directly to the platform hypervisor: Apple Virtualization on macOS, Hyper-V on Windows (and WSL 2 distros for Linux guests there), QEMU/KVM on Linux. VirtualBox and VMware are available on every OS as a fallback.

The tool and the way you customize a VM are separate from the VM image. Your repository holds a small `backroom.yaml`. The image is built or fetched on its own.

> [!NOTE]
> [What works today](status/index.md) lists which hosts, guests and backends are supported, which have been run on a real host, and the known limits.

## Get started

- [How getting started works](getting-started/index.md): the five stages and how often each one runs
- [macOS](getting-started/macos.md): Apple silicon Macs, with Linux, macOS and Windows 11 ARM guests
- [Windows](getting-started/windows.md): Windows 11 and Linux guests on Hyper-V and WSL 2
- [Linux](getting-started/linux.md): Linux and Windows 11 guests on QEMU with KVM

## Learn

- [Concepts](concepts/index.md), including [config versus image](concepts/config-versus-image.md)
- [Images](images/index.md)

## Reference

- [CLI reference](cli/index.md)
- [Backends](backends/index.md)
- [CI runners](runners/index.md)

## Contribute

- [Contributing](contributing/index.md)

## License

backroom is released under the MIT license. See the [LICENSE](../LICENSE) file. [NOTICE](../NOTICE) covers the files from other projects.
