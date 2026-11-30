---
title: Windows 11 ARM64 on a Mac
order: 5
---

# Windows 11 ARM64 on a Mac

backroom can run a Windows 11 for ARM guest on an Apple silicon Mac. Apple's Virtualization framework cannot run Windows, so these guests use the [QEMU backend](../backends/index.md) with the Hypervisor.framework accelerator (`hvf`). The guest boots UEFI with a software TPM, is headless, and never takes focus or moves the cursor on the Mac.

backroom does not ship or download Windows. You supply a Windows 11 ARM64 ISO or a ready disk that you are licensed to use. Images stay on your machine.

## What backroom runs

backroom boots a ready-to-boot disk, in `qcow2` (or a VHDX that you convert). It does not boot an install ISO. The disk must contain:

- Windows 11 ARM64, installed, with a UEFI (GPT) layout.
- The virtio-win drivers `viostor`, `NetKVM` and `vioserial` (the disk, network and the guest channel).
- The backroom guest agent (`backroom-agent.exe`, built for `windows/arm64`), started at every boot as SYSTEM.

You can build such a disk from your own ISO with the scripted flow below, or bring your own.

## Install the host tools

```sh
brew install qemu swtpm
```

`qemu` provides `qemu-system-aarch64`, `qemu-img` and the UEFI firmware. `swtpm` is the software TPM that Windows 11 requires. Check them:

```sh
qemu-system-aarch64 --version && qemu-img --version && swtpm --version
```

If the UEFI firmware is not found (`edk2-aarch64-code.fd` and `edk2-arm-vars.fd` under the QEMU share directory), point backroom at it with `BACKROOM_UEFI_CODE` and `BACKROOM_UEFI_VARS`.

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

Packer boots the ISO under QEMU with `hvf`, installs Windows unattended with an answer file rendered in memory (never written to the repository), installs the virtio drivers and the agent, and shuts down. The shutdown closes the build-only WinRM access and randomizes and disables the build account first, and only then powers the VM off. The result is `output/windows-arm64/windows-arm64.qcow2`.

The image is not sysprepped. backroom VMs are ephemeral copy-on-write copies that are never joined to a domain, so skipping generalize keeps boot fast and avoids first-boot setup screens. Every VM from one image therefore shares the same machine SID and computer name.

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
- **UEFI Interactive Shell with the Windows ISO listed as a CD-ROM (for example `FS0`) and empty `Shell>` lines**: firmware tried the ISO, the key prompt expired and no boot entry was left. The ISO is `bootindex=1` so firmware tries it first. As a fallback `startup.nsh` (see below) starts `\efi\boot\bootaa64.efi` from the Windows ISO after the shell's short countdown and Setup follows. To do it by hand, type `fs0:\efi\boot\bootaa64.efi` and press the spacebar at the prompt.
- **UEFI Interactive Shell after Windows Setup restarted, with the system disk listed as a GPT disk (for example `FS2`, holding an EFI system partition, an MSR and the Windows partition)**: this is expected once, on the restart right after Setup's file copy, not a failure. Firmware finds no `Windows Boot Manager` entry and no `\EFI\BOOT\BOOTAA64.EFI` loader on the system disk yet, so it falls through to the shell. `startup.nsh` takes it from there, see "How the shell fallback works". After the countdown the screen shows `[backroom]` lines, then the Windows logo and "Installing" or the first sign-in, instead of a bare `Shell>`. This restart still relies on the `BKSTARTUP` disk enumerating, because the `BOOTAA64.EFI` loader only exists after Windows has booted once. If the disk is missing, the VM stops at a bare `Shell>` once. To do it by hand, run `map -r`, find the mapping that is the GPT system disk (`HD(1,GPT)` is its EFI system partition), then type `FSn:` followed by `\EFI\Microsoft\Boot\bootmgfw.efi` (for example `fs2:` then `\EFI\Microsoft\Boot\bootmgfw.efi`). Later restarts need no shell.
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

To verify a fix, run `sh images/windows-arm64/build.sh` and look for `Executing shutdown command: powershell ...Shutdown-Image.ps1` with no `401`, then `Cleaning up` and `windows-arm64.qcow2` in `output/windows-arm64/`. Boot the image and check that `Get-LocalUser Administrator` shows `Enabled False`, that port 5985 does not answer, and that `C:\Windows\Temp\backroom-lock.log` ends with `backroom build access closed`.

## How the shell fallback works

The Windows ISO and the answer ISO are read-only ISO9660 and UDF discs. edk2 reads UDF (the Windows ISO, `FS0`) and FAT, but not a plain ISO9660 disc: the answer ISO appears in the shell's `map -r` table only as a `BLK` device with no `FS` mapping, so a `startup.nsh` on it can never run. Windows reads it fine, which is why `Autounattend.xml` and `bootstrap.ps1` stay there.

`startup.nsh` therefore lives on a separate tiny FAT disk. The template attaches `packer/startup/` as a read-only QEMU `vvfat` disk (a FAT16 volume labelled `BKSTARTUP` that QEMU builds from the directory) on a `usb-storage` device bound explicitly to the `xhci` controller and listed before the CD-ROMs, so firmware finds it first. It stays a USB disk on purpose: it is the only USB disk, so it stays disk 0 in WinPE and `DiskID` 1 stays right. Moving it to virtio would change the WinPE disk order. The script is also copied to `EFI\BOOT\startup.nsh` on that disk. In a QEMU lab with the same edk2 firmware the shell ran `startup.nsh` from a later mapping (`FS1` or `FS2`, with a different FAT disk as `FS0`), but this is not yet verified on a real install, and an earlier build did not find the script on `FS1`. The script scans every mapping and does not assume its own number. The shell still waits five seconds with "Press ESC in 5 seconds to skip startup.nsh" first. That countdown is the shell's default and is not an error, and nothing needs to be pressed.

Each time the shell starts, `startup.nsh`:

1. prints `map -r` and `bcfg boot dump`, so the screen shows the file systems and boot entries it saw,
2. scans `fs0:` to `fs31:` for `\EFI\Microsoft\Boot\bootmgfw.efi`. A file system that also has `\sources` is the Windows ISO and is skipped, so the installer is never started again,
3. creates `\EFI\BOOT\BOOTAA64.EFI` (a copy of `bootmgfw.efi`) when it is missing and prints whether it is present, then adds a `Windows Boot Manager` entry first in the boot order with `bcfg boot add 0` and prints `bcfg boot dump` again. The entry is added every time the shell is reached: a working entry or loader would have booted Windows without the shell, so arriving there means neither works,
4. starts the installed `bootmgfw.efi`, and
5. only when no installed Windows exists (the "Press any key" prompt was missed before the install), starts Setup from the ISO.

Every step prints a line that starts with `[backroom]`.

### Restarts after the first boot of Windows need no shell

Only the restart right after Setup's file copy needs `startup.nsh`, and so the `BKSTARTUP` disk. The answer file runs a `specialize` command, the earliest point inside the installed Windows, that copies `bootmgfw.efi` to `\EFI\BOOT\BOOTAA64.EFI` on the ESP (`Complete-Image.ps1` repeats it at the end of the build). If the `BKSTARTUP` disk does not enumerate on that one restart, the VM stops at the shell once and needs the manual line from the troubleshooting list above. Firmware tries that path with no boot entry and no startup disk, so every later restart of the build and every VM started from the finished image boots Windows directly. The console log of such a restart has no `[backroom]` lines at all, only the Windows boot.

### What the console log shows on each restart

Check with `sh images/windows-arm64/uefi-evidence.sh` after a debug build (`build.sh --debug`):

1. Restart after Setup's file copy: `[backroom] startup.nsh started`, `installed Windows found on fsN:`, `creating fsN:\EFI\BOOT\BOOTAA64.EFI`, `fallback loader ... is present`, `adding the Windows Boot Manager boot entry`, a `bcfg boot dump` listing `Windows Boot Manager` first, then `starting fsN:\EFI\Microsoft\Boot\bootmgfw.efi`.
2. Every later restart: no `[backroom]` line. If one appears, the loader was missing and the log says why (`WARNING: ... could not be created`).
3. The build ends with WinRM reachable and no typing.

### Why the boot entry is missing

The UEFI variable store is a 64 MiB writable `if=pflash,unit=1` copy of `edk2-arm-vars.fd` that Packer's QEMU plugin makes in the output directory (`efivars.fd`) for every build. It is the right size and format for `edk2-aarch64-code.fd`, firmware writes reach it, and it persists across guest restarts within one build. Setup still leaves no `Windows Boot Manager` entry in it, and an entry that `startup.nsh` added once was later gone from `BootOrder` while its name stayed in the file. The cause is not established. Windows rewrites `BootOrder` at runtime and a runtime write to the flash under `hvf` may be lost. That is why the template does not depend on an entry: the `BOOTAA64.EFI` loader is the primary path and the entry is a second chance. The fallback is checked in a lab with the same edk2 firmware: `bcfg boot add` persists in the variable store across a QEMU restart, a missing boot entry makes firmware start the shell and `startup.nsh`, and the `BOOTAA64.EFI` and entry steps work from a FAT disk on `usb-storage`.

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

It prints the last lines of `uefi-serial.log` (the whole UEFI console, written by QEMU's `-serial file:`) and the boot entries found in `efivars.fd`. Then look at the screen on `vnc://127.0.0.1:5999`. In the shell, these commands show which piece failed:

| Command | Proves |
| --- | --- |
| `map -r` | The `BKSTARTUP` disk and the system disk each have an `FS` mapping. The answer ISO and virtio-win ISO show only `BLK` entries, which is expected. |
| `ls fs0:\` to `ls fs9:\` | Which file system is which. The `BKSTARTUP` disk holds only `startup.nsh`. |
| `type fsN:\startup.nsh` (N is the `BKSTARTUP` mapping) | The script is readable from the shell. |
| `ls fsN:\EFI` (N is the system disk) | `Microsoft` is there. `BOOT` appears after the first restart. |
| `ls fsN:\EFI\BOOT` | `BOOTAA64.EFI` exists, the fallback loader. |
| `bcfg boot dump` | A `Windows Boot Manager` entry exists, and which entries precede it. |
| `fsN:\EFI\Microsoft\Boot\bootmgfw.efi` | The installed Windows starts by hand. |
| `startup.nsh` | Runs the script again with all its `[backroom]` output. |

Stop the VM afterwards with `pkill -f windows-arm64.qcow2`.

## Register the image

Wrap the disk into an image bundle. A VHDX works too: the script converts it with `qemu-img convert`.

```sh
sh images/windows-arm64/make-bundle.sh output/windows-arm64/windows-arm64.qcow2 win11-arm64.tar.gz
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

- `up` starts `swtpm` and QEMU and returns when the guest agent answers. Windows boots slowly: the default wait is 10 minutes. Change it with `BACKROOM_BOOT_TIMEOUT=20m`.
- The guest needs at least 2GiB of memory.
- Screenshots capture the guest's display (a `ramfb` framebuffer) through QEMU, so the Mac's screen is untouched.
- `down` powers the guest off like pulling the plug and removes the VM.

## Test it with a real image

The integration test runs the whole sequence against your image and skips when the variable is not set, so it never runs on a fork PR:

```sh
BACKROOM_E2E_WINDOWS_IMAGE=$PWD/win11-arm64.tar.gz go test ./internal/cli -run TestE2EWindowsGuestOnMac -v
```

It only builds on `darwin/arm64`.

## Not supported

- Intel Macs and Windows on x86 (the guest must match the Mac's architecture for `hvf`).
- Share mounts (there is no virtio-9p driver for Windows), `owner` on a copy mount, provisioning as another `user` and input events, which the QEMU backend does not implement for Windows guests. `mounts` with `mode: copy` work, with a drive path as `target` such as `C:\work`: the host directory is copied in once, on the first boot.
- Downloading Windows. Do not put an ISO, disk or bundle in a repository.
