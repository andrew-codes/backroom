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

Packer boots the ISO under QEMU with `hvf`, installs Windows unattended with an answer file rendered in memory (never written to the repository), installs the virtio drivers and the agent, removes the build-only WinRM access, randomizes and disables the build account and shuts down. The result is `output/windows-arm64/windows-arm64.qcow2`.

The image is not sysprepped. backroom VMs are ephemeral copy-on-write copies that are never joined to a domain, so skipping generalize keeps boot fast and avoids first-boot setup screens. Every VM from one image therefore shares the same machine SID and computer name.

## If the build stops at "Waiting for WinRM"

Packer waits up to `winrm_timeout` (90 minutes by default) for the guest to answer WinRM on the forwarded port, then deletes the output directory. To see why, run the short diagnostic build:

```sh
sh images/windows-arm64/build.sh --debug
```

It waits 25 minutes, replaces the output of a previous debug run (`packer build -force`, so a rerun does not stop at "Output directory already exists" and always starts from a fresh UEFI variable store), keeps the VM running when the build fails and serves the screen on `vnc://127.0.0.1:5999` (macOS: Finder, Go, Connect to Server). Stop the VM afterwards with `pkill -f windows-arm64.qcow2`. Set `PACKER_LOG=1` to print the exact QEMU command line.

What the screen tells you:

- **Blank screen or a UEFI shell**: the VM has no boot media. The QEMU command line must contain the system disk, both CD-ROMs (the Windows ISO and the answer ISO) and two `if=pflash` units. Never add a `-drive` entry to `qemuargs`: Packer replaces all of its own `-drive` arguments with it, which leaves the VM with no disk, no installer and no firmware. Attach extra media with `-blockdev` and `-device` as the template does.
- **"Press any key to boot from CD or DVD"**: the boot keys missed the prompt. The template presses the up arrow every half second for 30 seconds after a 2 second `boot_wait`; raise `boot_wait` or the `range(60)` count in `boot_command` if your host is slower. Keep the key a non-activating one: the spacebar, Enter and Esc act on Setup's focused Cancel button and open the "Are you sure you want to quit?" dialog.
- **UEFI Interactive Shell with the Windows ISO listed as a CD-ROM (for example `FS0`) and empty `Shell>` lines**: firmware tried the ISO, the key prompt expired and no boot entry was left. The ISO is `bootindex=1` so firmware tries it first. As a fallback the answer ISO carries `startup.nsh`, which the shell runs on its own: after its short countdown it starts `\efi\boot\bootaa64.efi` from the Windows ISO and Setup follows. To do it by hand, type `fs0:\efi\boot\bootaa64.efi` and press the spacebar at the prompt.
- **UEFI Interactive Shell after Windows Setup restarted, with the system disk listed as a GPT disk (for example `FS2`, holding an EFI system partition, an MSR and the Windows partition)**: the installed Windows has no usable firmware boot entry and no `\EFI\BOOT\BOOTAA64.EFI` fallback loader. `startup.nsh` handles this first and never starts the installer again, even though the Windows ISO is still attached: it scans every file system mapping for one that has `\EFI\Microsoft\Boot\bootmgfw.efi` and no `\sources` directory (the Windows ISO has `\sources`), copies the boot manager to `\EFI\BOOT\BOOTAA64.EFI`, adds a `Windows Boot Manager` boot entry with `bcfg`, and starts it. After the countdown the screen should show the Windows logo and then "Getting ready" or the first sign-in, instead of `Shell>`. The UEFI variable store is a writable `if=pflash` unit that Packer copies into the output directory, so entries persist across guest restarts within one build; it is not recreated between them. To do it by hand, type `fs2:\EFI\Microsoft\Boot\bootmgfw.efi` (use the mapping that is the system disk).
- **Windows Setup asks for a disk or a language**: the answer file was not found (the answer ISO label must be `BKANSWER` and the file `Autounattend.xml` at its root) or the `viostor` driver did not load. Check that the virtio-win ISO has `viostor\w11\ARM64`.
- **Windows Setup stops on the Product key page**: the answer file had no key. The build now always passes one: `PKR_VAR_windows_product_key` if set, otherwise the generic install key for `windows_image_name` (Home, Home N, Pro, Pro N, Enterprise and Education are known). The generic key installs but never activates. For any other edition name, set `windows_product_key`; without it `packer validate` fails on the missing key lookup. A "Support Link: Unable to open link" dialog on top is only Setup's help link failing without a network and can be ignored.
- **"This PC can't run Windows 11"**: the `LabConfig` bypass keys in `autounattend.xml.pkrtpl` did not run.
- **Windows is installed and signed in but WinRM never answers**: read `C:\Windows\Temp\backroom-bootstrap.log` in the guest. The usual causes are no network adapter (the `NetKVM` driver did not install, check Device Manager) and a Public network profile that blocks the firewall rule.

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

Optionally add `"uefi_vars": "vars.fd"` (a 64 MiB UEFI variable store shipped in the bundle) if your image keeps its boot entry in NVRAM. Without it, each VM starts from QEMU's empty store and Windows boots through the UEFI fallback loader (`\EFI\BOOT\BOOTAA64.EFI`), which the build flow creates.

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
