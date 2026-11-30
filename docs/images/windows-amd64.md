---
title: Windows 11 amd64 for Proxmox and libvirt
order: 6
---

# Windows 11 amd64 for Proxmox and libvirt

The [`proxmox`](../backends/proxmox.md) and [`libvirt`](../backends/libvirt.md) backends run Windows 11 guests on a hypervisor in your lab. The guest boots UEFI with a virtual TPM 2.0, has no display you need, and answers `exec`, `cp`, `snapshot`, `restore` and `branch` through the backroom agent on its first serial port (COM1).

backroom does not ship or download Windows. You supply a Windows 11 disk that you are licensed to use. The image stays in the local image store of the machine that runs backroom and on your hypervisor. `backroom image push` refuses to send a Windows image to a public-looking registry, see [registries](registry.md#windows-images-must-stay-private). Nothing publishes one by default.

## What the disk must contain

backroom boots a ready-to-boot disk, in `qcow2` or `raw`. It does not boot an install ISO. The disk must contain:

- Windows 11 amd64, installed, with a UEFI (GPT) layout. Proxmox and libvirt boot it with OVMF and a TPM 2.0, which is also what Windows 11 setup asks for, so a guest installed on either one already has the layout.
- The backroom guest agent, started at every boot as SYSTEM and listening on `\\.\COM1`.
- Optional: the [virtio-win](https://fedoraproject.org/wiki/Windows_Virtual_drivers) drivers `viostor` or `vioscsi` (disk) and `NetKVM` (network). Without them the guest boots from a SATA disk with an e1000e network card, which Windows has drivers for. With them, set `BACKROOM_PROXMOX_WINDOWS_DISK=scsi` and `BACKROOM_PROXMOX_WINDOWS_NIC=virtio` (libvirt: `virtio` for both) to boot faster. A disk with no virtio drivers cannot boot from a virtio bus; it stops with `INACCESSIBLE_BOOT_DEVICE`.

The agent serves its protocol on COM1 by default, so no extra drivers are needed for the agent channel. The qemu driver on a Mac uses a virtio-serial port instead, which is why the installer takes a `-Channel` argument.

## Prepare the disk from a Windows 11 guest you already have

You need a Windows 11 amd64 VM that boots on Proxmox, libvirt, Hyper-V or QEMU. Install Windows into it the way you normally do. Then:

1. Build the agent on your machine and copy `backroom-agent-amd64.exe` and `images/windows-arm64/scripts/Install-Agent.ps1` into the guest (a shared folder, `scp` or a USB disk):

   ```sh
   make agent-windows-amd64        # bin/backroom-agent-amd64.exe
   ```

2. In the guest, in an elevated PowerShell:

   ```powershell
   powershell -ExecutionPolicy Bypass -File .\Install-Agent.ps1 -AgentPath .\backroom-agent-amd64.exe -Channel com1
   ```

   It copies the agent to `C:\backroom` and registers a scheduled task `BackroomAgent` that starts at boot as SYSTEM and restarts on failure.

3. The guest needs a COM1 for the agent to open. Give the VM a serial port: in Proxmox `qm set <vmid> --serial0 socket`, in libvirt a `<serial type='pty'>`, in Hyper-V `Set-VMComPort`. backroom adds it itself when it creates a guest from the finished image.
4. Shut the guest down cleanly and take its disk: a Proxmox disk exported with `qemu-img convert -O qcow2 /dev/pve/vm-<id>-disk-0 windows.qcow2`, the libvirt volume file, or a Hyper-V `.vhdx`.

The image is not sysprepped. backroom guests are ephemeral copies that are never joined to a domain, so skipping generalize keeps boot fast and avoids first-boot setup screens. Every guest from one image therefore shares the same machine SID and computer name.

## Wrap and register the image

```sh
sh images/windows-amd64/make-bundle.sh windows.qcow2 win11-amd64.tar.gz
# prints sha256:<digest>
backroom image import win11-amd64.tar.gz win11-amd64:1 --digest sha256:<digest>
backroom image ls
```

`make-bundle.sh` converts a VHDX, VMDK or raw disk to qcow2 with `qemu-img convert` and writes the manifest:

```json
{ "schema": 1, "arch": "amd64", "os": "windows", "disk": "windows.qcow2", "disk_format": "qcow2" }
```

## How the image reaches Proxmox or libvirt

The bundle's disk is uploaded by the backend on the first `up`, once per image:

- Proxmox: through the API into the import storage (`BACKROOM_PROXMOX_IMPORT_STORAGE`, default `local`, which needs the `import` content type), wrapped in an OVA named after the disk's digest, because Proxmox accepts no other import file type. A 30 GiB disk takes as long as 30 GiB takes over your link to the node, and the import storage needs that much free space, plus room in the import working storage for one extracted copy while `up` runs. See [how the disk reaches Proxmox](../backends/proxmox.md#how-the-disk-reaches-proxmox). Every guest then clones from that file into its own disk on `BACKROOM_PROXMOX_STORAGE`.
- libvirt: through `virsh vol-upload` into the pool, as a volume named after the digest. Each guest is a qcow2 volume backed by it.

Both skip the upload when the file is already there, so a second `up` from the same image uploads nothing.

## Run it

```yaml
version: 1
name: win-test
backend: proxmox   # or libvirt
image:
  name: win11-amd64
  tag: "1"
resources:
  cpus: 4
  memory: 8GiB
  disk: 64GiB
```

```sh
backroom doctor --config backroom.yaml
backroom up
backroom exec win-test -- cmd /c ver
backroom exec win-test -- powershell -NoProfile -Command "Get-ComputerInfo | Select-Object WindowsProductName"
backroom down
```

- `up` waits for the agent for 10 minutes by default for a Windows guest. Change it with `BACKROOM_BOOT_TIMEOUT=20m`.
- The guest needs at least 2 GiB of memory, 4 GiB or more in practice.
- `copy` mounts work, with a drive path as `target` (`C:\work`). `provision` runs `powershell` or `cmd`. `share` mounts are not supported on a remote guest. `ports` work through the agent channel on a Linux or macOS backroom host, see [forwarding ports](../backends/proxmox.md#forwarding-ports).

To check a real host end to end, run `scripts/verify-remote-guest.sh`, see [Proxmox VE](../backends/proxmox.md#verify-on-your-cluster).
