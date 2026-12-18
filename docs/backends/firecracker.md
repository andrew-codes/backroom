---
title: Firecracker microVMs
order: 3
---

# Firecracker microVMs (Linux, KVM)

The `firecracker` backend boots Linux guests as [Firecracker](https://firecracker-microvm.github.io/) microVMs. It is an alternative to the QEMU backend for fast, headless Linux guests: no firmware, no emulated PC, and a guest that is ready in a fraction of a second. Choose it per guest with `backend: firecracker`; `qemu` stays the default on Linux.

It needs a Linux host with KVM. It cannot run on macOS or Windows, and it never emulates: the image's architecture must match the host's.

## What works

| Operation | Behavior |
| --- | --- |
| `up`, `down`, `status`, `ls` | As on every backend. `status --output json` shows the guest's address (`addr`) on the host tap; text `status` prints only name and state. |
| `exec`, `run`, `cp` | Over the guest agent on a vsock, so no guest network is needed. Streaming output, stdin and a terminal (`-t`) work. |
| `provision`, `mode: copy` mounts, `ports`, `network.mode` | Work. See below. |
| `snapshot`, `restore`, `branch` | Disk-level, as on every backend. See below. |
| `down` with `stop_timeout` | Sends Ctrl+Alt+Del and waits, then powers off. amd64 only; on arm64 it powers off at once. |
| `pause`, `resume` | Pause and resume the microVM. `pause --save` is not supported (see below). |

## What is not supported

These return the error code `not_supported` (exit code 1), not `not_implemented`. The screen, keyboard and shared folder are devices a Firecracker microVM does not have, so no later release will add them.

| Operation | Why | Use instead |
| --- | --- | --- |
| `screenshot` | There is no display or GPU device. | `exec` to inspect the guest. |
| `input` | There is no keyboard or pointer device. | `exec` to drive the guest. |
| `mounts` with `mode: share` | There is no virtio-fs or 9p device. | `mode: copy`, which copies over the agent on the first boot. |
| `pause --save`, `down --keep` | No memory save yet (issue 108). | `snapshot`, which saves the disk only. |
| `display` size or scale 2 | There is no display device. | Nothing: the guest has no screen. |

Use the [QEMU backend](index.md) for a guest that needs a display.

## Requirements

- A Linux host, amd64 or arm64, with read and write access to `/dev/kvm`. There is no software fallback.
- The `firecracker` binary on `PATH`, or its path in `BACKROOM_FIRECRACKER_BIN`. Releases are at <https://github.com/firecracker-microvm/firecracker/releases>. Firecracker runs as the user that runs backroom.
- For guest networking (`network.mode: nat`, the default, and `ports`): the `ip` tool from iproute2, and root or passwordless `sudo`, because creating a tap device needs `CAP_NET_ADMIN`. backroom runs `ip`, `iptables` and `sysctl` through `sudo -n` when it is not root. `iptables` is optional: without it the guest reaches the host but nothing beyond.
- With `network.mode: none` you need neither the tools nor the privilege. `exec` and `cp` still work.
- An image that fits (see below).

`backroom doctor` and `backroom -c backroom.yaml doctor` check all of this and print the fix for each missing part.

## Images

A bundle for this backend has a kernel and, optionally, an initramfs and a raw disk. See [Images](../images/index.md) for the bundle format.

```json
{
  "schema": 1,
  "arch": "amd64",
  "kernel": "vmlinux",
  "initrd": "initrd.img",
  "cmdline": "rdinit=/init"
}
```

- `kernel` is required: Firecracker has no firmware, so it boots a kernel directly. It must be uncompressed, a `vmlinux` ELF on amd64 and an `Image` on arm64.
- `disk`, if present, must be `raw` (Firecracker attaches a raw file; convert with `qemu-img convert -O raw`). It becomes `/dev/vda`, and backroom adds `root=/dev/vda` unless the manifest sets `root=`, and `rw` unless the manifest has `rw`.
- backroom adds `console=ttyS0 reboot=k panic=1` (and `pci=off` on amd64) unless the manifest sets them, and `ip=<guest>::<host>:255.255.255.252::eth0:off` when the guest has a network. Anything the manifest sets is kept.
- The guest kernel needs virtio-mmio, virtio-blk (for a disk), virtio-net, virtio-vsock and, for the `ip=` option, IP autoconfiguration (`CONFIG_IP_PNP`). The kernels Firecracker builds for its CI have all of them built in.
- The image must run the backroom guest agent listening on vsock port 1024: `backroom-agent -vsock-port 1024`, the same agent and port as the `vz` backend.

`make firecracker-image` builds a minimal bundle (`images/firecracker/build.sh`): Firecracker's CI kernel, checked against a pinned SHA-256, plus an initramfs whose `/init` configures the network and becomes the agent, with busybox for a shell. It has no disk, so the guest boots from RAM. `ARCH=arm64` or `ARCH=amd64` picks the architecture (default: the host's), and `KERNEL=/path/to/vmlinux` uses your own kernel.

```sh
make firecracker-image
backroom image import bin/firecracker-image.tar.gz fc:latest
```

## How it works

- Each VM is a detached `firecracker` process with its API on a unix socket. Its files live in `<state dir>/firecracker/vms/<name>/`, apart from the QEMU backend's `vms/` directory. The state directory is `$BACKROOM_HOME`, else `$XDG_DATA_HOME/backroom`, else `~/.local/share/backroom`; keep it short, because unix socket paths are limited to about 100 characters.
- `up` starts the process, then configures it over the API in a fixed order (machine, boot source, root drive, network interface, vsock, start) and waits for the agent to answer on the vsock socket. Firecracker's own output goes to `firecracker.log` in the VM directory, and `up` prints its tail when boot fails.
- The guest disk is a copy of the image's disk, grown to `resources.disk` if that is larger. backroom grows the block device, not the filesystem inside it: a root filesystem that should use the extra space has to be resized by the image (for example `resize2fs` in a `provision` step). A guest with no disk (the initramfs-only image above) has none.
- `down` kills the process, like pulling the plug, and removes the tap. VMs are ephemeral, so the guest does not get to flush. If the tap cannot be removed, `down` reports the error and keeps the record of the tap, so running `down` or `up` again retries the removal.
- If the process dies on its own (a guest panic, an out-of-memory kill), the next `status` or `up` notices, stops the port helper, removes the tap and marks the VM stopped. If the tap cannot be removed (for example when `sudo` is not available), `status` and `ls` still report the VM as stopped, and the next `up` or `down` retries the removal.

### Networking

Each guest gets its own tap device `bkfc<N>` and its own /30 inside `172.16.0.0/16`: the host end is on the tap, and the guest end is `172.16.x.y` (shown by `status --output json` as `addr`). The tap belongs to the user that runs backroom, so Firecracker attaches to it without privileges. With `network.mode: nat`, backroom also turns on `net.ipv4.ip_forward` if it is off and adds an iptables masquerade rule and two forward rules for that tap and subnet only. `down` removes the tap and the rules. The guest reaches the Internet through the host's default route; DNS is the image's business.

### Ports

Firecracker has no port forwarding of its own. When the definition has `ports`, `up` starts a small helper process (backroom itself, run as a hidden command) that binds each host port on `127.0.0.1` and relays to the guest's address on the tap. It is bound before the guest boots, so a host port that is taken fails `up` at once, and `down` stops it. TCP and UDP both work, and ranges work as on the other backends.

### Snapshots and branches

Firecracker attaches a raw file, which has no overlay format, so `snapshot`, `restore` and `branch` copy the disk. On a filesystem with reflinks (btrfs, XFS with `reflink=1`) the copy is copy-on-write and costs nothing; elsewhere it is a sparse copy that costs the disk space the guest has written. Snapshots live in the VM directory and go away with it. As on every backend, only the disk is saved, never memory. A branch gets a subnet of its own and does not inherit `ports`.

## Cloud Hypervisor

The code is split so that [Cloud Hypervisor](https://www.cloudhypervisor.org/) can follow: `internal/firecracker` holds the monitor client, vsock dial and tap setup behind types that do not name Firecracker's wire format outside `api.go`. A Cloud Hypervisor driver would add a client for its REST API and reuse the vsock handshake, the tap manager, the port helper and the disk copy. It is not implemented yet.

## Measure the boot time

`up` records how long the guest took, from launching `firecracker` to the agent answering, as `boot_ms` in `<state dir>/firecracker/vms/<name>/vm.json`. It leaves out the host-side tap and port setup, which take a few tens of milliseconds more. For the whole command:

```sh
time backroom up
jq .boot_ms "${BACKROOM_HOME:-$HOME/.local/share/backroom}/firecracker/vms/<name>/vm.json"
```

`scripts/firecracker-boot-bench.sh [-n runs] [-c backroom.yaml]` boots and removes the guest repeatedly and prints `boot_ms` and the wall-clock time of each `up` with their median. A minimal image on a recent x86 host with a warm page cache is expected to be in the low hundreds of milliseconds; the first boot after a reboot is slower because the kernel and initramfs are read from disk.

## Verify on a Linux KVM host

This backend was built and unit-tested without KVM. The commands below are what a person with a KVM host runs to prove it. They need Go, `curl`, `ar`, `xz`, `cpio`, `jq`, `iproute2`, and `firecracker` on `PATH`.

```sh
# 1. The host is ready for this backend.
backroom doctor

# 2. The unit tests, and the configuration calls against the real firecracker binary.
go test ./internal/firecracker ./internal/backend ./internal/doctor ./internal/portfwd
BACKROOM_REAL_FIRECRACKER=$(command -v firecracker) go test -v -run Real ./internal/firecracker

# 3. A real microVM through the CLI, with the boot time asserted (default limit 1000 ms).
make e2e-firecracker

# 4. By hand.
make build firecracker-image
bin/backroom image import bin/firecracker-image.tar.gz fc:latest
bin/backroom -c examples/firecracker.yaml doctor
bin/backroom -c examples/firecracker.yaml up
bin/backroom -c examples/firecracker.yaml exec fc-demo -- uname -a
bin/backroom -c examples/firecracker.yaml down
scripts/firecracker-boot-bench.sh -n 10 -c examples/firecracker.yaml
```

`make e2e-firecracker` runs `TestE2EFirecrackerGuest`: image import, `up`, the boot time, `exec`, `cp` both ways, a forwarded port, `provision` and a copy mount, the `not_supported` errors of `screenshot` and `input`, snapshot, restore, branch and `down`. It needs `/dev/kvm`, `firecracker`, and root or passwordless `sudo`. Set `BACKROOM_E2E_REQUIRE=1` to fail instead of skip when something is missing, and `BACKROOM_E2E_FIRECRACKER_MAX_BOOT_MS` to change the limit.

## Limits

- Linux hosts with KVM only, and only guests of the host's architecture.
- No display, so no `screenshot` and `input`; no `mode: share` mounts.
- Guest networking needs root or `sudo` for the tap. There is no rootless mode yet.
- No memory snapshots: `pause --save` and `down --keep` fail with `not_supported` (issue 108). Snapshots save the disk only, as on every backend.
- `stop_timeout` in the definition is a real graceful stop on amd64 only, and only if the guest's init acts on Ctrl+Alt+Del.
