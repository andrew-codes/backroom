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
- Share mounts (there is no virtio-9p driver for Windows), `owner` on a copy mount, provisioning as another `user`, snapshots, clones and input events, which the QEMU backend does not implement for Windows guests. `mounts` with `mode: copy` work, with a drive path as `target` such as `C:\work`: the host directory is copied in once, on the first boot.
- Downloading Windows. Do not put an ISO, disk or bundle in a repository.
