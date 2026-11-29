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
- A bootable amd64 Linux disk image bundle (`disk_format` qcow2 or raw) whose guest runs the backroom agent on its first serial port (`ttyS0`). `make linux-amd64-disk-image` builds one, see [Bootable amd64 Linux disk image](../images/linux-amd64-disk.md). A kernel-only bundle such as `minimal` (a kernel and initramfs, no disk) runs too, see [Kernel-only images](#kernel-only-images).

## Settings

All settings come from the environment, or from the `libvirt:` section of a YAML credentials file named by `BACKROOM_REMOTE_CREDENTIALS` (mode 0600; backroom refuses a file other users can read). They are never written to `backroom.yaml`, the local record or an error message. Without `BACKROOM_LIBVIRT_URI` the backend is not offered at all.

| Variable | File key | Meaning |
| --- | --- | --- |
| `BACKROOM_LIBVIRT_URI` | `uri` | libvirt connection URI, required |
| `BACKROOM_LIBVIRT_POOL` | `pool` | storage pool for the image and disks, default `default` |
| `BACKROOM_LIBVIRT_NETWORK` | `network` | libvirt network for guests, default `default`; `user` gives user-mode networking, which a `qemu:///session` connection needs |
| `BACKROOM_LIBVIRT_DOMAIN_TYPE` | `domain_type` | `kvm` (default), `hvf` or `qemu` (software emulation, slow) |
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
- The guest agent protocol runs on the guest's first serial port, carried by `virsh console`. That is a UART, so `exec` streams, takes stdin and a terminal, and `cp` works, with a UART's throughput (about 100 KB/s). One `virsh` process per request.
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

`ports` and `mounts` with `mode: share` return a `not_supported` error at `up` (exit code 1): a remote guest has no host loopback to forward to and no shared directory with your machine. Reach the guest on the lab network, or use `mode: copy`. Windows and arm64 guests are not supported.

## Reaping leaked guests

A killed job can leave a guest on shared hardware. Every guest has a TTL; `backroom reap --dry-run` lists the expired ones of every owner and `backroom reap` deletes them. See [reap](../cli/index.md#reap). `backroom doctor` warns when expired guests exist.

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
