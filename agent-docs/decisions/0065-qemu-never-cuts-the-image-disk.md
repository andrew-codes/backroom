# 0065 - The qemu driver never cuts the image's disk

Status: accepted. Applies to the `qemu` driver and to `doctor --config` for it. Closes, for a qcow2 disk, the kind of registry gap that 0055 lists for `vhdx`.

- Symptom: with no `resources.disk`, a guest from an image whose disk is bigger than 20 GiB did not boot. Windows 11 (64 GiB disk) stopped with `INACCESSIBLE_BOOT_DEVICE`. A Debian guest (24 GiB disk) stopped after "Welcome to GRUB!". `up` failed only when its boot timeout ended or the guest gave up, with "guest agent not ready", and `doctor --config` said yes to a 20GiB disk.
- Cause: `config.Parse` fills an omitted `resources.disk` with 20 GiB, and `Create` passed that to `qemu-img create -b`. qemu-img makes an overlay smaller than its backing image without a word. Everything past 20 GiB is gone for the guest: the end of its file system, and the backup partition table.
- Rule: the guest's disk is never smaller than the image's disk, nor than the size the definition asks for.
  - Omitted: the larger of 20 GiB and the image's own size. A small image still grows to 20 GiB, as the docs always said.
  - Written and smaller than the image's disk: refused in the `resources` field, with the smallest size that works. A written `20GiB` counts as written.
  - Written and equal or bigger: used as it is.
- `config.Resources.DiskOmitted` keeps what the default erases. `Parse` sets it; it is not in the file and not in any output.
- `backend.QEMUDiskBytes` is the only place with the rule. `checkQEMUResources` calls it for the verdict, `Create` for the size it hands to qemu-img, and `doctor` for the size it prints.
- `backend.DiskVirtualSize` reads the size: raw from the file's length, qcow2 from the header (`image.QCOW2VirtualSize`), and `vmdk`, `vdi` and `vhd` with `qemu-img info`. `Create` stops when it cannot read the size.
- A disk that is only in a registry: `registry.Client.Inspect` reads the first bytes of the disk's first layer when it is a qcow2, so doctor refuses a size that is too small before a 20 GB download. Layers are plain chunks of the file, so the header is at the start. Those bytes are not checked against the layer's digest; `up` compares again after the pull, which does check it. For `vhdx`, `vmdk`, `vdi` and `vhd` doctor still says that it could not compare.

## Limits

- A VM made before this change keeps its cut disk. `up` starts it as it was created; `down` and `up` make it again.
- `libvirt` follows the same rule: `checkLibvirtDisk` calls `QEMUDiskBytes`, `remoteBackend.Create` reads the image's size with `DiskVirtualSize` and hands the result to the hypervisor as the volume's capacity. Proxmox only grows a disk and is not changed.
- `hyperv` and `utm` have their own rules in `definition_rules.go` and are not changed here.

## Rejected

- Raising a written size that is too small to the image's size. The definition would say one size and the guest would have another.
- Dropping the 20 GiB default for `qemu`, so that an omitted size is always the image's. A 4 GiB Linux image would then have no room to work in, and guests that grow their root file system on first boot rely on it.
- Recording the disk's size in the bundle manifest. Images that exist do not have it, and the disk file already says it.
