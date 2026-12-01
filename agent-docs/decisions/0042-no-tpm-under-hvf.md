# 0042 - No TPM for Windows arm64 guests under hvf

Status: accepted (captain intent: `backroom up` must boot the Packer-built Windows 11 ARM64 image on a Mac). Refines 0008.

- Problem: with `-device tpm-tis-device`, QEMU 11 under `accel=hvf` on Apple silicon exits with `HV_BAD_ARGUMENT` (`accel/hvf/hvf-all.c:123`) while mapping the device's MMIO region. Reproduced with the exact `argsARM64Windows` arguments. The other TPM device, `tpm-tis-i2c`, needs an i2c controller the `virt` machine does not have.
- The Packer build installs Windows with no TPM (the answer file bypasses the check), so the image never needed one.
- Manifest field `tpm` (`*bool`, arm64 Windows only). Unset: a TPM when the accelerator is not `hvf`, none under `hvf`. `false`: never. `true` under `hvf`: `up` refuses with an error that says why, before anything starts. `backend.windowsTPM` decides.
- Under hvf `up` starts no swtpm and passes no `-tpmdev`/`-device tpm-tis-device`. `doctor` does not ask for swtpm on a Mac; elsewhere it still does unless the manifest says `tpm: false`.
- Consequence for the guest: no TPM (no BitLocker device encryption or TPM-backed Windows Hello). Acceptable for ephemeral guests, and documented in `docs/images/windows-arm64.md`.
- `-mon chardev=...` stays: QEMU warns that it is deprecated, but the replacement (`-object monitor-qmp`) is not known to exist in the older QEMU versions Linux hosts ship, and the warning is harmless, so it is left alone.
