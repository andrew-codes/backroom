# 0047 - The qemu driver runs Windows 11 amd64 guests

Status: accepted (captain intent, from the verification of Linux and Windows amd64 guests on a Linux host). Supersedes the qemu part of 0036: "the `qemu` driver refuses it with `ErrNotSupported` because its amd64 machine has no UEFI or TPM". The rest of 0036 (proxmox, libvirt, hyperv, the remote settings, arm64 on libvirt) stands.

## Decisions

- `os: windows`, `arch: amd64` images now run on the `qemu` driver, on a Linux host with KVM (or under TCG, slowly) and on any host that has `qemu-system-x86_64`, OVMF and swtpm. `Create` no longer returns `ErrNotSupported` for them. A Windows guest on qemu needs 2 GiB of memory on both architectures.
- Machine (`qemu.Machine.argsWindowsAMD64`): `q35`, OVMF as two pflash units (code read-only, `vars.fd` writable), `-rtc base=localtime`, `-cpu host,hv-relaxed,hv-vapic,hv-spinlocks=0x1fff` under KVM (the enlightenments libvirt sets), the std VGA card, the agent on COM1 (`-serial chardev:agent`, so the guest agent's default `-dev \\.\COM1` works, the same channel as proxmox, libvirt and hyperv), a SATA disk (`ide-hd` on the q35 `ide.0` AHCI bus) and an `e1000e` NIC. Both devices have inbox Windows drivers, so an image without virtio-win boots.
- No device setting: the disk is always SATA and the NIC an e1000e. An environment variable read at every `Start` would change the devices of a VM that was created and saved with others (an image without virtio-win then stops with `INACCESSIBLE_BOOT_DEVICE`, and saved state is refused as stale), where the remote drivers fix the choice when they define the VM. Virtio for this driver would need the choice recorded on the VM at create; nothing asks for it yet.
- Firmware: `qemu.FindOVMF` finds a code and variable-store pair from one build: the share directory beside the resolved `qemu-system-x86_64` (`edk2-x86_64-code.fd` with `edk2-i386-vars.fd`), then the Homebrew, `/usr/share/qemu` and `/usr/share/OVMF` (`OVMF_CODE_4M.fd`, `OVMF_CODE.fd`) layouts. `BACKROOM_OVMF_CODE` and `BACKROOM_OVMF_VARS` override both or fail. `Create` copies the variable store (the bundle's `uefi_vars` when it ships one, else the template) to `<vm>/vars.fd`, so each VM and each branch has its own NVRAM. The scripted image build boots through the removable-media fallback loader, so the empty template is enough.
- TPM: the arm64 code is reused (`windowsTPM`, `startSwtpm`, `stopSwtpm`, `<vm>/tpm.sock`, `<vm>/tpm/`). The device is `tpm-crb` on amd64 (`tpm-tis-device` on arm64). The manifest `tpm` field is now allowed on any Windows image, as is `uefi_vars`. Snapshot, restore, branch and pause to disk already copy `vars.fd` and `tpm/`, so they needed no change.
- Copy and stdin: COM1 loses a host to guest line over about 4 KB (0046), which hung `cp` to the guest in the first live run. The driver gives a Windows amd64 guest `agent.Client.Chunk = agent.COMChunk` (2 KiB), so `put` requests and stdin frames stay near 2.7 KB. `get` needs no limit. Throughput is about 1 KB/s guest to host (the 8 byte writes of 0046) and a few KB/s host to guest. The remote and hyperv drivers have the same limit and are not changed here.
- Boot wait: `defaultWindowsBootTimeout` (10 minutes), as for every Windows guest.
- Display: a screen size is refused (`display.width` and `height`) because backroom neither sets nor verifies a size for this guest: Windows' basic display driver keeps the mode OVMF picks on the std VGA card, and there is no virtio-gpu driver without virtio-win. The arm64 ramfb is refused the same way. Screenshot and input work (`usb-tablet`).
- Mounts, ports and provision follow `CheckDefinition` for a Windows guest unchanged: the rules key on the guest OS, not its architecture. `doctor --config` checks `qemu-system-x86_64`, `qemu-img`, KVM, swtpm (unless the image sets `tpm: false`, or a Mac runs it under hvf) and OVMF (`uefi-firmware`).

## Not done

- virtio disk and network devices, virtio-gpu and a settable display size for Windows amd64.
- A Windows amd64 guest on an Apple silicon Mac runs under TCG, which is too slow to be useful; it is allowed, not verified.
- Secure Boot (`OVMF_CODE.secboot.fd`, SMM) is off.
