---
title: Remote libvirt host
order: 6
---

# Remote libvirt host

The `libvirt` backend runs guests on a libvirt host (QEMU/KVM) that you reach over the network, so CI and agents can share lab capacity. One `backroom.yaml` selects it with `backend: libvirt`. Everything else about the definition is the same.

## Requirements

- `virsh` on the machine that runs backroom (`brew install libvirt` on macOS, `libvirt-clients` on Debian and Ubuntu, `libvirt-client` on Fedora). backroom shells out to it, so `qemu+ssh` and `qemu+tls` work as they do for `virsh`.
- A libvirt URI you can reach without a prompt: an ssh key for `qemu+ssh://user@host/system`, or client certificates for `qemu+tls://host/system?pkipath=/path`. A URI with a password in it is refused.
- On the host: a running `libvirtd` with the QEMU driver, a storage pool (default `default`, a directory pool is fine) with room for the image and the guests, and a network (default `default`).
- A bootable disk image bundle (`disk_format` qcow2 or raw): amd64 Linux whose guest runs the backroom agent on its first serial port (`ttyS0`; `make linux-amd64-disk-image` builds one, see [Bootable amd64 Linux disk image](../images/linux-amd64-disk.md)), [Windows 11 amd64](#windows-guests), or [arm64 Linux](#arm64-guests). A kernel-only bundle such as `minimal` (a kernel and initramfs, no disk) runs too, see [Kernel-only images](#kernel-only-images).
- For Windows guests, `swtpm` and `swtpm-tools` and UEFI firmware (`edk2-ovmf`) on the libvirt host; for arm64 guests, `qemu-system-aarch64` and `edk2-aarch64` (Debian: `qemu-efi-aarch64`).

## Settings

All settings come from the environment, or from the `libvirt:` section of a YAML credentials file named by `BACKROOM_REMOTE_CREDENTIALS` (mode 0600; backroom refuses a file other users can read). They are never written to `backroom.yaml`, the local record or an error message. Without `BACKROOM_LIBVIRT_URI` the backend is not offered at all.

| Variable | File key | Meaning |
| --- | --- | --- |
| `BACKROOM_LIBVIRT_URI` | `uri` | libvirt connection URI, required |
| `BACKROOM_LIBVIRT_POOL` | `pool` | storage pool for the image and disks, default `default` |
| `BACKROOM_LIBVIRT_NETWORK` | `network` | libvirt network for guests, default `default`; `user` gives user-mode networking, which a `qemu:///session` connection needs |
| `BACKROOM_LIBVIRT_DOMAIN_TYPE` | `domain_type` | `kvm` (default), `hvf` or `qemu` (software emulation, slow); a guest of another architecture than the host always uses `qemu` |
| `BACKROOM_LIBVIRT_WINDOWS_DISK` | `windows_disk` | boot disk bus of a Windows guest: `sata` (default, needs no driver) or `virtio` (needs the virtio-win driver in the image) |
| `BACKROOM_LIBVIRT_WINDOWS_NIC` | `windows_nic` | network card of a Windows guest: `e1000e` (default, needs no driver) or `virtio` (needs NetKVM) |
| `BACKROOM_REMOTE_TTL` | | lifetime of a guest before `reap` may delete it, default `8h`, `0` for never |
| `BACKROOM_REMOTE_OWNER` | | owner label, default the user name; create, list and per-guest commands need it when no user name is set, as in most CI containers; reap and doctor do not |

```yaml
# $BACKROOM_REMOTE_CREDENTIALS (chmod 600)
libvirt:
  uri: qemu+ssh://backroom@kvm.lab/system
  pool: backroom
```

## How it works

- `up` uploads the image's base disk into the pool once (a volume named after its digest, so the next `up` from the same image uploads nothing; parallel `up` runs on one image take a `<volume>.lock` marker volume in the pool, wait up to 15 minutes for it, and if a killed run left it behind, the error names the `virsh vol-delete` that clears it), creates a qcow2 volume for the guest backed by it, grown to `resources.disk`, and defines a domain `backroom-<name>` with virtio disk and network, a serial port, a VGA display with VNC on the host's loopback, and a USB keyboard and tablet.
- The guest agent protocol runs on the guest's first serial port (`ttyS0`, COM1 on Windows, `ttyAMA0` on arm64), carried by `virsh console`. That is a UART, so `exec` streams, takes stdin and a terminal, and `cp` works, with a UART's throughput (about 100 KB/s). One `virsh` process per request.
- Each guest carries a label in its description with the owner and expiry. `ls`, `status`, `exec` and the other commands see only the guests of your owner. See [reaping leaked guests](#reaping-leaked-guests).
- `snapshot`, `restore` and `branch` use libvirt internal qcow2 snapshots and `vol-clone`. The guest must be stopped. A branch is a full copy of the disk, not copy-on-write.
- `screenshot` uses `virsh screenshot` and `input` sends QMP `input-send-event` through `virsh qemu-monitor-command`, so nothing touches the host's screen, focus or pointer.
- `down` powers the guest off and deletes it and its volume; with `stop_timeout` set it asks the guest to shut down first.
- `mounts` with `mode: copy` and `provision` work, over the agent. `network.mode: none` removes the network device.

## Kernel-only images

A bundle with a kernel and initramfs and no disk, such as `images/minimal`, boots here. The hypervisor cannot see a file on your machine, so `up` uploads the kernel and the initramfs into the storage pool as volumes (`backroom-<digest>.kernel` and `.initrd`, once per content, like the disk) and defines the guest with `<kernel>`, `<initrd>` and `<cmdline>` pointing at them. The command line is the manifest's. The guest also gets an empty qcow2 disk of `resources.disk`, as it does on the local `qemu` driver, so `snapshot`, `restore` and `branch` work; a guest that never uses the disk (as `minimal` does not) keeps nothing across them. Deleting a guest leaves the shared kernel and initramfs volumes for the next one.

The kernel command line must keep the console off the first serial port, which carries the agent protocol: use `console=tty0`. `up` and `doctor --config` refuse `console=ttyS0`. A bundle that has both a kernel and a disk boots its disk and ignores the kernel on libvirt, as on Proxmox.

The [Proxmox backend](proxmox.md#kernel-only-images) cannot do this, and says why.

## What is not supported

`ports` and `mounts` with `mode: share` return a `not_supported` error at `up` (exit code 1): a remote guest has no host loopback to forward to and no shared directory with your machine. Reach the guest on the lab network, or use `mode: copy`.

## Windows guests

A bundle with `"os": "windows"` and `"arch": "amd64"` boots as a Windows 11 guest. See [Windows 11 amd64](../images/windows-amd64.md) for the image. The domain `up` defines has:

- UEFI through libvirt's firmware autoselection (`<os firmware='efi'>`, Secure Boot off), a `q35` machine, and a virtual TPM 2.0 emulated by `swtpm` (`<tpm model='tpm-crb'>`).
- A SATA boot disk and an e1000e network card by default, or virtio with `BACKROOM_LIBVIRT_WINDOWS_DISK=virtio` and `BACKROOM_LIBVIRT_WINDOWS_NIC=virtio`. A local clock (`offset='localtime'`, as Windows expects) and, under KVM, the Hyper-V enlightenments.
- The first serial port, which Windows sees as COM1. The agent listens there and backroom reaches it with `virsh console`, as for a Linux guest's `ttyS0`.
- `down` also deletes the guest's TPM state (`virsh undefine --tpm`; on a libvirt too old to know that flag, backroom retries without it and the TPM state is left to libvirt). A `branch` is a new domain with a new, empty TPM: it does not inherit the source's TPM keys, which backroom guests do not rely on.
- `up` waits 10 minutes by default for a Windows guest to boot; change it with `BACKROOM_BOOT_TIMEOUT`.
- `snapshot` of a Windows guest uses libvirt internal snapshots. Whether libvirt accepts one for a domain with a TPM depends on its version; if it refuses, the error is shown as libvirt printed it.
- `backroom doctor --config backroom.yaml` asks `virsh domcapabilities` whether the host has the UEFI firmware and the TPM emulator and says what to install.

## arm64 guests

A bundle with `"arch": "arm64"` boots on the `virt` machine with UEFI (`edk2-aarch64`), virtio disk, network, GPU and input, and a PL011 serial port. The agent runs on that serial port (`/dev/ttyAMA0`), carried by `virsh console`, as on amd64. The host picks the speed:

- On an arm64 host, with `kvm` (Linux) or `hvf` (Apple silicon) as the domain type, the guest runs natively.
- On any other host, backroom uses software emulation (`qemu`), which works but is slow: expect minutes to boot and a UART's throughput for `cp`. A Windows 11 ARM64 guest this way is impractical.

The disk-backed Debian image (`make linux-arm64-disk-image`, see [Disk-backed arm64 Linux](../images/linux-arm64-disk.md)) starts its agent on the serial port when the host offers no virtio port or socket, so the same bundle runs on `vz`, `qemu` and `libvirt`. The initramfs-only `linux-arm64` image has a kernel and no disk, so it cannot run here. A `windows` arm64 image is refused on libvirt with `not_supported`: the arm64 `virt` machine has no SATA controller for the Windows boot disk, and the agent's virtio-serial port is not reachable through `virsh console`. Issue 114 tracks it.

## Reaping leaked guests

A killed job can leave a guest on shared hardware. Every guest has a TTL; `backroom reap --dry-run` lists the expired ones of every owner and `backroom reap` deletes them. See [reap](../cli/index.md#reap). `backroom doctor` warns when expired guests exist.

## Verify on your host

```sh
export BACKROOM_LIBVIRT_URI=qemu+ssh://backroom@kvm.lab/system
make build
bin/backroom doctor --config backroom.yaml          # for a definition that names the image
scripts/verify-remote-guest.sh -k libvirt -i win11-amd64:1 -g windows
scripts/verify-remote-guest.sh -k libvirt -i debian-arm64:1 -g linux      # an arm64 Linux image
```

On a Mac with libvirt (`brew install libvirt`) and a user session, add `BACKROOM_LIBVIRT_URI=qemu:///session BACKROOM_LIBVIRT_NETWORK=user BACKROOM_LIBVIRT_DOMAIN_TYPE=hvf` to run an arm64 guest natively on Apple silicon.

## Try it

```sh
export BACKROOM_LIBVIRT_URI=qemu+ssh://backroom@kvm.lab/system
backroom doctor --config backroom.yaml
backroom up && backroom exec web -- uname -a && backroom down
```

### Verify the images on a libvirt host

With the settings above exported, from a checkout of this repository, the kernel-only `minimal` image and then the disk image:

```sh
make build linux-amd64-disk-image
sh images/minimal/build.sh minimal.tar.gz        # Debian or Ubuntu amd64 host, see docs/images
sh images/linux-amd64-disk/verify-remote.sh libvirt minimal.tar.gz kernel
sh images/linux-amd64-disk/verify-remote.sh libvirt bin/linux-amd64-disk-image.tar.gz
```

Each run imports the bundle into a throwaway `BACKROOM_HOME`, runs `doctor`, uploads to the pool, boots a guest and checks `exec`, stdin and `cp`; the disk image run also checks the root device, the console, the root growth, and snapshot, restore and branch. Everything it creates is deleted again. On a laptop with `qemu:///session`, add `BACKROOM_LIBVIRT_NETWORK=user BACKROOM_LIBVIRT_DOMAIN_TYPE=qemu` (software emulation, so the disk image takes minutes to boot).

To check the control plane and the serial relay without an image, run the live test, which boots a 512-byte boot sector that echoes the serial port:

```sh
BACKROOM_E2E_REMOTE=libvirt go test -run TestLiveHost -v ./internal/remote/
```
