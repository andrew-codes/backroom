## backroom v0.1.0

First release. backroom runs ephemeral local VMs from a `backroom.yaml`. This release lists only what has been run end to end on real hardware, with an Apple silicon Mac as the host. Everything else is under "Not yet verified" and should not be relied on.

### Verified

- Core commands: `run`, `up`, `down`, `ls` and `doctor`, as used by the flows below.
- Linux guests (arm64) on Apple Virtualization (`vz`).
- A macOS guest on `vz`, with the limit of two macOS guests at once enforced: starting a third fails with a clear error.
- Pause to disk: `pause --save` and `resume` on `vz`.
- Disk-backed images, on `vz` and on QEMU.
- Pushing images to and pulling them from an OCI registry.
- The `vz` integration checks: `scripts/vz/verify-local.sh`, `scripts/vz/verify-linux.sh` and `scripts/verify-save-state.sh`.

### Not yet verified

These are in the binary but have not been verified on real hardware. Do not treat them as working.

- The Proxmox remote backend. Its live test against a real cluster is still failing.
- The Windows 11 ARM64 image build and Windows guests.
- Hyper-V, Firecracker, WSL 2, VirtualBox, VMware, Apple `container` and UTM.
- The installable agent guides.

### Downloads

Archives for linux, macOS and Windows on amd64 and arm64, with a `checksums.txt` (SHA-256) and a GitHub artifact attestation for each archive (`gh attestation verify <archive> --repo andrew-codes/backroom`).

- The macOS arm64 archive also holds `backroom-vzhost` and `backroom-agent`, signed ad hoc with the virtualization entitlement. They are not notarized. If you download with a browser, macOS may block them: run `xattr -d com.apple.quarantine <file>` on each binary. Downloads with `curl`, `gh` or Homebrew do not need this.
- The Windows binaries are unsigned, so SmartScreen will warn. Choose More info, then Run anyway.

See the [release process](https://github.com/andrew-codes/backroom/blob/main/docs/contributing/releases.md) for details.
