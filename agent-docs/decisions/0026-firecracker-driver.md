# 0026 - Firecracker driver

Status: accepted (captain intent for issue 18). Refines 0003, 0005 and 0008. Follows the behavior contract of the qemu driver (issue 13).

## Evaluation

The issue asks for sub-second microVM boot as an alternative to QEMU, with the same behavior contract, on a KVM host. Firecracker was checked against each part of the `Backend` interface and the capabilities the issue names.

| Need | Firecracker | Verdict |
| --- | --- | --- |
| create, start, stop, delete, status, list | A process per VM with an HTTP API on a unix socket. | yes |
| exec, streaming, stdin, TTY, cp | The vsock device. The host connects to the unix socket Firecracker exposes, sends `CONNECT <port>`, and gets a raw stream to the guest agent (`ListenVsock`, already used by `vz`). The agent protocol is unchanged. | yes |
| kernel and rootfs | No firmware: it boots an uncompressed kernel (`vmlinux` on amd64, `Image` on arm64) with an optional initrd and attaches raw block files. | yes, with image rules below |
| tap networking, port forwards | A virtio-net device on a host tap. No user-mode networking and no port forwarding of its own. | yes, with root or sudo for the tap |
| snapshot, restore, clone | Block devices are raw files with no overlay format. | yes, by copy (reflink when possible) |
| sub-second boot | Firecracker documents boot to userspace in about 125 ms; backroom adds API calls, the vsock handshake and the tap. | to measure on a KVM host |
| screenshot | No GPU or display device exists. | not supported by design |
| input | No keyboard or pointer device exists (the x86 i8042 only carries Ctrl+Alt+Del). | not supported by design |
| no host focus | There is no display, so it holds trivially. | yes |
| share mounts | No virtio-fs or 9p device. | not supported by design |

Two operations cannot exist on a microVM, and the interface already allows "input where the platform allows". They are a typed error, not a stub: `backend.ErrNotSupported`, CLI code `not_supported`, exit code 1, listed in `docs/backends/firecracker.md`. The contract is otherwise met, so the driver is real. `ErrNotImplemented` still means "planned"; do not use it for these.

What was run here: `command -v` finds `qemu-system-x86_64` but no `firecracker` or `cloud-hypervisor`, and the Mac has no `/dev/kvm` (Docker Desktop's VM has none either). A real `firecracker` v1.18.0 (aarch64) ran in a Linux container, which cannot start a guest without KVM but does validate every configuration call: `TestRealFirecrackerAcceptsTheConfiguration` shows machine, boot source, drive, network and vsock all accepted and only the start action refused for lack of KVM. The CLI ran against a fake firecracker on Linux (real tap, iptables and port helper, fake monitor). Nothing booted a real guest.

## Decisions

- Name `firecracker`, `config.BackendFirecracker`, Linux only. `qemu` stays the Linux default; the driver registers itself in `extraDrivers` from `drivers_firecracker_linux.go`, so a platform file adds a driver without editing `optionalDrivers`.
- Layout: `internal/firecracker` is the portable part (API client, hybrid-vsock dial, subnet math, tap manager over a `Runner`) and is unit tested on every OS. `internal/backend/firecracker*.go` is the driver (`linux || darwin`, so it is tested on a Mac; only Linux registers it). State is `<home>/firecracker/vms/<name>/`, deliberately not `<home>/vms/`: the qemu driver lists that directory and would read a Firecracker record as its own.
- Cloud Hypervisor: not built here. It has the same shape (REST over a unix socket, a Firecracker-compatible hybrid vsock, tap networking), so a second driver needs its own API client and boot sequence and reuses the vsock dial, the tap manager, the port helper, the disk copy and the record format. Confirm its exact API on a host that has it before building.
- Boot sequence: start `firecracker --api-sock <vm>/api.sock --id <name>` detached (`Setsid`, output to `firecracker.log`), wait for the API, then `PUT` machine-config, boot-source, drives/rootfs, network-interfaces/eth0, vsock and `actions InstanceStart` in that order. The API is used rather than `--config-file` so the same socket serves `SendCtrlAltDel` and a failed step names the call that failed. Ready means the agent answers on vsock port 1024, polled every 20 ms (`agent.Client.Poll`).
- Kernel command line: the manifest's own, plus `console=ttyS0 reboot=k panic=1` (and `pci=off` on amd64), `root=/dev/vda rw` for a disk and `ip=<guest>::<host>:255.255.255.252::eth0:off` for a network, each only when the manifest does not set that option. `reboot=k` makes a guest reboot end the Firecracker process, which is how a guest-initiated shutdown shows up in `status`.
- Image rules: a kernel is required, a disk must be raw, the architecture must equal the host's (`checkFirecrackerImage`, mirrored in `doctor.bundleProblem`). `images/firecracker/build.sh` builds an initramfs-only bundle on Firecracker's CI kernel, pinned by SHA-256; no disk makes the guest boot from RAM.
- Disk: a reflink copy of the image's raw disk (`FICLONE`; sparse copy elsewhere), grown to `resources.disk`, never shrunk. The filesystem inside is not resized; that is the image's job.
- Networking: per VM tap `bkfc<index>` and a /30 at `172.16.0.0/16` (index 0 is `172.16.0.0/30`, host `.1`, guest `.2`), the addressing of Firecracker's own network guide. The index is reserved at create by an `O_EXCL` marker file `<home>/firecracker/net/<index>`, so two processes never share one; a marker is reclaimed only when its VM is gone or uses another index, and never within a minute of its creation. The tap is owned by the invoking user so Firecracker needs no privileges. `ip`, `iptables` and `sysctl` run as root or through `sudo -n`; with `network.mode: none` none of it runs. `nat` adds masquerade and forward rules scoped to the tap and subnet, and `down` removes exactly those. Missing iptables or a refused sysctl is a warning in `firecracker.log`, not a failure, because port forwards need only the host-to-guest path.
- Port forwards: a helper process, `backroom __portfwd` (hidden command, `portfwd.RunHelper`), binds the host ports on `127.0.0.1` before the guest boots and relays to the guest address. It is the same `internal/portfwd` the `vz` host uses, run as a separate process because `backroom up` returns. `down` and a failed `up` kill it. Branches drop `ports` (decision 0017).
- Snapshots: no overlay format exists for a raw disk, so `snapshots/<name>/disk.img` is a copy (reflink or sparse) and restore copies it back through a temporary file and a rename. First-boot flags (`provisioned`, `copied`) are saved and restored with it, as in 0017. Layers (`layers.go`) are not used; the cost is space on a filesystem without reflinks.
- Stop: `Stop` is SIGKILL, the pull-the-plug of 0005. `StopGraceful` sends `SendCtrlAltDel` on amd64 and waits; Firecracker implements it on x86 only, so arm64 falls back to `Stop`. It takes effect only if the guest acts on Ctrl+Alt+Del.
- `boot_ms` in `vm.json` is the time from launching `firecracker` to the agent answering. The tap and port helper are set up before the clock starts.
- Doctor: required `firecracker` binary (or `BACKROOM_FIRECRACKER_BIN`) and `/dev/kvm` (a failure, not a warning: there is no TCG), `ip`, a `net-admin` check (root or `sudo -n true`) and optional `iptables`. `RunConfig` drops the network checks for `network.mode: none` and requires the image's architecture to match the host.

## Not done

- Cloud Hypervisor driver (#86).
- Rootless networking (user-mode networking, so no sudo) (#88).
- Memory snapshots with Firecracker's snapshot API, for resume in milliseconds: not a promise of any backend (0017).
- `mode: share` mounts, for example over a vsock file service (#89).
- Per-branch port remapping (0017).
- Running a real guest, and in CI (#87): needs a KVM runner. `make e2e-firecracker` and `scripts/firecracker-boot-bench.sh` are for a person on a KVM host.
