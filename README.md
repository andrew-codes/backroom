# backroom

Cross-platform CLI to define, create and run ephemeral virtual machines on your local machine, so several agents can test software in parallel without taking over the host's mouse, keyboard or focus.

backroom ships as a single Go binary with no scripting runtime. It talks directly to the platform's own hypervisor:

| OS      | Backend                                                     |
| ------- | ----------------------------------------------------------- |
| macOS   | Apple Virtualization (`vz`)                                 |
| Windows | Hyper-V (`hyperv`), WSL 2 distros for Linux guests (`wsl2`) |
| Linux   | QEMU/KVM, controlled over QMP                               |

VirtualBox (`virtualbox`) and VMware (`vmware`) are available on every OS as a fallback where the native hypervisor is not.

The tool and the VM definition are separate from the VM image. A small `backroom.yaml` lives in your repository and references a base image by name and tag or digest. The image is built or fetched separately into a local store, so you can version the configuration without versioning or distributing the image. This is the same idea as [hobo](https://hobo.gsquared.app/getting-started/), which is macOS only.

## Status

Early. On Linux, backroom runs real VMs: `up`, `status`, `ls`, `exec`, `run`, `screenshot`, `input` and `down` work against a QEMU guest, using KVM when available. The same commands work on Windows against a Hyper-V guest, and on Apple silicon against a macOS or arm64 Linux guest (Apple Virtualization, headless). On macOS, the same commands work against a Windows 11 ARM64 guest on QEMU with `hvf`, and the optional `utm` backend runs Linux guests through UTM (run against a real UTM 5.0.9 on Apple silicon; growing a qcow2 drive is not yet verified). Linux guests also run on Apple's `container` tool (`backend: container`, no display, so no `screenshot` or `input`). On Linux with KVM, `backend: firecracker` boots headless Linux guests as Firecracker microVMs (see [Firecracker microVMs](docs/backends/firecracker.md)). Guests can also run on a shared Proxmox VE or libvirt host (`backend: proxmox` or `backend: libvirt`; see [Proxmox VE](docs/backends/proxmox.md) and [remote libvirt](docs/backends/libvirt.md)). `snapshot`, `restore` and `branch` work on every backend, `pause` and `resume` work on `qemu`, `vz`, `firecracker` and `hyperv` (not `container`), `pause --save` writes a VM to disk so it survives a restart on `qemu`, `vz` and `hyperv`, and a `display:` section sets the guest screen size. On Linux, `cp`, `mounts`, `ports` and `provision` work too, and on Windows `cp` (slow, see [Backends](docs/backends/index.md)), `mounts`, `ports` and `provision` do. A Linux guest can also run as a WSL 2 distro on Windows (`backend: wsl2`), without a display: `screenshot` and `input` return a `not_supported` error there. Where a backend lacks a command, backroom returns `not_implemented` (exit 2) or `not_supported` (exit 1). The [CLI reference](docs/cli/index.md) lists each command's backends.

## Documentation

- [Documentation index](docs/index.md): getting started, concepts, CLI reference, backends and contributing.
- [Getting started on a Mac](docs/getting-started/macos.md): install, build the images and run your first guests on Apple silicon.
- [Config versus image](docs/concepts/config-versus-image.md): why the definition and the image are kept apart.
- [AGENTS.md](AGENTS.md): instructions for coding agents working on this repo.

## Install

On macOS and Linux, install from the Homebrew tap. It is updated on every release. See [Releases](docs/contributing/releases.md#homebrew) for details.

```sh
brew tap andrew-codes/tap
brew trust andrew-codes/tap
brew install backroom
```

Newer Homebrew asks you to trust a third-party tap once before it loads formulas from it. `brew trust andrew-codes/tap` does that for every tool in the tap.

On Windows, download `backroom_<version>_windows_amd64.zip` (`windows_arm64` on Windows on ARM) from the [latest release](https://github.com/andrew-codes/backroom/releases/latest), extract it and add the folder that holds `backroom.exe` to your `PATH`.

For a step-by-step setup on an Apple silicon Mac, including the Linux, macOS and Windows 11 ARM images that backroom needs, see [Getting started on a Mac](docs/getting-started/macos.md).

## Quick start

After installing, check that the binary runs:

```sh
backroom --output toon version
```

To boot your first VM, follow [Getting started](docs/getting-started/index.md). To check the example definition, validate it from a clone of this repository with `backroom config validate examples/backroom.yaml`.

## License

[MIT](LICENSE) © 2026 Andrew Smith.
