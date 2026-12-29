# backroom

Cross-platform CLI to define, create and run ephemeral virtual machines on your local machine, so several agents can test software in parallel without taking over the host's mouse, keyboard or focus.

backroom ships as a single Go binary with no scripting runtime. It talks directly to the platform's own hypervisor. VirtualBox (`virtualbox`) and VMware (`vmware`) are available on every OS as a fallback where the native hypervisor is not.

The tool and the VM definition are separate from the VM image. A small `backroom.yaml` lives in your repository and references a base image by name and tag or digest. The image is built or fetched separately into a local store, so you can version the configuration without versioning or distributing the image. This is the same idea as [hobo](https://hobo.gsquared.app/getting-started/), which is macOS only.

## Status

backroom is early. It runs real VMs from macOS, Windows and Linux hosts, but not every combination of host, guest and backend has been run on a real host.

| Host | Linux guest | Windows guest | macOS guest |
| --- | --- | --- | --- |
| macOS (Apple silicon) | Verified: `vz`\*, `utm`, `qemu`, `libvirt`. Supported: `container` | Verified: `qemu` | Verified: `vz`\* |
| Windows (x64) | Verified: `hyperv`\*, `wsl2` | Verified: `hyperv`\* | Not possible |
| Linux (x64 with KVM) | Verified: `qemu`\*, `libvirt`, `virtualbox`. Supported: `firecracker` | Verified: `qemu`\*, `libvirt`, `virtualbox` | Not possible |
| Any host | Supported: `proxmox`, `libvirt`, `virtualbox`, `vmware` | Supported: `proxmox`, `libvirt`, `virtualbox`, `vmware` | Not possible |

`*` is the default backend. **Verified** means a run on a real host is on record. **Supported** means the backend is built and tested, with no such run. A backend under Any host is verified only on a host whose row says so; `libvirt` needs a Linux or macOS host.

> [!NOTE]
> [What works today](docs/status/index.md) lists the run behind each verified combination, what each run covered and the known limits.

## Documentation

- [Documentation index](docs/index.md): getting started on macOS, Windows or Linux, then concepts, the CLI reference and backends.
- [What works today](docs/status/index.md): hosts, guests and backends, run by run.
- [Config versus image](docs/concepts/config-versus-image.md): why the definition and the image are kept apart.
- [Contributing](CONTRIBUTING.md): set up, checks and pull requests.

## License

[MIT](LICENSE) © 2026 Andrew Smith. [NOTICE](NOTICE) covers the files from other projects.
