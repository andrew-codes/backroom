# 0077 - backroom carries the x86-64 UEFI variable store template

Status: accepted. Supersedes the firmware part of 0047: "`qemu.FindOVMF` finds a code and variable-store pair from one build".

- Ask: Windows amd64 guests and the Windows amd64 image build work on QEMU 11.2 with no path override, and older QEMU installs keep working.
- Cause: QEMU 11.2 removed `edk2-i386-vars.fd` with its 32-bit firmware (upstream commit 403337f1e661). `edk2-x86_64-code.fd` shared that file. The maintainer calls it an oversight in [QEMU issue 4883](https://gitlab.com/qemu-project/qemu/-/work_items/4883). The pending fix adds `edk2-x86_64-vars.fd`, planned for QEMU 12.0.
- The template is a constant: `edk2-i386-vars.fd` in QEMU 4.1, 6.0, 8.2, 10.0 and 11.1, and `edk2-x86_64-vars.fd` in the pending fix, have one SHA-256. `internal/qemu/firmware/` holds that file and its source. A test checks the hash.
- Order in `qemu.FindOVMF`: both overrides, then an installed pair in any searched folder, then `edk2-x86_64-code.fd` with the embedded template. An installed pair goes first, so a Linux host with the `ovmf` package keeps its firmware after an upgrade to QEMU 11.2. An empty `vars` means the embedded template, and `qemu.WriteVars` writes it.
- The embedded template goes with `edk2-x86_64-code.fd` only. `OVMF_CODE.fd` can be a 2M build, whose variable store has another size, so it needs its own template.
- `images/windows-amd64/build.sh` uses the same order. The Packer template looks beside `efi_firmware_code`, then uses the same file from this repository. Change the three together.
- `share` beside the program is searched too: QEMU's Windows installer puts its firmware there. backroom does not offer the qemu driver on a Windows host, so no command uses this path yet. A test covers it.
- The file is EDK II's, under BSD-2-Clause-Patent, which asks for its notice in every binary distribution. `NOTICE` at the root holds it, and `scripts/package-release.sh` puts `NOTICE` in every archive. `LICENSE` stays the plain MIT text, so license detection keeps working. The name is `NOTICE` because Homebrew copies a file of that name into the installed package without a formula change.

## Not chosen

- `-device uefi-vars-x64`, the variable service on the host that QEMU's documentation describes. It needs a firmware build that talks to the device. `edk2-x86_64-code.fd` in 11.2 does not: it logged `QEMU flash was not detected`, kept its variables in memory, and none of its boot entries reached the JSON file.
- Only the new file name. It fixes nothing until a QEMU release ships the file.
- An override in the documentation. The user would have to find a file that their QEMU does not have.
