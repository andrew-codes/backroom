---
title: Images for the Proxmox and Hyper-V verifications
order: 7
---

# Images for the Proxmox and Hyper-V verifications

This page is a runbook for two checks of the real-hardware matrix: a macOS host that controls amd64 Linux and Windows guests on Proxmox, and a Windows host (the `windows-dev` VM) that controls Linux and Windows guests with Hyper-V. It says which image each check needs, how to build them on a Mac, how to hand them over, and what counts as a pass. Nothing here is run by CI. The commands that talk to Proxmox or to the Windows host are yours to run.

## Which image for which check

| Check | Host | Guest | Image | Built by |
| --- | --- | --- | --- | --- |
| 1a | macOS, Proxmox node | Linux amd64 | `linux-amd64-disk-image.tar.gz` (raw disk, BIOS and UEFI) | `make linux-amd64-disk-image` |
| 1b | macOS, Proxmox node | Windows 11 amd64 | `windows-amd64-image.tar.gz` (qcow2) | `windows-amd64-disk`, then `windows-amd64-image` |
| 2a | `windows-dev`, Hyper-V | Linux amd64 | `linux-amd64-hyperv-image.tar.gz` (VHDX) | `make linux-amd64-hyperv-image` |
| 2b | `windows-dev`, Hyper-V | Windows 11 amd64 | `windows-amd64-hyperv-image.tar.gz` (VHDX) | `windows-amd64-disk`, then `windows-amd64-hyperv-image` |

The Windows disk is built once and wrapped twice. Proxmox and libvirt upload a qcow2 (wrapped by `make-bundle.sh`); Hyper-V boots a VHDX (wrapped by `make-hyperv-bundle.sh`). Each bundle is a tar.gz of `manifest.json` and one disk, with the backroom guest agent already inside the disk.

## Where the images live

Images stay out of git. Keep them in a local cache directory on the Mac that builds them:

```text
~/.cache/backroom/images/
  isos/                 the Windows and virtio-win ISOs, copied from wherever you keep them
  linux-amd64/          linux-amd64-disk-image.tar.gz, linux-amd64-hyperv-image.tar.gz
  windows-amd64/        windows-amd64.qcow2, windows-amd64-image.tar.gz, windows-amd64-hyperv-image.tar.gz
```

The scripts take explicit paths, so this location is a convention, not a setting. ISOs must be on a local disk: QEMU locks the file, and a network share refuses it.

## Build the images on a Mac

You need Go, Docker (running `linux/amd64` containers), `qemu` (`brew install qemu`) and, for Windows, Packer (`brew tap hashicorp/tap && brew install hashicorp/tap/packer`).

```sh
CACHE=$HOME/.cache/backroom/images
mkdir -p "$CACHE/linux-amd64" "$CACHE/windows-amd64" "$CACHE/isos"
make build                                    # bin/backroom for this Mac

# 1a, and the base of 2a: the Linux disk
make linux-amd64-disk-image                   # bin/linux-amd64-disk-image.tar.gz, prints sha256:<digest>
# 2a: the same disk as a VHDX bundle
make linux-amd64-hyperv-image                 # bin/linux-amd64-hyperv-image.tar.gz, prints sha256:<digest>
cp bin/linux-amd64-disk-image.tar.gz bin/linux-amd64-hyperv-image.tar.gz "$CACHE/linux-amd64/"
```

The Windows build needs your Windows 11 x64 ISO (and optionally `virtio-win.iso`), copied into `$CACHE/isos`. Setup runs under QEMU software emulation on an Apple silicon Mac, so this step takes hours. Details, inputs and troubleshooting are in [Windows 11 amd64](windows-amd64.md#build-the-disk-from-your-iso).

```sh
make agent-windows-amd64
export PKR_VAR_windows_iso_path=$CACHE/isos/<your Windows 11 x64 ISO>
export PKR_VAR_windows_iso_checksum=sha256:$(shasum -a 256 "$PKR_VAR_windows_iso_path" | cut -d' ' -f1)
export PKR_VAR_agent_binary=$PWD/bin/backroom-agent-amd64.exe
export PKR_VAR_windows_image_name="Windows 11 Pro"      # the edition inside the ISO
export PKR_VAR_build_password="$(openssl rand -base64 24)"
export PKR_VAR_virtio_iso_path=$CACHE/isos/virtio-win.iso   # optional
make windows-amd64-disk                       # hours; images/windows-amd64/packer/output/windows-amd64/windows-amd64.qcow2
make windows-amd64-image                      # 1b: bin/windows-amd64-image.tar.gz
make windows-amd64-hyperv-image               # 2b: bin/windows-amd64-hyperv-image.tar.gz
cp images/windows-amd64/packer/output/windows-amd64/windows-amd64.qcow2 bin/windows-amd64-*image.tar.gz "$CACHE/windows-amd64/"
shasum -a 256 "$CACHE"/*/*.tar.gz             # record these next to the verification result
```

## The agent and COM1 on Windows guests

A Windows guest reaches the agent over COM1, which is a real serial port to Windows on QEMU, Proxmox and Hyper-V alike. serial.sys starts with all read timeouts at zero, and a `ReadFile` with those does not complete until its whole buffer is full, so a short request line was never delivered and the agent never answered (an `up` that timed out, or an `exec` that hung). The agent now sets 115200 8N1 and a read that returns as soon as a byte is available when it opens a COM port (`internal/agent/serial_windows.go`). The image from `images/windows-amd64/` must be built with an agent that has this change: an image built before it boots but never answers on COM1. A boot test under QEMU with COM1 on a unix socket (the shape of Proxmox's `serial0: socket`) answers `ping`, `exec` and an exit code of 7 with the fixed agent.

Hyper-V's virtual COM port has a second problem. It drops bytes the guest writes faster than the host drains them, and it has no flow control: one `WriteFile` of more than a few bytes arrives with runs of 2 to 13 bytes missing, so the host skips the reply as noise and an `exec` never completes while the short `ping` reply still gets through. The agent therefore writes to a COM port in 8 byte chunks. The image must be built with an agent that has this change too.

## Check 1: macOS host, Proxmox guests

Prerequisites are in [Proxmox VE](../backends/proxmox.md): a node whose `pve-xtermjs` accepts an API token on the console relay, an API token with the listed privileges, an import storage and a guest storage. Export the connection settings the page lists (`BACKROOM_PROXMOX_URL`, `BACKROOM_PROXMOX_TOKEN_ID`, `BACKROOM_PROXMOX_TOKEN_SECRET_FILE`, `BACKROOM_PROXMOX_NODE`, `BACKROOM_PROXMOX_STORAGE`, `BACKROOM_PROXMOX_FINGERPRINT`). Keep the token secret in a file, as the page shows. `backroom doctor --config <definition>` tells you whether the node can work before anything is uploaded.

### 1a: Linux amd64

```sh
scripts/verify-proxmox.sh -b bin/backroom -B "$CACHE/linux-amd64/linux-amd64-disk-image.tar.gz" -k -l ./verify-proxmox-logs
sh images/linux-amd64-disk/verify-remote.sh proxmox "$CACHE/linux-amd64/linux-amd64-disk-image.tar.gz"
```

The first upload sends 4 GiB to the import storage. Add `-S` to `verify-proxmox.sh` if the guest storage cannot snapshot.

Pass: `verify-proxmox.sh` ends with `all checks passed` and exit 0 (doctor, up, ls, exec output, exit code 7 and stdin, `cp` both ways, snapshot, branch, restore, the three `not_supported` refusals for pause, pause --save and resume, down, and no leaked guest), and `verify-remote.sh` prints `all checks passed`.

### 1b: Windows 11 amd64

```sh
bin/backroom image import "$CACHE/windows-amd64/windows-amd64-image.tar.gz" win11-amd64:1 --digest sha256:<digest make windows-amd64-image printed>
scripts/verify-remote-guest.sh -k proxmox -i win11-amd64:1 -g windows -b bin/backroom
```

Add `-s` if the storage cannot snapshot a guest with a TPM. The first boot waits up to 15 minutes. The image boots from SATA with an e1000e card, which is the default (`BACKROOM_PROXMOX_WINDOWS_DISK=sata`). If you built with the virtio-win ISO you can try `BACKROOM_PROXMOX_WINDOWS_DISK=scsi BACKROOM_PROXMOX_WINDOWS_NIC=virtio` afterwards and compare boot times.

Pass: the script ends with `all checks passed` (doctor, up, `exec` of `cmd /c ver` and PowerShell, exit code 7, stdin, `cp` both ways, snapshot, restore, branch, down). A boot that stops at `INACCESSIBLE_BOOT_DEVICE` means the disk bus does not match the image's drivers; see [Windows 11 amd64](windows-amd64.md#what-the-disk-must-contain).

## Check 2: `windows-dev` as the Hyper-V host

### Prepare the host

`windows-dev` is a Windows VM, so Hyper-V runs nested inside it. The outer hypervisor has to pass virtualization extensions through (on Proxmox, a `host` CPU type for the VM) and give it enough CPU and memory for a Windows 11 guest next to the Windows host: a few vCPUs and 12 GiB or more. On a starved host `up` is slow, so set `BACKROOM_BOOT_TIMEOUT=15m`.

From an elevated PowerShell on `windows-dev`:

```powershell
# Hyper-V is enabled (State: Enabled), and the session may use it (prints VMs or nothing, never an error)
Get-WindowsOptionalFeature -Online -FeatureName Microsoft-Hyper-V-All
Get-VM
# if it is not enabled: Enable-WindowsOptionalFeature -Online -FeatureName Microsoft-Hyper-V-All -All   (then reboot)
```

### Copy the files over

The host needs `backroom.exe`, the two VHDX bundles, and the verify script. On the Mac:

```sh
make build-all                                                # bin/backroom-windows-amd64.exe
scp bin/backroom-windows-amd64.exe scripts/verify-hyperv.ps1 \
    "$CACHE/linux-amd64/linux-amd64-hyperv-image.tar.gz" \
    "$CACHE/windows-amd64/windows-amd64-hyperv-image.tar.gz" \
    <user>@windows-dev:C:/backroom-verify/
```

Any other copy path works (an SMB share, a USB disk). The Windows bundle is a few GiB, so check the copy: `Get-FileHash -Algorithm SHA256 C:\backroom-verify\*.tar.gz` must match `shasum -a 256` on the Mac.

### Run the verification

`scripts/verify-hyperv.ps1` drives one guest through the real CLI in a throwaway `BACKROOM_HOME`: image import, `up --wait`, `status`, `ls`, `exec` (output, exit code 7, a second command), `screenshot` (the file must be a PNG), `down`, and a check that no `backroom-*` VM or file is left. Every backroom call has a timeout, so a hung `exec` fails that step. From an elevated Windows PowerShell:

```powershell
cd C:\backroom-verify
.\verify-hyperv.ps1 -Backroom .\backroom-windows-amd64.exe -Image .\linux-amd64-hyperv-image.tar.gz -Guest linux -Memory 2GiB -Disk 4GiB -LogDir C:\backroom-verify\logs-linux
.\verify-hyperv.ps1 -Backroom .\backroom-windows-amd64.exe -Image .\windows-amd64-hyperv-image.tar.gz -Guest windows -Memory 4GiB -Disk 64GiB -Trace -LogDir C:\backroom-verify\logs-windows
```

Add `-Snapshots` to also run `snapshot create`, `branch`, `restore` and `up` of the branch (not yet run against a live Hyper-V host). `-Trace` sets `BACKROOM_DEBUG_AGENT=1` and keeps each call's stderr, which is what a hung `exec` needs (see [Trace a hung `exec`](../backends/index.md#trace-a-hung-exec)). If you have Go on the host, `BACKROOM_E2E_HYPERV_IMAGE=<bundle> BACKROOM_E2E_HYPERV_GUEST=windows|linux go test -count=1 -tags hyperv_integration -run E2EHyperV -v ./internal/cli` runs the repository's own end-to-end test against the same bundles.

Pass: the script prints `all checks passed` and exits 0 for each bundle.

Known limits that are not failures: `cp` is not implemented on Hyper-V (the script does not test it), the Linux image has no Hyper-V integration daemons so `ports` and `mode: share` need a different image, and a Hyper-V guest's disk cannot be larger than the image's disk (4 GiB for the Linux bundle, 64 GiB for the Windows one by default).

A Windows `exec` that hangs after a successful `up` means the image's agent predates the COM1 write fix (see above): rebuild the image, or check that `C:\backroom\agent.log` says `writes of at most 8B` when the port opens. If it does and `exec` still hangs, the `-Trace` logs and that log are the evidence the [trace guide](../backends/index.md#trace-a-hung-exec) asks for.
