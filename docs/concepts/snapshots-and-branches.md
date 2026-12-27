---
title: Snapshots and branches
order: 3
---

# Snapshots and branches

A **snapshot** is a named copy of a VM's disk. `restore` puts the disk back. A **branch** is a new VM that starts from a copy of another VM's disk. Snapshots and branches are copy-on-write on `qemu`, `hyperv` and `vz` (on APFS), and on `firecracker` with reflinks, so they are instant and cost disk space only as the guest writes afterwards. Elsewhere a branch can cost a full copy, and on `wsl2` and `container` a snapshot too; see the table.

```sh
backroom up                              # boot and prepare the guest
backroom exec web-tests -- ./install-deps.sh
backroom snapshot create ready --stop    # stop it and snapshot the prepared disk
backroom up                              # run a test
backroom restore ready --stop            # throw the changes away, back to "ready"
backroom branch web-tests-b --stop       # a second VM from the same prepared disk
backroom up web-tests-b
```

## What is saved

Disk only. Memory, CPU state and running processes are never saved, so a restored or branched VM boots fresh from the saved disk. Saving a running VM's memory is a separate feature, [`pause --save`](../backends/pause-to-disk.md), and a VM saved that way refuses `snapshot`, `restore` and `branch` until `--stop` discards its memory.

The VM must be stopped. A running VM is refused with an error that names `--stop`; with `--stop`, backroom powers the guest off first. On most backends that is an immediate power-off, like pulling the plug: the guest does not flush, so what the snapshot holds is what had reached the disk. `vz` first asks the guest to shut down, up to 5 seconds for a Linux guest and up to 60 for a macOS guest, and `container` sends SIGTERM and waits one second. A signed-in macOS guest does not act on the request today (BACK-220); see [a clean stop of a macOS guest](../backends/macos.md#use-it). Stop the guest cleanly yourself first (for example `backroom exec web-tests -- sync`) when that matters.

After `restore` the VM is left stopped. Run `backroom up` to boot it again; `provision` steps do not run again if they had finished when the snapshot was taken.

## Branches share an identity

A branch has the same hostname, machine id, SSH host keys and Windows SID as its source, because its disk is the same. macOS guests get a new hardware machine identifier. A branch does not inherit the source's `ports` forwards, so a source and its branches can run together without fighting over host ports. On `vz` a branch also gets its own MAC address. A macOS branch keeps its source's login keychain and unlocks it with the account's password, so it can read what is saved there. Remapping forwards for a branch is not supported.

Regenerate whatever must be unique inside the guest before running several branches side by side on one network.

## How it works

| Backend | Method |
| --- | --- |
| `qemu` | The VM's qcow2 disk is an overlay. A snapshot or branch freezes it as a read-only layer and puts a new empty overlay on top. |
| `virtualbox`, `vmware` | The hypervisor's own snapshots of a stopped VM (disk state only). A branch is a full clone, not a layer, so it costs the whole disk. |
| `hyperv` | Differencing VHDX files. Hyper-V checkpoints are not used, because deleting one merges its disk into its parent. |
| `container` | The container tool commits the container to an image; a branch starts from that image. |
| `utm` | UTM's own snapshots, and `duplicate` for a branch. |
| `proxmox` | Proxmox snapshots, and a full clone for a branch. |
| `libvirt` | Internal qcow2 snapshots, and `vol-clone` for a branch. |
| `wsl2` | Full copies. A snapshot is `wsl --export` to a tar archive; a restore unregisters the distro and imports the archive again; a branch exports the source and imports it as a new distro. Each costs the size of the file system and the time to copy it. |
| `vz` | APFS clones of the disk, auxiliary storage and UEFI variables. Needs an APFS volume to be copy-on-write; elsewhere it falls back to a full copy. |
| `firecracker` | A copy of the raw disk: a reflink (copy-on-write) on btrfs or XFS with reflinks, otherwise a sparse copy. Snapshots live inside the VM's directory and go away with it. |

On `qemu` and `hyperv`, layers live in `<state dir>/layers/` and are shared: deleting a VM or a snapshot never breaks another VM or branch. A layer that no VM, snapshot or branch reaches is removed by the next snapshot, restore, delete or `down` once it is 10 minutes old, so a layer made in the last 10 minutes stays on disk until a later command. On `vz`, snapshots live inside the VM's directory and go away with it; a half-made one is removed by the next snapshot command.

Deep chains cost a little read speed on `qemu` and `hyperv`, since a read may walk the layers. Delete snapshots you no longer need.

An image with no persistent disk, such as the initramfs image from `make linux-arm64-image`, has nothing to snapshot: the commands run but guest files are gone after `restore` and absent in a branch. Use an image with a real disk, such as the [disk-backed arm64 Linux image](../images/linux-arm64-disk.md).

On `qemu`, a guest's UEFI variables and TPM state (Windows guests, and arm64 guests that boot from UEFI) are small files next to the disk. A snapshot keeps a copy of them in the VM's directory, `restore` puts them back, and a branch gets its own copy.

## Not covered

- A snapshot of running memory (see [`pause --save`](../backends/pause-to-disk.md) for keeping one VM across a restart).
- Moving a snapshot between hosts.
