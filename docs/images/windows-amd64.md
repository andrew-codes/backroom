---
title: Windows 11 amd64 for QEMU, Proxmox, libvirt and Hyper-V
order: 6
---

# Windows 11 amd64 for QEMU, Proxmox, libvirt and Hyper-V

The [`proxmox`](../backends/proxmox.md) and [`libvirt`](../backends/libvirt.md) backends run Windows 11 guests on a hypervisor in your lab, and the [`hyperv`](../backends/index.md#windows-hyper-v) backend runs them on a Windows host. The guest boots UEFI with a virtual TPM 2.0, has no display you need, and answers `exec`, `cp`, `snapshot`, `restore` and `branch` through the backroom agent on its first serial port (COM1).

backroom does not ship or download Windows. You supply a Windows 11 disk that you are licensed to use. The image stays in the local image store of the machine that runs backroom and on your hypervisor. `backroom image push` refuses to send a Windows image to a public-looking registry, see [registries](registry.md#windows-images-must-stay-private). Nothing publishes one by default.

## What the disk must contain

backroom boots a ready-to-boot disk, in `qcow2` or `raw`. It does not boot an install ISO. The disk must contain:

- Windows 11 amd64, installed, with a UEFI (GPT) layout. Proxmox and libvirt boot it with OVMF and a TPM 2.0, which is also what Windows 11 setup asks for, so a guest installed on either one already has the layout.
- The backroom guest agent, started at every boot as SYSTEM and listening on `\\.\COM1`.
- Optional: the [virtio-win](https://fedoraproject.org/wiki/Windows_Virtual_drivers) drivers `viostor` or `vioscsi` (disk) and `NetKVM` (network). Without them the guest boots from a SATA disk with an e1000e network card, which Windows has drivers for. With them, set `BACKROOM_PROXMOX_WINDOWS_DISK=scsi` and `BACKROOM_PROXMOX_WINDOWS_NIC=virtio` (libvirt: `virtio` for both) to boot faster. A disk with no virtio drivers cannot boot from a virtio bus; it stops with `INACCESSIBLE_BOOT_DEVICE`.

The built-in `qemu` driver runs the same image on any host that has QEMU: see [Run it with the qemu driver](#run-it-with-the-qemu-driver).

The agent serves its protocol on COM1 by default, so no extra drivers are needed for the agent channel. The qemu driver on a Mac uses a virtio-serial port instead, which is why the installer takes a `-Channel` argument.

## Build the disk from your ISO

This page builds the disk on a Mac or Linux host with `build.sh`. Building it on a Windows PC is not covered yet.

`images/windows-amd64/` is a scripted build, the amd64 counterpart of [Windows 11 ARM64 on a Mac](windows-arm64.md#build-the-image-from-your-iso). [Packer](https://developer.hashicorp.com/packer) boots your Windows 11 x64 ISO under QEMU with OVMF (UEFI), installs it unattended, adds the agent with `Install-Agent.ps1 -Channel com1`, closes the build-only WinRM access and shuts down. The result is the `windows-amd64.qcow2` that the next section wraps.

The build disk is SATA with an e1000e network card, both of which Windows has drivers for, so the build needs no virtio driver. The [virtio-win](https://fedoraproject.org/wiki/Windows_Virtual_drivers) ISO is optional: when you pass it, its `viostor`, `vioscsi`, `NetKVM`, `vioserial`, `Balloon` and `vioinput` drivers go into the driver store, so the finished image can also boot from virtio-scsi and virtio-net.

You need `qemu` (`qemu-system-x86_64` and `qemu-img`), Packer, and two files on a local disk:

```sh
brew install qemu
brew tap hashicorp/tap && brew install hashicorp/tap/packer
```

On Debian or Ubuntu, install QEMU, the UEFI firmware and the ISO tool Packer's answer disc needs (`build.sh --check` stops without xorriso), then Packer from HashiCorp's release:

```sh
sudo apt-get install -y qemu-system-x86 qemu-utils ovmf xorriso
```

- The Windows 11 x64 ISO you are licensed to use. QEMU locks the ISO while it runs, which a network share refuses (`Failed to lock byte 100`), so copy it to a local disk first. The build only reads it.
- Optionally the virtio-win ISO.

```sh
make agent-windows-amd64                         # bin/backroom-agent-amd64.exe
export PKR_VAR_windows_iso_path=$HOME/.cache/backroom/images/isos/Win11_x64.iso
export PKR_VAR_windows_iso_checksum=sha256:$(shasum -a 256 "$PKR_VAR_windows_iso_path" | cut -d' ' -f1)
export PKR_VAR_agent_binary=$PWD/bin/backroom-agent-amd64.exe
export PKR_VAR_windows_image_name="Windows 11 Pro"
export PKR_VAR_build_password="$(openssl rand -base64 24)"
export PKR_VAR_virtio_iso_path=$HOME/.cache/backroom/images/isos/virtio-win.iso   # optional
sh images/windows-amd64/build.sh --check         # tools, firmware and inputs, nothing is built
sh images/windows-amd64/build.sh                 # packer init and build
```

`windows_image_name` is an image name inside the ISO's `install.wim` (the generic install key is built in for `Windows 11 Home`, `Home N`, `Pro`, `Pro N`, `Enterprise`, `Education` and `Windows 11 Enterprise Evaluation`, which needs no key; any other name needs `PKR_VAR_windows_product_key`). The generic keys install but never activate Windows. The result is `images/windows-amd64/packer/output/windows-amd64/windows-amd64.qcow2`, a sparse 64 GiB disk (`PKR_VAR_vm_disk_size`).

`build.sh` picks the accelerator: `kvm` on a Linux host with `/dev/kvm`, `hvf` on an Intel Mac, otherwise `tcg`, software emulation. **On an Apple silicon Mac there is no x86 acceleration, so the install runs under emulation and takes hours.** `PKR_VAR_winrm_timeout` (default `8h`) is how long Packer waits for the finished install. On a machine with KVM the same build took 56 minutes on the Ubuntu 24.04 host in [Check 3 of the verification runbook](verification-runbook.md#check-3-ubuntu-2404-amd64-host-with-kvm).

`build.sh --debug` keeps the VM when the build fails and serves its screen on `vnc://127.0.0.1:5999` (macOS: Finder, Go, Connect to Server); it waits 25 minutes for WinRM unless `PKR_VAR_winrm_timeout` is set. Stop a kept VM with `pkill -f windows-amd64.qcow2`. Set `PACKER_LOG=1` to print the exact QEMU command line.

Like the arm64 image, this one is not sysprepped, and the build account is randomized and disabled before the VM powers off, with WinRM closed again. Automatic updates are off, see [Windows Update](#windows-update). The build fails if the image lacks the agent or its scheduled task, or if automatic updates are still on.

## Prepare the disk from a Windows 11 guest you already have

If you cannot run the scripted build, you need a Windows 11 amd64 VM that boots on Proxmox, libvirt, Hyper-V or QEMU. Install Windows into it the way you normally do. Then:

1. Build the agent on your machine and copy `backroom-agent-amd64.exe` and `images/windows-arm64/scripts/Install-Agent.ps1` into the guest (a shared folder, `scp` or a USB disk):

   ```sh
   make agent-windows-amd64        # bin/backroom-agent-amd64.exe
   ```

2. In the guest, in an elevated PowerShell:

   ```powershell
   powershell -ExecutionPolicy Bypass -File .\Install-Agent.ps1 -AgentPath .\backroom-agent-amd64.exe -Channel com1
   ```

   It copies the agent to `C:\backroom` and registers a scheduled task `BackroomAgent` that starts at boot as SYSTEM and restarts on failure.

   Then turn off automatic updates, so the guest never restarts for an update while backroom drives it (see [Windows Update](#windows-update)). Copy `images/windows-arm64/scripts/Disable-AutomaticUpdates.ps1` into the guest too and run:

   ```powershell
   powershell -ExecutionPolicy Bypass -File .\Disable-AutomaticUpdates.ps1
   ```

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

## Wrap it for Hyper-V

The `hyperv` backend boots a VHDX, not a qcow2. `make-hyperv-bundle.sh` takes the same disk and writes a dynamic VHDX with `disk_format: vhdx`:

```sh
sh images/windows-amd64/make-hyperv-bundle.sh images/windows-amd64/packer/output/windows-amd64/windows-amd64.qcow2 win11-amd64-hyperv.tar.gz
# prints sha256:<digest>
```

Copy the archive to the Windows host and import it there (`backroom.exe image import win11-amd64-hyperv.tar.gz win11-amd64:1 --digest sha256:<digest>`). Hyper-V's differencing disks cannot grow, so a guest's `resources.disk` must not exceed the image's disk (64 GiB by default). The agent serves on COM1, which Hyper-V exposes to the host as a named pipe; see [Windows (Hyper-V)](../backends/index.md#windows-hyper-v) and the [verification runbook](verification-runbook.md).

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

- `up` waits for the agent for 10 minutes by default for a Windows guest on `qemu`, `proxmox` and `libvirt`; on `hyperv` the wait is 2 minutes for every guest, which is a known limit: a slow Windows boot can time out there. Change it with `BACKROOM_BOOT_TIMEOUT=20m`.
- The guest needs at least 2 GiB of memory, 4 GiB or more in practice.
- `copy` mounts work, with a drive path as `target` (`C:\work`). `provision` runs `powershell` or `cmd`. `share` mounts are not supported on a remote guest. `ports` work through the agent channel on a Linux or macOS backroom host, see [forwarding ports](../backends/proxmox.md#forwarding-ports).

To check a real host end to end, run `scripts/verify-remote-guest.sh`, see [Proxmox VE](../backends/proxmox.md#verify-on-your-cluster).

## Windows Update

A guest from the scripted image never downloads, installs or restarts for an update on its own. With automatic updates on, a fresh guest starts on the month's cumulative update within minutes of boot. While the update installs, an `exec` that took 10 s takes up to three minutes. To finish, the guest restarts at a time Windows picks, sometimes twice. A restart closes COM1, so an `exec` or `cp` that is running fails (on Hyper-V with `guest agent: No process is on the other end of the pipe.`), and the guest does not answer for the minutes the update takes to shut down and boot.

`Disable-AutomaticUpdates.ps1` sets four group policies. Each one closes a path that the others leave open on Windows 11:

| Policy | Value | What it stops |
|---|---|---|
| Configure Automatic Updates: Disabled | `NoAutoUpdate` = 1 under `HKLM\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate\AU` | Windows updates, the cumulative update and its restart among them |
| Do not include drivers with Windows Updates | `ExcludeWUDriversInQualityUpdate` = 1 under `HKLM\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate` | Driver updates offered with Windows Update |
| Specify search order for device driver source locations: Do not search Windows Update | `SearchOrderConfig` = 0 under `HKLM\SOFTWARE\Policies\Microsoft\Windows\DriverSearching` | Drivers that Windows looks up for a device on its own |
| Turn off Automatic Download and Install of updates | `AutoDownload` = 2 under `HKLM\SOFTWARE\Policies\Microsoft\WindowsStore` | Microsoft Store app updates |

The Windows Update service stays on, so an update you ask for still installs: Check for updates in Settings, or `Add-WindowsCapability`, which downloads from Windows Update. On a guest a month behind, `Add-WindowsCapability` for OpenSSH Server downloaded more than 2 GB and took over ten minutes. An update you install yourself can still restart the guest. Microsoft Defender keeps its signatures current, and those updates never restart the guest.

To keep guests current, build the image again from a newer ISO. To let one guest update on its own, remove the first policy in a `provision` step: `Remove-ItemProperty -Path HKLM:\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate\AU -Name NoAutoUpdate`.

## Run it with the qemu driver

The `qemu` driver (the default on Linux, and `backend: qemu` anywhere else) boots a Windows 11 amd64 image on the local machine. It needs `qemu-system-x86_64` and `qemu-img`, OVMF (the x86-64 UEFI firmware) and `swtpm` on `PATH`. On Debian or Ubuntu: `sudo apt install qemu-system-x86 qemu-utils ovmf swtpm`. `backroom doctor --config` checks each of them and says what is missing. Use KVM (`/dev/kvm` readable) for a usable speed; under software emulation Windows takes far longer than the 10 minute boot wait.

The VM is close to the machine the Proxmox and libvirt backends define: `q35`, OVMF with a TPM 2.0 (swtpm), the Hyper-V enlightenments libvirt sets (under KVM), a SATA disk and an e1000e network card, and the agent on COM1 (the first serial port, exposed as `agent.sock` in the VM's directory). Each VM gets its own copy of the UEFI variable store and its own TPM state, so branches and snapshots do not share them.

- `backroom up` waits for the agent for 10 minutes (`BACKROOM_BOOT_TIMEOUT` changes it). The guest needs at least 2GiB of memory; Windows 11 wants 4GiB or more.
- A command line, its arguments and environment together must stay under about 3.8 KB: the COM1 port loses longer lines, so `exec` refuses a longer request with an error that names the limit. Put a long script in a file and `cp` it in.
- A guest listener behind a `ports` forward needs an inbound Windows Firewall rule, because the forward arrives through the guest's network card. Add it as a provision step, for example `name: firewall`, `shell: cmd` and `run: 'netsh advfirewall firewall add rule name=app dir=in action=allow protocol=TCP localport=8080'`.
- `cp` is slow: about 1 KB/s from the guest and a few KB/s into it, because the COM1 serial port has no flow control. Copy small files; put large data in the image or fetch it from inside the guest.
- `exec`, `cp`, `snapshot`, `restore`, `branch`, `pause --save` and `resume` work as on any other qemu guest. `mounts` need `mode: copy` (no 9p driver in Windows). `display.width` and `display.height` are refused: backroom neither sets nor verifies a screen size for this guest, and Windows' basic display driver keeps the mode the firmware picks.
- The disk is always SATA and the network card an e1000e, which Windows has drivers for. The qemu driver has no virtio setting.
- `BACKROOM_OVMF_CODE` and `BACKROOM_OVMF_VARS` point at the OVMF code and variable-store files when they are not where QEMU or the distribution installs them.
- A Windows amd64 guest on an Apple silicon Mac runs under software emulation, which is too slow to use.

The decision is recorded in `agent-docs/decisions/0047-qemu-runs-windows-amd64.md`.
