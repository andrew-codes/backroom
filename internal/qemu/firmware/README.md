# UEFI variable store template for x86-64

`edk2-x86_64-vars.fd` is the empty variable store that belongs to QEMU's own x86-64 UEFI code image, `edk2-x86_64-code.fd`. It holds two headers and no variables.

- backroom and the Windows amd64 image build use it only when QEMU installs the code image without a template, as QEMU 11.2 does.
- QEMU shipped the same bytes as `edk2-i386-vars.fd` from 4.1 to 11.1. QEMU 11.2 dropped that file by mistake ([QEMU issue 4883](https://gitlab.com/qemu-project/qemu/-/work_items/4883)). The [maintainer's fix](https://lore.kernel.org/qemu-devel/20261215091828.216006-1-kraxel@redhat.com/) adds it again under the name it has here.
- SHA-256: `5d2ac383371b408398accee7ec27c8c09ea5b74a0de0ceea6513388b15be5d1e`.
- QEMU builds it from [EDK II](https://github.com/tianocore/edk2), whose `OvmfPkg/Include/Fdf/VarStore.fdf.inc` defines every byte. The license is BSD-2-Clause-Patent. [NOTICE](../../../NOTICE) holds the copyright lines and the license text, and every release archive contains it.

The file is binary. Do not edit it.
