---
title: Windows 11 amd64 for QEMU, Proxmox, libvirt and Hyper-V
order: 6
---

# Windows 11 amd64 for QEMU, Proxmox, libvirt and Hyper-V

The [`proxmox`](../backends/proxmox.md) and [`libvirt`](../backends/libvirt.md) backends run Windows 11 guests on a hypervisor in your lab, and the [`hyperv`](../backends/index.md#windows-hyper-v) backend runs them on a Windows host. The guest boots UEFI with a virtual TPM 2.0, has no display you need, and answers `exec`, `cp`, `snapshot`, `restore` and `branch` through the backroom agent on its first serial port (COM1).

backroom does not ship or download Windows. You supply a Windows 11 disk that you are licensed to use. The image stays in the local image store of the machine that runs backroom and on your hypervisor. `backroom image push` refuses to send a Windows image to a public-looking registry, see [registries](registry.md#windows-images-must-stay-private). Nothing publishes one by default.

## What the disk must contain

backroom boots a ready-to-boot disk. It does not boot an install ISO. The disk format depends on the backend: `qcow2` or `raw` for QEMU, Proxmox and libvirt (the Packer build below makes a qcow2), `vhdx` for Hyper-V (the one-command build on a Windows PC makes a VHDX bundle, and `make-hyperv-bundle.sh` converts the Packer disk). The disk must contain:

- Windows 11 amd64, installed, with a UEFI (GPT) layout. Proxmox and libvirt boot it with OVMF and a TPM 2.0, which is also what Windows 11 setup asks for, so a guest installed on either one already has the layout.
- The backroom guest agent, started at every boot as SYSTEM and listening on `\\.\COM1`.
- Optional: the [virtio-win](https://fedoraproject.org/wiki/Windows_Virtual_drivers) drivers `viostor` or `vioscsi` (disk) and `NetKVM` (network). Without them the guest boots from a SATA disk with an e1000e network card, which Windows has drivers for. With them, set `BACKROOM_PROXMOX_WINDOWS_DISK=scsi` and `BACKROOM_PROXMOX_WINDOWS_NIC=virtio` (libvirt: `virtio` for both) to boot faster. A disk with no virtio drivers cannot boot from a virtio bus; it stops with `INACCESSIBLE_BOOT_DEVICE`.

The built-in `qemu` driver runs the same image on any host that has QEMU: see [Run it with the qemu driver](#run-it-with-the-qemu-driver).

The agent serves its protocol on COM1 by default, so no extra drivers are needed for the agent channel. The qemu driver on a Mac uses a virtio-serial port instead, which is why the installer takes a `-Channel` argument.

## Build the image on a Windows PC with Hyper-V

On a Windows PC with Hyper-V, one command in an elevated Windows PowerShell turns your Windows 11 x64 ISO into the archive that `backroom image import` accepts. It needs no Packer, QEMU or bash, and it never touches a disk other than the virtual disk it makes.

You need:

- An x64 PC running Windows 11 (or a Windows with the same DISM: the script refuses a DISM older than build 22000, because Microsoft supports applying an image only with a DISM at least as new as the image; update Windows to a build that has it). It needs the Hyper-V role on, Windows PowerShell 5.1 started with Run as administrator, and about 40 GiB free on a local fixed drive that receives the archive. A network share, a removable drive and a folder reached through a link are refused.
- The Windows 11 x64 ISO you are licensed to use, on a local disk. Microsoft's [Download Windows 11](https://www.microsoft.com/software-download/windows11) page has it.
- The guest agent, `backroom-agent-amd64.exe`. From a clone of this repository with Go, `make agent-windows-amd64` writes `bin/backroom-agent-amd64.exe`. Without `make`: `$env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'; go build -trimpath -o bin\backroom-agent-amd64.exe .\cmd\backroom-agent`.

Check first. `-Check` names what is missing and changes nothing: no disk, VM, mount or file is made.

```powershell
powershell -ExecutionPolicy Bypass -File images\windows-amd64\Build-HyperVImage.ps1 `
    -IsoPath D:\Win11_x64.iso -AgentPath bin\backroom-agent-amd64.exe -OutputDirectory D:\backroom-image -Check
```

Then run the same command without `-Check`. It prints each step with the elapsed time, and the archive's digest on the last line.

```powershell
powershell -ExecutionPolicy Bypass -File images\windows-amd64\Build-HyperVImage.ps1 `
    -IsoPath D:\Win11_x64.iso -AgentPath bin\backroom-agent-amd64.exe -OutputDirectory D:\backroom-image
backroom image import D:\backroom-image\windows-amd64.tar.gz win11-amd64:1 --digest sha256:<digest>
backroom image ls
```

`-Edition` picks the image inside the ISO's `install.wim` (default `Windows 11 Pro`; the script lists the names the ISO has when the one you ask for is missing). `-Locale` (default `en-US`) and `-TimeZone` (default `UTC`) go into the answer file. Keep the time zone `UTC`, see [Guest clock](#guest-clock). `-ArchiveName` renames the archive. `-FinishTimeoutMinutes` (default 60) is how long the single boot may take. `-KeepOnFailure` keeps the work folder for debugging.

What it does, in order:

1. Checks the host and every input, and refuses with a named reason before it makes anything.
2. Makes a new 64 GiB dynamic VHDX, mounts it, and checks that the disk it got is that file, of that size and still blank, before it partitions it (GPT: the MSR that Windows adds to a new GPT disk, the EFI system partition, Windows).
3. Applies the edition with `Expand-WindowsImage` and writes the boot files with `bcdboot`, with the UEFI fallback loader so a fresh VM finds it.
4. Stages the agent and the scripts in the guest and writes an answer file that skips first-run setup. A `SetupComplete.cmd` starts the finishing script as SYSTEM when setup ends, so no account has to log on. Microsoft documents one exception: Windows does not run `SetupComplete.cmd` on a non-Enterprise edition installed with an OEM product key. The build uses no key, but if the finishing script never runs, the build waits for `-FinishTimeoutMinutes` and then fails with a message saying so.
5. Boots the disk once in a temporary Hyper-V VM with no network. Inside it, [`Disable-AutomaticUpdates.ps1`](#windows-update) runs first, then [`Disable-DisplayTimeout.ps1`](#idle-display), then `Install-Agent.ps1 -Channel com1`, then the built-in administrator (found by its well-known ID, so a non-English ISO works) is locked, the finishing script and answer file are deleted, and the VM shuts down.
6. Mounts the disk read-only to confirm the guest finished, compacts it, and writes `manifest.json` and the `tar.gz` beside its final name, then moves it into place only if no file of that name exists.

It changes no disk except the VHDX it made, refuses any other, detaches the VHDX and the ISO it mounted and removes the temporary VM on every failure (including Ctrl+C), then checks each is gone. An ISO that was already mounted when you started is used as it is and left mounted. When it cannot confirm that, or cannot delete the work folder, it fails and names what is left, and keeps the folder. It writes only inside the `-OutputDirectory` you gave: its work folder is a subfolder that it deletes at the end, and DISM's scratch space and log are kept there too. A failure leaves one log file named after the run in that folder. It never overwrites an existing archive, and it refuses a drive root, a network or removable drive, a folder reached through a link, and a folder under Windows or Program Files as the output folder. The disk number is never trusted alone: each write goes through the disk object it checked, and the check runs again before the next one.

This archive is a Hyper-V bundle (`manifest.json` with `os` `windows` and a `windows.vhdx`). It is not the Packer bundle: the [Packer build](#build-the-disk-from-your-iso) makes a qcow2 that `make-bundle.sh` wraps for QEMU, Proxmox and libvirt, and `make-hyperv-bundle.sh` converts that to a VHDX for Hyper-V. The two Windows images differ in three ways: this one keeps no WinRM or virtio drivers, it is built from `install.wim` rather than by Windows Setup, and the build account is locked the same way but by `Finish-Image.ps1`. Like the other, it is not sysprepped for reuse beyond backroom.

### Measured

On a Windows 11 PC with Hyper-V (build 26300, whose DISM was build 26100 while the ISO's Windows was build 26300: the script warned and the apply worked; a local SSD), built from Microsoft's Windows 11 Enterprise evaluation ISO (8.2 GB; it has one edition, `Windows 11 Enterprise Evaluation`, so `-Edition` named it). The temporary build VM used two virtual CPUs; the imported guest used four:

| Step | Time |
|---|---|
| `Expand-WindowsImage` and `bcdboot` | 5 min 1 s |
| One boot in the temporary VM, to finish | 5 min 40 s |
| Check the disk, compact, `manifest.json` and `tar.gz` | 6 min |
| Whole command | 17 min 2 s |
| `backroom image import` | 1 min 27 s |

The archive is 7.44 GiB (7,986,849,788 bytes). An earlier build measured the VHDX in it at 14.9 GiB on disk (64 GiB virtual), the work folder at 16 GiB at its largest and the ISO at about 8 GiB. With `BACKROOM_BOOT_TIMEOUT=10m`, `up` took 56 s, `exec` about 3 s, `cp` 2 to 6 s for a small file, `screenshot` 4 s and a guest restart 38 s until the agent answered again. The guest shows the lock screen: its only account is locked on purpose, and the agent needs no logon.

### If it fails

- `not elevated`: start PowerShell with Run as administrator. The Hyper-V cmdlets also need a launcher that gives you the real administrator token.
- The work folder and the folder that holds `BACKROOM_HOME` must be readable by SYSTEM, because the Hyper-V service opens the disk as SYSTEM. Your profile folder already grants it. On a folder that does not, `up` stops with a message that says so, and `icacls "<folder>" /grant "*S-1-5-18:(OI)(CI)F"` fixes it.
- A failed build prints the reason, removes its work folder and keeps a log named after the run (`<id>-backroom-finish.log` from the guest, `<id>-dism.log`) in the output folder. `-KeepOnFailure` keeps the whole work folder, detached, so you can mount the VHDX and read `Windows\Temp\backroom-finish.log`.
- The script says which edition names the ISO has when `-Edition` does not match one.

### Build on a Windows PC

These are the steps of the [Windows getting-started guide](../getting-started/windows.md), in the demo folder it creates.

Download the ISO yourself, then set `$iso` to its local path. The builder defaults to Windows 11 Pro; use `-Edition` if your ISO names another edition. It prints the available names when the requested edition is absent. The output folder must be a new or empty folder on a local fixed drive.

```powershell
$iso = 'C:\path\to\Win11_x64.iso'
Set-Location "$demo\source"
powershell -ExecutionPolicy Bypass -File images\windows-amd64\Build-HyperVImage.ps1 -IsoPath $iso -AgentPath bin\backroom-agent-amd64.exe -OutputDirectory "$demo\windows-image" -Check
powershell -ExecutionPolicy Bypass -File images\windows-amd64\Build-HyperVImage.ps1 -IsoPath $iso -AgentPath bin\backroom-agent-amd64.exe -OutputDirectory "$demo\windows-image"
Set-Location $demo
backroom image import .\windows-image\windows-amd64.tar.gz win11:1
```

The image builder uses a temporary VM and deletes it after the build. It turns off automatic Windows updates in the image; maintain and rebuild the image as described in [Windows Update](#windows-update). For build options, failures and cleanup, see [the full recipe](#build-the-image-on-a-windows-pc-with-hyper-v).

Then go back to [step 4 of the Windows guide](../getting-started/windows.md#4-define-a-guest-once-per-project).

## Build the disk from your ISO

This section builds the disk on a Mac or Linux host with `build.sh`. To build on a Windows PC instead, use the [native Hyper-V recipe](#build-the-image-on-a-windows-pc-with-hyper-v) above.

`images/windows-amd64/` is a scripted build, the amd64 counterpart of [Windows 11 ARM64 on a Mac](windows-arm64.md#build-the-image-from-your-iso). [Packer](https://developer.hashicorp.com/packer) boots your Windows 11 x64 ISO under QEMU with OVMF (UEFI), installs it unattended, adds the agent with `Install-Agent.ps1 -Channel com1`, closes the build-only WinRM access and shuts down. The result is the `windows-amd64.qcow2` that the next section wraps.

The build disk is SATA with an e1000e network card, both of which Windows has drivers for, so the build needs no virtio driver. The [virtio-win](https://fedoraproject.org/wiki/Windows_Virtual_drivers) ISO is optional: when you pass it, its `viostor`, `vioscsi`, `NetKVM`, `vioserial`, `Balloon` and `vioinput` drivers go into the driver store, so the finished image can also boot from virtio-scsi and virtio-net.

You need `qemu` (`qemu-system-x86_64` and `qemu-img`), Packer, and two files on a local disk:

On a Mac only:

```sh
brew install qemu
brew tap hashicorp/tap && brew install hashicorp/tap/packer
```

On Debian or Ubuntu, install the tools as in [Build on Linux](#build-on-linux).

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

`windows_image_name` is an image name inside the ISO's `install.wim` (the generic install key is built in for `Windows 11 Home`, `Home N`, `Pro`, `Pro N`, `Enterprise`, `Education` and `Windows 11 Enterprise Evaluation`, which needs no key; any other name needs `PKR_VAR_windows_product_key`). The generic keys install but never activate Windows. `PKR_VAR_windows_timezone` is the image's time zone, `UTC` by default; keep it, see [Guest clock](#guest-clock). The result is `images/windows-amd64/packer/output/windows-amd64/windows-amd64.qcow2`, a sparse 64 GiB disk (`PKR_VAR_vm_disk_size`).

`build.sh` also finds the UEFI firmware, and `--check` prints the two files it chose. QEMU 11.2 has the x86-64 code image but no variable store template for it, so the build then uses the copy in this repository. To use other files, set both `PKR_VAR_efi_firmware_code` and `PKR_VAR_efi_firmware_vars`.

`build.sh` picks the accelerator: `kvm` on a Linux host with `/dev/kvm`, `hvf` on an Intel Mac, otherwise `tcg`, software emulation. **On an Apple silicon Mac there is no x86 acceleration, so the install runs under emulation and takes hours.** `PKR_VAR_winrm_timeout` (default `8h`) is how long Packer waits for the finished install. On a machine with KVM the same build took 56 minutes on the Ubuntu 24.04 host in [Check 3 of the verification runbook](verification-runbook.md#check-3-ubuntu-2404-amd64-host-with-kvm).

`build.sh --debug` keeps the VM when the build fails and serves its screen on `vnc://127.0.0.1:5999` (macOS: Finder, Go, Connect to Server); it waits 25 minutes for WinRM unless `PKR_VAR_winrm_timeout` is set. Stop a kept VM with `pkill -f windows-amd64.qcow2`. Set `PACKER_LOG=1` to print the exact QEMU command line.

Like the arm64 image, this one is not sysprepped, and the build account is randomized and disabled before the VM powers off, with WinRM closed again. Automatic updates are off, see [Windows Update](#windows-update), and the display stays on, see [Idle display](#idle-display). The build fails if the image lacks the agent or its scheduled task, if automatic updates are still on, or if the display timeout is not 0.

## Build on Linux

These are the steps of the [Linux getting-started guide](../getting-started/linux.md), in the folder its step 1 makes. Install QEMU, the UEFI firmware, `swtpm`, `make` and the ISO tool that Packer's answer disc needs (`build.sh --check` stops without `xorriso`):

```sh
sudo apt-get install -y qemu-system-x86 qemu-utils ovmf swtpm xorriso make
```

Install Packer from [HashiCorp's release](https://developer.hashicorp.com/packer/install). Then go to the clone:

```sh
cd ~/backroom-demo/backroom
```

In that folder, follow [Build the disk from your ISO](#build-the-disk-from-your-iso), and skip its Mac commands. Then wrap the disk and import it:

```sh
sh images/windows-amd64/make-bundle.sh images/windows-amd64/packer/output/windows-amd64/windows-amd64.qcow2 win11-amd64.tar.gz
backroom image import win11-amd64.tar.gz win11-amd64:1
```

Then go back to [step 4 of the Linux guide](../getting-started/linux.md#4-define-a-guest-once-per-project).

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

   Then keep the display on, so a screenshot of an idle guest is not black (see [Idle display](#idle-display)):

   ```powershell
   powercfg /change monitor-timeout-ac 0
   powercfg /change monitor-timeout-dc 0
   ```

   Then set the time zone to UTC, so the guest's clock is right on every host (see [Guest clock](#guest-clock)):

   ```powershell
   Set-TimeZone -Id UTC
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

- `up` waits for the agent for 10 minutes by default for a Windows guest. Change it with `BACKROOM_BOOT_TIMEOUT=20m`.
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

## Idle display

A guest from the scripted image keeps its display on, so a screenshot shows the guest's screen however long nobody has used it. By default, Windows 11 turns the display off after 5 minutes without keyboard or mouse input, and `backroom exec` does not count as input. After that, `backroom screenshot` returns a black picture.

`Disable-DisplayTimeout.ps1` sets the display timeout to 0, which means never, for mains and battery power: `powercfg /change monitor-timeout-ac 0` and `powercfg /change monitor-timeout-dc 0`.

An image built before the scripts set this still has the timeout. Build the image again, or run the two commands in a `provision` step. If a guest's display is already off, send a key to turn it on: `backroom input key <name> escape`.

## Guest clock

A Windows guest on `qemu`, `libvirt`, `proxmox`, `virtualbox` or `vmware` gets a hardware clock on UTC, so it shows the same moment as its host, whatever time zone the host is in. Windows reads that clock as the local time of its own time zone, which is UTC in the image. On a host 5 hours behind UTC, a guest booted by an earlier version of backroom was 5 hours behind, because its hardware clock was on the host's local time. The clock is measured on `qemu`, `libvirt` and `proxmox`. It is not measured live on `virtualbox` or `vmware`, where backroom sets what each product documents for a UTC clock.

`proxmox`, `virtualbox` and `vmware` keep the clock setting from `up`. A guest that an earlier version of backroom made there, and a branch of it, keeps the local clock until `down` and `up`.

Keep the image's time zone UTC. An image with another time zone reads the UTC clock as its own local time, so on those drivers it is off by that zone's UTC offset. On `hyperv`, Hyper-V's time synchronization service sets the clock: a Windows 11 guest was within 0.24 seconds of its host two minutes after `up`.

Measured on an Ubuntu 24.04 host with KVM, QEMU 11.1.2 and libvirt 12.8.0, with a Windows 11 guest. Each row is the guest's clock against the host's right after `up`, with the host's time zone set by `TZ`:

| Host time zone | Driver | Earlier version | This version |
| --- | --- | --- | --- |
| America/New_York, UTC-5 | `qemu` | 18,000 s behind | 0.1 s behind |
| Asia/Tokyo, UTC+9 | `qemu` | 32,400 s ahead | 0.2 s behind |
| Asia/Kolkata, UTC+5:30 | `qemu` | not run | 0.5 s ahead |
| America/New_York, UTC-5 | `libvirt` | 18,001 s behind | 0.1 s behind |

On a Proxmox VE 9.3.1 node that was itself a virtual machine, a Windows 11 guest was 18,000 s behind its New York host and 32,400 s ahead of its Tokyo one before this change, and within 2.3 s of both after it. Commands are slow there, so each reading is only that precise.

A Windows guest that an earlier version saved to disk resumes, and `resume` sets its clock: 0.2 to 0.4 s behind after a save of 20 s. Its next fresh boot gets the UTC clock.

## Run it with the qemu driver

The `qemu` driver (the default on Linux, and `backend: qemu` anywhere else) boots a Windows 11 amd64 image on the local machine. It needs `qemu-system-x86_64` and `qemu-img`, OVMF (the x86-64 UEFI firmware) and `swtpm` on `PATH`. On Debian or Ubuntu: `sudo apt install qemu-system-x86 qemu-utils ovmf swtpm`. `backroom doctor --config` checks each of them and says what is missing. Use KVM (`/dev/kvm` readable) for a usable speed; under software emulation Windows takes far longer than the 10 minute boot wait.

The VM is close to the machine the Proxmox and libvirt backends define: `q35`, OVMF with a TPM 2.0 (swtpm), the Hyper-V enlightenments libvirt sets (under KVM), a SATA disk and an e1000e network card, a UTC clock (see [Guest clock](#guest-clock)), and the agent on COM1 (the first serial port, exposed as `agent.sock` in the VM's directory). Each VM gets its own copy of the UEFI variable store and its own TPM state, so branches and snapshots do not share them.

- `backroom up` waits for the agent for 10 minutes (`BACKROOM_BOOT_TIMEOUT` changes it). The guest needs at least 2GiB of memory; Windows 11 wants 4GiB or more.
- A command line, its arguments and environment together must stay under about 3.8 KB: the COM1 port loses longer lines, so `exec` refuses a longer request with an error that names the limit. Put a long script in a file and `cp` it in.
- A guest listener behind a `ports` forward needs an inbound Windows Firewall rule, because the forward arrives through the guest's network card. Add it as a provision step, for example `name: firewall`, `shell: cmd` and `run: 'netsh advfirewall firewall add rule name=app dir=in action=allow protocol=TCP localport=8080'`.
- `cp` is slow: about 1 KB/s from the guest and a few KB/s into it, because the COM1 serial port has no flow control. Copy small files; put large data in the image or fetch it from inside the guest.
- `exec`, `cp`, `snapshot`, `restore`, `branch`, `pause --save` and `resume` work as on any other qemu guest. `mounts` need `mode: copy` (no 9p driver in Windows). `display.width` and `display.height` are refused: backroom neither sets nor verifies a screen size for this guest, and Windows' basic display driver keeps the mode the firmware picks.
- The disk is always SATA and the network card an e1000e, which Windows has drivers for. The qemu driver has no virtio setting.
- `BACKROOM_OVMF_CODE` and `BACKROOM_OVMF_VARS` point at the OVMF code and variable-store files when they are not where QEMU or the distribution installs them. Set both or neither.
- QEMU 11.2 has the x86-64 UEFI code image but no variable store template for it. backroom then uses the template it carries, which has the same content as the one in older QEMU versions, so you do not need an override.
- A Windows amd64 guest on an Apple silicon Mac runs under software emulation, which is too slow to use.

The decision is recorded in `agent-docs/decisions/0047-qemu-runs-windows-amd64.md`.
