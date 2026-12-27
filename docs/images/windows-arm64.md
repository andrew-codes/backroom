---
title: Windows 11 ARM64 on a Mac
order: 5
---

# Windows 11 ARM64 on a Mac

backroom can run a Windows 11 for ARM guest on an Apple silicon Mac. Apple's Virtualization framework cannot run Windows, so these guests use the [QEMU backend](../backends/index.md) with the Hypervisor.framework accelerator (`hvf`). The guest boots UEFI without a TPM (see [No TPM on a Mac](#no-tpm-on-a-mac)), is headless, and never takes focus or moves the cursor on the Mac.

backroom does not ship or download Windows. You supply a Windows 11 ARM64 ISO or a ready disk that you are licensed to use. Images stay on your machine.

## What backroom runs

backroom boots a ready-to-boot disk, in `qcow2` (or a VHDX that you convert). It does not boot an install ISO. The disk must contain:

- Windows 11 ARM64, installed, with a UEFI (GPT) layout.
- The virtio-win drivers `viostor`, `NetKVM` and `vioserial` (the disk, network and the guest channel).
- The backroom guest agent (`backroom-agent.exe`, built for `windows/arm64`), started at every boot as SYSTEM.
- Automatic updates turned off, so the guest never restarts for an update while backroom drives it: a restart cuts off a running `exec` or `cp`. `images/windows-arm64/scripts/Disable-AutomaticUpdates.ps1` does it, see [Windows Update](windows-amd64.md#windows-update).
- The display timeout set to 0, so a screenshot of an idle guest is not black. `images/windows-arm64/scripts/Disable-DisplayTimeout.ps1` does it, see [Idle display](windows-amd64.md#idle-display).

You can build such a disk from your own ISO with the scripted flow below, or bring your own.

## Install the host tools

```sh
brew install qemu swtpm
```

`qemu` provides `qemu-system-aarch64`, `qemu-img` and the UEFI firmware. `swtpm` is only needed by a guest that runs on a host where QEMU can attach a TPM; the build script checks for it on a Mac too and refuses to start without it (see [No TPM on a Mac](#no-tpm-on-a-mac)). Check them:

```sh
qemu-system-aarch64 --version && qemu-img --version && swtpm --version
```

If the UEFI firmware is not found (`edk2-aarch64-code.fd` and `edk2-aarch64-vars.fd` under the QEMU share directory; before QEMU 11.2 the second file is named `edk2-arm-vars.fd`), point backroom at it with `BACKROOM_UEFI_CODE` and `BACKROOM_UEFI_VARS`.

## Build the image from your ISO

You need a Windows 11 ARM64 ISO, the [virtio-win ISO](https://fedoraproject.org/wiki/Windows_Virtio_Drivers) (it includes ARM64 drivers) and [Packer](https://developer.hashicorp.com/packer). The flow lives in `images/windows-arm64/`:

Packer is no longer in Homebrew core. Install it from the HashiCorp tap:

```sh
brew tap hashicorp/tap && brew install hashicorp/tap/packer
```

`images/windows-arm64/build.sh --check` verifies that `qemu-system-aarch64`, `qemu-img`, `swtpm` and `packer` are on `PATH` and prints the exact install command for each one that is missing. Then build:

```sh
make agent-windows-arm64                      # bin/backroom-agent.exe
export PKR_VAR_windows_iso_path=$HOME/isos/Win11_ARM64.iso
export PKR_VAR_windows_iso_checksum=sha256:<sha256 of that ISO>
export PKR_VAR_virtio_iso_path=$HOME/isos/virtio-win.iso
export PKR_VAR_agent_binary=$PWD/bin/backroom-agent.exe
export PKR_VAR_windows_image_name="Windows 11 Pro"
export PKR_VAR_build_password="$(openssl rand -base64 24)"
sh images/windows-arm64/build.sh              # checks the tools, then packer init and build
```

Packer boots the ISO under QEMU with `hvf`, installs Windows unattended with an answer file rendered in memory (never written to the repository), installs the virtio drivers and the agent, turns off automatic updates and the display timeout, and shuts down. The shutdown closes the build-only WinRM access and randomizes and disables the build account first, and only then powers the VM off. The result is `images/windows-arm64/packer/output/windows-arm64/windows-arm64.qcow2`.

The image is not sysprepped. backroom VMs are ephemeral copy-on-write copies that are never joined to a domain, so skipping generalize keeps boot fast and avoids first-boot setup screens. Every VM from one image therefore shares the same machine SID and computer name.

## Build on a Mac

These are the steps of the [macOS getting-started guide](../getting-started/macos.md), in the clone its step 1 makes.

Windows runs on QEMU with the Hypervisor framework (`hvf`), not on `vz`, because Apple's framework cannot run Windows. backroom does not ship or download Windows. You need a Windows 11 ARM64 ISO that you are licensed to use, and the virtio-win ISO for its ARM64 drivers.

Install the host tools. `swtpm` is installed because the build script checks for it; a Mac guest runs without a TPM (see [no TPM on a Mac](#no-tpm-on-a-mac)):

```sh
brew install qemu swtpm
brew tap hashicorp/tap && brew install hashicorp/tap/packer
```

Get the two ISOs. Download the Windows 11 ARM64 ISO from Microsoft's Windows 11 download page, choosing the ARM64 edition, and the virtio-win ISO from the [Fedora virtio-win page](https://fedoraproject.org/wiki/Windows_Virtio_Drivers). Save them in `~/isos` under these exact names: `Win11_ARM64.iso` and `virtio-win.iso`.

Print the Windows ISO's SHA-256 and compare it with the checksum Microsoft publishes for that ISO. Do not build with a file whose hash does not match:

```sh
shasum -a 256 ~/isos/Win11_ARM64.iso
```

On backroom 1.3.1 with Homebrew's QEMU 11.2, the build stops early because it looks only for `edk2-arm-vars.fd`, while Homebrew ships `edk2-aarch64-vars.fd`. Set the Packer variable to Homebrew's file before the build. This is the override the 1.3.1 Windows build ran with, and it finished. `main` looks for both names.

```sh
export PKR_VAR_efi_firmware_vars="$(brew --prefix)/share/qemu/edk2-aarch64-vars.fd"
```

Check the tools, then build from the clone. The build runs unattended. Packer waits up to 90 minutes for Windows to answer over WinRM before it gives up, so expect a long run. The build takes the ISO checksum from the file you have, and Packer checks the ISO against it:

```sh
cd ~/backroom-src
sh images/windows-arm64/build.sh --check
make agent-windows-arm64
export PKR_VAR_windows_iso_path="$HOME/isos/Win11_ARM64.iso"
export PKR_VAR_windows_iso_checksum="sha256:$(shasum -a 256 "$HOME/isos/Win11_ARM64.iso" | awk '{print $1}')"
export PKR_VAR_virtio_iso_path="$HOME/isos/virtio-win.iso"
export PKR_VAR_agent_binary="$PWD/bin/backroom-agent.exe"
export PKR_VAR_windows_image_name="Windows 11 Pro"
export PKR_VAR_build_password="$(openssl rand -base64 24)"
sh images/windows-arm64/build.sh
```

`build.sh --check` only verifies that `qemu-system-aarch64`, `qemu-img`, `swtpm` and `packer` are on `PATH`, and prints the install command for any that is missing.

The finished disk is written to **`images/windows-arm64/packer/output/windows-arm64/windows-arm64.qcow2`**, inside your clone. The path is relative to the repository root, not to the `output` folder the script uses internally.

Wrap the disk into a bundle and import it. The bundle's digest is the SHA-256 of the bundle file itself, which the command computes:

```sh
sh images/windows-arm64/make-bundle.sh "$PWD/images/windows-arm64/packer/output/windows-arm64/windows-arm64.qcow2" "$HOME/backroom-guests/win11-arm64.tar.gz"
backroom image import "$HOME/backroom-guests/win11-arm64.tar.gz" win11-arm64:1 --digest "sha256:$(shasum -a 256 "$HOME/backroom-guests/win11-arm64.tar.gz" | awk '{print $1}')"
```

If the build stops, see the diagnostics on this page: [a build that waits for WinRM](#if-the-build-stops-at-waiting-for-winrm), [a shutdown that fails with 401](#if-the-build-ends-at-failed-to-send-shutdown-command-401), and [a boot that stops at the UEFI shell](#collect-the-evidence-when-a-build-ends-in-the-shell).

Each Windows guest needs its own Windows licence. backroom does not supply one, and the build installs a generic key that installs Windows but does not activate it.

Once `qemu-system-aarch64` is installed, `backroom doctor` reports `qemu` as ready.

Then go back to [step 4 of the macOS guide](../getting-started/macos.md#4-define-a-guest-once-per-project).

## If the build stops at "Waiting for WinRM"

Packer waits up to `winrm_timeout` (90 minutes by default) for the guest to answer WinRM on the forwarded port, then deletes the output directory. To see why, run the short diagnostic build:

```sh
sh images/windows-arm64/build.sh --debug
```

It waits 25 minutes, replaces the output of a previous debug run (`packer build -force`, so a rerun does not stop at "Output directory already exists" and always starts from a fresh UEFI variable store), keeps the VM running when the build fails and serves the screen on `vnc://127.0.0.1:5999` (macOS: Finder, Go, Connect to Server). If the shell does not run the script on its own, scan the mappings by hand:

```text
for %i in fs0: fs1: fs2: fs3: fs4: fs5:
  if exist %i\startup.nsh then
    %i\startup.nsh
  endif
endfor
```

Or run `fsN:\startup.nsh` for the `BKSTARTUP` mapping.

Stop the VM afterwards with `pkill -f windows-arm64.qcow2`. Set `PACKER_LOG=1` to print the exact QEMU command line.

What the screen tells you:

- **Blank screen or a UEFI shell**: the VM has no boot media. The QEMU command line must contain the system disk, both CD-ROMs (the Windows ISO and the answer ISO), the `BKSTARTUP` FAT disk and two `if=pflash` units. Never add a `-drive` entry to `qemuargs`: Packer replaces all of its own `-drive` arguments with it, which leaves the VM with no disk, no installer and no firmware. Attach extra media with `-blockdev` and `-device` as the template does.
- **"Press any key to boot from CD or DVD"**: the boot keys missed the prompt. The template presses the up arrow every half second for 30 seconds after a 2 second `boot_wait`; raise `boot_wait` or the `range(60)` count in `boot_command` if your host is slower. Keep the key a non-activating one: the spacebar, Enter and Esc act on Setup's focused Cancel button and open the "Are you sure you want to quit?" dialog.
- **UEFI Interactive Shell with the Windows ISO listed as a CD-ROM (for example `FS0`) and empty `Shell>` lines**: firmware has no boot entry for the Windows ISO, so the first boot always lands in the shell (the template sets no `bootindex`, see "Why the boot entry is missing"). `startup.nsh` (see below) then starts `\efi\boot\bootaa64.efi` from the ISO's boot image after the shell's short countdown, and Setup follows. If it printed `ConvertPages: failed to find range` and `Invalid Parameter`, it started the file from the wrong mapping: the ISO's UDF file system (`VenMedia()`, the one with `\sources`) instead of its boot image (`CDROM()`). To do it by hand, run `map -r`, pick the mapping whose device path ends in `CDROM(0x0)` of the Windows ISO (for example `FS1`) and type `fs1:\efi\boot\bootaa64.efi`, then press the spacebar at the prompt.
- **UEFI Interactive Shell after Windows Setup restarted, with the system disk listed as a GPT disk (for example `FS2`, holding an EFI system partition, an MSR and the Windows partition)**: this must not happen. Setup creates a `Windows Boot Manager` entry first in `BootOrder` and firmware keeps it, so every restart boots Windows with no typing. If it happens, firmware dropped the entry, which a QEMU `bootindex` or `-boot` option causes (see "Why the boot entry is missing"). Run `sh images/windows-arm64/uefi-evidence.sh` and look for `DELETED` entries, and check that the QEMU command line has no `bootindex`. To start Windows by hand, run `map -r`, find the mapping that is the GPT system disk (`HD(1,GPT)` is its EFI system partition), then type `FSn:` followed by `\EFI\Microsoft\Boot\bootmgfw.efi`. `startup.nsh` does this on its own after the shell's countdown, and the `BOOTAA64.EFI` loader that the answer file copies makes later restarts independent of the entry.
- **Windows Setup stops at "Select location to install Windows 11"**: Setup did not get a usable disk. The answer file partitions the system disk with `DiskConfiguration` and installs to `DiskID` 1, partition 3. `DiskID` 1 is right only while `BKSTARTUP` is disk 0: the 504 MB `BKSTARTUP` USB disk is found before the 64 GB virtio system disk. To check, press Shift+F10 and run `diskpart`, then `list disk`. Disk 0 must be the 504 MB disk and disk 1 the 64 GB disk. If the order differs, change `DiskID` in `autounattend.xml.pkrtpl` (both places) to the system disk. Setup's own view is in `X:\$WINDOWS.~BT\Sources\Panther\setupact.log`: search it for `MOUPG` disk lines, where `Index` is the `DiskID`. A diskpart step in `RunSynchronous` was tried first and does not work: Setup never ran it (nothing about `RunSynchronous` or `diskpart` is in `setupact.log`). The `BKSTARTUP` disk is never selected, so it stays read-only and intact for `startup.nsh`. An empty disk list means the `viostor` driver did not load.
- **Windows Setup asks for a disk or a language**: the answer file was not found (the answer ISO label must be `BKANSWER` and the file `Autounattend.xml` at its root) or the `viostor` driver did not load. Check that the virtio-win ISO has `viostor\w11\ARM64`.
- **Windows Setup stops on the Product key page**: the answer file had no key. The build now always passes one: `PKR_VAR_windows_product_key` if set, otherwise the generic install key for `windows_image_name` (Home, Home N, Pro, Pro N, Enterprise and Education are known). The generic key installs but never activates. For any other edition name, set `windows_product_key`; without it `packer validate` fails on the missing key lookup. A "Support Link: Unable to open link" dialog on top is only Setup's help link failing without a network and can be ignored.
- **"This PC can't run Windows 11"**: the `LabConfig` bypass keys in `autounattend.xml.pkrtpl` did not run.
- **Windows is installed and signed in but WinRM never answers**: read `C:\Windows\Temp\backroom-bootstrap.log` in the guest. The usual causes are no network adapter (the `NetKVM` driver did not install, check Device Manager) and a Public network profile that blocks the firewall rule.

## If the build ends at "Failed to send shutdown command: 401"

Packer sends `shutdown_command` over WinRM with the build account, so WinRM Basic auth, `AllowUnencrypted` and the Administrator account must still work at that moment. An earlier version closed all three in the last provisioner (`Complete-Image.ps1`), so the shutdown call failed with `http response error: 401 - invalid content type` and no image was written. The restart did not cause it: the lockdown ran after the restart and before the shutdown.

Now `shutdown_command` runs `C:\backroom\Shutdown-Image.ps1`. It registers a one-shot SYSTEM task, `BackroomLockBuildAccess`, which waits 15 seconds, runs `Lock-BuildAccess.ps1` and returns so Packer gets its exit code. `Lock-BuildAccess.ps1` issues the shutdown itself, only after the lockdown succeeded. If it fails or never runs, the VM stays up and the build times out at `stepShutdown` instead of writing an image with open build access, and the cause is in `C:\Windows\Temp\backroom-lock.log`.

Read the WinRM and account state from inside the guest, in PowerShell as Administrator (over VNC with `build.sh --debug`, or from the shell of a finished image with the account re-enabled by an offline edit):

```powershell
winrm get winrm/config/service/auth                 # Basic = true while building
winrm get winrm/config/service                      # AllowUnencrypted = true while building
Get-LocalUser Administrator | Format-List Name,Enabled,PasswordLastSet,PasswordExpires
Get-NetFirewallRule -DisplayName backroom-build-winrm
wevtutil qe Microsoft-Windows-WinRM/Operational /c:20 /rd:true /f:text
Get-ScheduledTask BackroomLockBuildAccess           # present only before the lockdown has run
Get-Content C:\Windows\Temp\backroom-lock.log
```

To verify a fix, run `sh images/windows-arm64/build.sh` and look for `Executing shutdown command: powershell ...Shutdown-Image.ps1` with no `401`, then `Cleaning up` and `windows-arm64.qcow2` in `images/windows-arm64/packer/output/windows-arm64/`. Boot the image and check that `Get-LocalUser Administrator` shows `Enabled False`, that port 5985 does not answer, and that `C:\Windows\Temp\backroom-lock.log` ends with `backroom build access closed`.

## How the shell fallback works

The Windows ISO and the answer ISO are read-only ISO9660 and UDF discs. edk2 reads UDF (the Windows ISO) and FAT, but not a plain ISO9660 disc: the answer ISO appears in the shell's `map -r` table only as a `BLK` device with no `FS` mapping, so a `startup.nsh` on it can never run. Windows reads it fine, which is why `Autounattend.xml` and `bootstrap.ps1` stay there.

`startup.nsh` therefore lives on a separate tiny FAT disk. The template attaches `packer/startup/` as a read-only QEMU `vvfat` disk (a FAT16 volume labelled `BKSTARTUP` that QEMU builds from the directory) on a `usb-storage` device bound explicitly to the `xhci` controller and listed before the CD-ROMs, so firmware finds it first. It stays a USB disk on purpose: it is the only USB disk, so it stays disk 0 in WinPE and `DiskID` 1 stays right. Moving it to virtio would change the WinPE disk order. The script is also copied to `EFI\BOOT\startup.nsh` on that disk. In a QEMU lab with the same edk2 firmware the shell ran `startup.nsh` from a later mapping (`FS1` or `FS2`, with a different FAT disk as `FS0`), but this is not yet verified on a real install, and an earlier build did not find the script on `FS1`. The script scans every mapping and does not assume its own number. The shell still waits five seconds with "Press ESC in 5 seconds to skip startup.nsh" first. That countdown is the shell's default and is not an error, and nothing needs to be pressed.

Each time the shell starts, `startup.nsh`:

1. prints `map -r` and `bcfg boot dump`, so the screen shows the file systems and boot entries it saw,
2. scans `fs0:` to `fs31:` for `\EFI\Microsoft\Boot\bootmgfw.efi`. A file system that also has `\sources` is the Windows ISO and is skipped, so the installer is never started again,
3. creates `\EFI\BOOT\BOOTAA64.EFI` (a copy of `bootmgfw.efi`) when it is missing and prints whether it is present, then adds a `Windows Boot Manager` entry first in the boot order with `bcfg boot add 0` and prints `bcfg boot dump` again. The entry is added every time the shell is reached: a working entry or loader would have booted Windows without the shell, so arriving there means neither works,
4. starts the installed `bootmgfw.efi`, and
5. when no installed Windows exists (the first boot, or the "Press any key" prompt was missed before the install), starts Setup from the ISO. It uses the ISO's El Torito boot image, the file system whose device path ends in `CDROM(0x0)`: it has `\efi\boot\bootaa64.efi`, no `\sources` and no `bootmgfw.efi`. The ISO's UDF file system (device path `VenMedia(...)`, with `\sources`) holds the same file but the Windows boot manager fails to start from it, so the script tries it only after the boot image.

Every step prints a line that starts with `[backroom]`.

### The first boot always goes through the shell

Firmware makes no boot entry for the Windows ISO. With the template's devices `bcfg boot dump` on the first boot shows only `UiApp`, `UEFI QEMU QEMU USB HARDDRIVE` (the `BKSTARTUP` disk, which fails with `Not Found` because it has no `\EFI\BOOT\BOOTAA64.EFI`), `UEFI Misc Device` for the system disk, and `EFI Internal Shell`. An earlier version of this page said that firmware creates an entry for every USB disk. That is wrong: the ISO sits behind a USB hub port (`USB(0x7,0x0)/USB(0x0,0x0)`) and gets a `BLK` handle plus two file system mappings, but no entry. So the first boot falls into the shell and `startup.nsh` starts Setup. The two mappings of the ISO are:

| Device path | What it is | Use |
| --- | --- | --- |
| `.../USB(0x7,0x0)/USB(0x0,0x0)/CDROM(0x0)` | the El Torito boot image, a small FAT file system with `\efi\boot\bootaa64.efi` | start Setup from here |
| `.../USB(0x7,0x0)/USB(0x0,0x0)/VenMedia(C5BD4D42-1A76-4996-8956-73CDA326CD0A)` | the UDF file system with `\sources` | not a good place to start the boot manager from |

The mapping numbers depend on the other devices (`FS1` and `FS2` on a real run), so the script finds the right one by content, not by number. The `FS2` start failed on a real run with `ConvertPages: failed to find range 10000000 - 10340FFF`, `ConvertPages: failed to find range 102000 - 102FFF` and `Image at ... start failed: Invalid Parameter`. The `ConvertPages` lines are the boot manager's own memory requests and the failure follows from starting it on the UDF device path. The exact reason inside the boot manager is not verified.

Lab check, same edk2 firmware and the template's device layout, with a stand-in ISO that has the same two mappings (a UDF file system with `\sources` and a separate FAT El Torito image) and stand-in EFI programs that print a line. The Windows boot manager itself is not part of the lab, so the claim that it fails from the UDF mapping rests on the real run above:

| Script | First boot result |
| --- | --- |
| before: starts the first mapping that has `\efi\boot\bootaa64.efi` and `\sources` | starts from the UDF mapping (`fs2:`), the one that fails on a real run |
| after: the boot image first, the UDF mapping last | `starting Windows Setup from the ISO boot image fs1:` |

The `Windows Boot Manager` entry survives the restarts. In the same lab, with a fake installed disk, the script added the entry with `bcfg boot add 0` and started the boot manager. On the next boot (same variable store) firmware loaded `Boot0004 "Windows Boot Manager"` by itself and `startup.nsh` did not run. With `bootindex=1` on the ISO device the entry was gone and the shell ran again.

### Restarts after the first boot of Windows need no shell

Windows boots from its own `Windows Boot Manager` entry, which Setup writes to the variable store and puts first in `BootOrder`. Nothing else is needed on any restart. After the first boot, `startup.nsh` and the `BKSTARTUP` disk are a safety net for a restart that still reaches the shell. The answer file runs a `specialize` command, the earliest point inside the installed Windows, that copies `bootmgfw.efi` to `\EFI\BOOT\BOOTAA64.EFI` on the ESP (`Complete-Image.ps1` repeats it at the end of the build), the path firmware tries when no entry works. The `BKSTARTUP` disk is not in the boot path: it has no `\EFI\BOOT\BOOTAA64.EFI`, so firmware fails it at once with `Not Found` and moves on to the shell (first boot) or the next entry.

### What the console log shows on each restart

Check with `sh images/windows-arm64/uefi-evidence.sh` after a debug build (`build.sh --debug`):

1. First boot: `[backroom] startup.nsh started`, `no installed Windows found`, then `starting Windows Setup from the ISO boot image fsN:` and the "Press any key to boot from CD or DVD" prompt. This is expected.
2. Restart after Setup's file copy: no `[backroom]` line. Firmware boots `Windows Boot Manager` and the log goes straight to the Windows boot. If `startup.nsh` runs (`[backroom] startup.nsh started`, `installed Windows found on fsN:`, `adding the Windows Boot Manager boot entry`, then `starting fsN:\EFI\Microsoft\Boot\bootmgfw.efi`), the entry was missing and the safety net worked, but that is a failure to investigate.
3. Every later restart: no `[backroom]` line. If one appears, the log says why (`WARNING: ... could not be created` for the loader).
4. The build ends with WinRM reachable and no typing.

### Why the boot entry is missing

The UEFI variable store is a 64 MiB writable `if=pflash,unit=1` copy of `edk2-aarch64-vars.fd` (`edk2-arm-vars.fd` before QEMU 11.2) that Packer's QEMU plugin makes in the output directory (`efivars.fd`) for every build. It is the right size and format for `edk2-aarch64-code.fd`, firmware writes reach it, and it persists across guest restarts within one build.

The cause of the missing entry was the `bootindex=1` that an earlier template put on the Windows ISO device. A `bootindex` makes QEMU hand a boot order to the firmware in the `bootorder` fw_cfg file. edk2 reads it on every boot (`SetBootOrderFromQemu` in `QemuBootOrderLib`, called from `PlatformBootManagerLibLight`), rewrites `BootOrder` to the listed devices, and then keeps only the entries it does not list that do not start with `PciRoot()` or `HD()`. It also deletes the `Boot####` variables of the entries it dropped. The `Windows Boot Manager` entry that Setup writes is an `HD()` entry on the virtio system disk, so it was removed at the next boot. That matches the evidence from real runs: `efivars.fd` still held the strings `Boot0003`, `Windows Boot Manager` and `\EFI\Microsoft\Boot\bootmgfw.efi` (a deleted flash variable keeps its bytes), `Boot0003` was not in `BootOrder`, and only the ISO's USB entry, `UiApp` and the shell were left. With a `bootindex` edk2 also connects only the devices in the list, so the `BKSTARTUP` disk and the system disk have no `FS` mapping in the shell and `startup.nsh` is not found there either.

The template therefore sets no `bootindex` and no `-boot` option. Without one QEMU sends no boot order and edk2 leaves `BootOrder` alone. The cost is that the ISO has no entry either, so the first boot goes through the shell and `startup.nsh` (see "The first boot always goes through the shell").

Lab check, same edk2 firmware and the template's device layout (a USB `BKSTARTUP` FAT disk, a USB stand-in for the ISO, a virtio disk with a stand-in ESP, a 64 MiB pflash vars file). A shell script added a `Windows Boot Manager` entry on the virtio disk with `bcfg boot add 0` and reset the VM. On the second boot:

| QEMU arguments | `BootOrder` after the reset | `Windows Boot Manager` |
| --- | --- | --- |
| no `bootindex` | `Boot0005 Boot0000 Boot0001 Boot0002 Boot0003 Boot0004` | kept, first |
| `bootindex=1` on the ISO device | `Boot0002 Boot0000 Boot0004` | deleted, with `Boot0001` and `Boot0003` |

## Collect the evidence when a build ends in the shell

Run the debug build, which keeps the VM when it fails:

```sh
sh images/windows-arm64/build.sh --debug      # packer build -force -on-error=abort -var winrm_timeout=25m -var vnc_port=5999 .
```

To run the same build without the wrapper, from `images/windows-arm64/packer`:

```sh
PACKER_LOG=1 packer build -force -on-error=abort -var winrm_timeout=25m -var vnc_port=5999 .
```

If it ends in "Timeout waiting for WinRM", read what the firmware and `startup.nsh` printed, and which boot entries the variable store holds:

```sh
sh images/windows-arm64/uefi-evidence.sh      # defaults to packer/output/windows-arm64
```

It prints the last lines of `uefi-serial.log` (the whole UEFI console, written by QEMU's `-serial file:`) and the contents of `efivars.fd`: `BootOrder` and every `Boot####` entry with its description, marked `in BootOrder`, `NOT IN BootOrder` or `DELETED`. It is the same data that `dmpstore BootOrder` and `bcfg boot dump` show in the shell. Then look at the screen on `vnc://127.0.0.1:5999`. In the shell, these commands show which piece failed:

| Command | Proves |
| --- | --- |
| `map -r` | The `BKSTARTUP` disk and the system disk each have an `FS` mapping. The answer ISO and virtio-win ISO show only `BLK` entries, which is expected. |
| `ls fs0:\` to `ls fs9:\` | Which file system is which. The `BKSTARTUP` disk holds only `startup.nsh`. |
| `type fsN:\startup.nsh` (N is the `BKSTARTUP` mapping) | The script is readable from the shell. |
| `ls fsN:\EFI` (N is the system disk) | `Microsoft` is there. `BOOT` appears after the first restart. |
| `ls fsN:\EFI\BOOT` | `BOOTAA64.EFI` exists, the fallback loader. |
| `bcfg boot dump` | A `Windows Boot Manager` entry exists, and which entries precede it. |
| `dmpstore BootOrder` | The raw `BootOrder` value (two bytes per entry, little endian, so `05 00 00 00` is `Boot0005` then `Boot0000`). |
| `fsN:\EFI\Microsoft\Boot\bootmgfw.efi` | The installed Windows starts by hand. |
| `startup.nsh` | Runs the script again with all its `[backroom]` output. |

Stop the VM afterwards with `pkill -f windows-arm64.qcow2`.

## Register the image

Wrap the disk into an image bundle. A VHDX works too: the script converts it with `qemu-img convert`.

```sh
sh images/windows-arm64/make-bundle.sh images/windows-arm64/packer/output/windows-arm64/windows-arm64.qcow2 win11-arm64.tar.gz
# prints sha256:<digest>
backroom image import win11-arm64.tar.gz win11-arm64:1 --digest sha256:<digest>
backroom image ls
```

The bundle manifest is:

```json
{ "schema": 1, "arch": "arm64", "os": "windows", "disk": "windows.qcow2", "disk_format": "qcow2" }
```

Optionally add `"uefi_vars": "vars.fd"` (a 64 MiB UEFI variable store shipped in the bundle) if your image keeps its boot entry in NVRAM. Without it, each VM starts from QEMU's empty store and Windows boots through the UEFI fallback loader (`\EFI\BOOT\BOOTAA64.EFI`), which the build creates when the installed Windows first boots.

## Run it

A guest picks its backend in `backroom.yaml`. Windows on a Mac uses `qemu`; everything else keeps the platform default.

```yaml
version: 1
name: win-test
backend: qemu
image:
  name: win11-arm64
  tag: "1"
resources:
  cpus: 4
  memory: 8GiB
  disk: 64GiB
```

```sh
backroom up
backroom status
backroom list
backroom exec win-test -- cmd /c ver
backroom screenshot win-test --file win.png
backroom down
```

- `up` starts QEMU and returns when the guest agent answers. Windows boots slowly: the default wait is 10 minutes. Change it with `BACKROOM_BOOT_TIMEOUT=20m`.
- The guest needs at least 2GiB of memory.
- Screenshots capture the guest's display (a `ramfb` framebuffer) through QEMU, so the Mac's screen is untouched.
- `down` powers the guest off like pulling the plug and removes the VM.
- The agent writes its start, open and error messages to `C:\backroom\agent.log` in the guest. If `exec` misbehaves, read that file (for example from the guest's console) and attach it to the bug report. An image built before the agent opened its port for overlapped I/O (decision 0043) answers `up` but never returns from `exec`; rebuild the image with the current agent.

## No TPM on a Mac

A Windows guest on a Mac runs without a TPM. QEMU cannot attach one under `hvf` on Apple silicon: it fails with `qemu-system-aarch64: -device tpm-tis-device,tpmdev=tpm0: Error: ret = HV_BAD_ARGUMENT (0xfae94003, at ../accel/hvf/hvf-all.c:123)`, because Hypervisor.framework cannot map the device's small MMIO region on 16K-page hosts. The Packer build installs Windows without a TPM (the answer file bypasses the check), so the image does not expect one.

The consequence is that the guest has no TPM: BitLocker device encryption, Windows Hello with TPM-backed keys and anything else that needs one are unavailable. That does not matter for an ephemeral test guest.

The bundle's `manifest.json` can say this explicitly with `"tpm": false`. Without the field, backroom picks no TPM under `hvf` and a swtpm-backed TPM 2.0 elsewhere (`kvm`, `tcg`). `"tpm": true` is refused under `hvf` with a clear error; it is for an image that must have one, run on a host that can.

## Test it with a real image

The integration test runs the whole sequence against your image and skips when the variable is not set, so it never runs on a fork PR:

```sh
BACKROOM_E2E_WINDOWS_IMAGE=$PWD/win11-arm64.tar.gz go test ./internal/cli -run TestE2EWindowsGuestOnMac -v
```

It only builds on `darwin/arm64`.

## Not supported

- Intel Macs and Windows on x86 (the guest must match the Mac's architecture for `hvf`).
- Share mounts (there is no virtio-9p driver for Windows), `owner` on a copy mount, provisioning as another `user`. `mounts` with `mode: copy` work, with a drive path as `target` such as `C:\work`: the host directory is copied in once, on the first boot.
- Downloading Windows. Do not put an ISO, disk or bundle in a repository.
