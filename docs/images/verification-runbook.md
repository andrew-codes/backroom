---
title: Images for the Proxmox, Hyper-V and Linux host verifications
order: 7
---

# Images for the Proxmox, Hyper-V and Linux host verifications

This page is a runbook for three checks of the real-hardware matrix: a macOS host that controls amd64 Linux and Windows guests on Proxmox, a Windows 11 host with Hyper-V (a VM with nested Hyper-V was used) that controls Linux and Windows guests, and an Ubuntu 24.04 amd64 host with KVM that runs backroom's own `qemu` and `libvirt` drivers (Check 3). It says which image each check needs, how to build them, how to hand them over, and what counts as a pass. CI covers the unit tests, the Linux `qemu` end-to-end test and a Linux Hyper-V boot (`.github/workflows/hyperv.yml`). The verify scripts, Proxmox, libvirt and all Windows guests are run by hand. The commands that talk to Proxmox, to the Windows host or to libvirt are yours to run.

## Which image for which check

| Check | Host | Guest | Image | Built by |
| --- | --- | --- | --- | --- |
| 1a | macOS, Proxmox node | Linux amd64 | `linux-amd64-disk-image.tar.gz` (raw disk, BIOS and UEFI) | `make linux-amd64-disk-image` |
| 1b | macOS, Proxmox node | Windows 11 amd64 | `windows-amd64-image.tar.gz` (qcow2) | `windows-amd64-disk`, then `windows-amd64-image` |
| 2a | Windows 11 host, Hyper-V | Linux amd64 | `linux-amd64-hyperv-image.tar.gz` (VHDX) | `make linux-amd64-hyperv-image` |
| 2b | Windows 11 host, Hyper-V | Windows 11 amd64 | `windows-amd64-hyperv-image.tar.gz` (VHDX) | `windows-amd64-disk`, then `windows-amd64-hyperv-image` |
| 3 | Ubuntu 24.04 KVM host, `qemu` driver | Linux amd64 | `e2e-image.tar.gz` (kernel), `linux-amd64-disk-image.tar.gz` (raw disk) | `make e2e-image`, `make linux-amd64-disk-image` |
| 3 | Ubuntu 24.04 KVM host, `libvirt` driver (`qemu:///session`) | Linux amd64 | the same two images | the same make targets |
| 3 | Ubuntu 24.04 KVM host, `qemu` driver | Windows 11 amd64 | `windows-amd64-image.tar.gz` (qcow2) | `windows-amd64-disk`, then `windows-amd64-image` |
| 3 | Ubuntu 24.04 KVM host, `libvirt` driver (`qemu:///session`) | Windows 11 amd64 | `windows-amd64-image.tar.gz` (qcow2) | `windows-amd64-disk`, then `windows-amd64-image` |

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

Prerequisites are in [Proxmox VE](../backends/proxmox.md): a node whose `pve-xtermjs` accepts an API token on the console relay, an API token with the listed privileges, an import storage and a guest storage. Export the connection settings the page lists (`BACKROOM_PROXMOX_URL`, `BACKROOM_PROXMOX_TOKEN_ID`, `BACKROOM_PROXMOX_TOKEN_SECRET_FILE`, `BACKROOM_PROXMOX_NODE`, `BACKROOM_PROXMOX_STORAGE`, `BACKROOM_PROXMOX_FINGERPRINT`). Keep the token secret in a file, as the page shows. `backroom doctor --config <definition>` checks the settings and the control plane before anything is uploaded; for a Linux amd64 guest it does not test the console relay, which `up` does.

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

Pass: the script ends with `ALL STEPS PASSED: a windows guest booted on proxmox and ran exec` (doctor, up, `exec` of `cmd /c ver` and PowerShell, exit code 7, stdin, `cp` both ways, snapshot, restore, branch, down). A boot that stops at `INACCESSIBLE_BOOT_DEVICE` means the disk bus does not match the image's drivers; see [Windows 11 amd64](windows-amd64.md#what-the-disk-must-contain).

## Check 2: a Windows PC as the Hyper-V host

### Prepare the host

If the Windows PC is itself a VM, Hyper-V runs nested inside it. The outer hypervisor has to pass virtualization extensions through (on Proxmox, a `host` CPU type for the VM) and give it enough CPU and memory for a Windows 11 guest next to the Windows host: a few vCPUs and 12 GiB or more. On a starved host `up` is slow, so set `BACKROOM_BOOT_TIMEOUT=15m`.

From an elevated PowerShell on the Windows PC:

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
    <user>@<windows-pc>:C:/backroom-verify/
```

Any other copy path works (an SMB share, a USB disk). The Windows bundle is a few GiB, so check the copy: `Get-FileHash -Algorithm SHA256 C:\backroom-verify\*.tar.gz` must match `shasum -a 256` on the Mac.

### Run the verification

`scripts/verify-hyperv.ps1` drives one guest through the real CLI in a throwaway `BACKROOM_HOME`: image import, `up --wait`, `status`, `ls`, `exec` (output, exit code 7, a second command), `screenshot` (the file must be a PNG), `down`, and a check that no `backroom-*` VM or file is left. Every backroom call has a timeout, so a hung `exec` fails that step. From an elevated Windows PowerShell:

```powershell
cd C:\backroom-verify
.\verify-hyperv.ps1 -Backroom .\backroom-windows-amd64.exe -Image .\linux-amd64-hyperv-image.tar.gz -Guest linux -Memory 2GiB -Disk 4GiB -LogDir C:\backroom-verify\logs-linux
.\verify-hyperv.ps1 -Backroom .\backroom-windows-amd64.exe -Image .\windows-amd64-hyperv-image.tar.gz -Guest windows -Memory 4GiB -Disk 64GiB -Trace -LogDir C:\backroom-verify\logs-windows
```

Add `-Snapshots` to also run `snapshot create`, `branch`, `restore` and `up` of the branch (a recorded run on a Windows 11 VM with nested Hyper-V on 2026-12-16 passed every step, before the script copied files; the script does not read the data back after a restore). Known limit: `up after restore` fails with `Access is denied` on the disk. `-Trace` sets `BACKROOM_DEBUG_AGENT=1` and keeps each call's stderr, which is what a hung `exec` needs (see [Trace a hung `exec`](../backends/index.md#trace-a-hung-exec)). If you have Go on the host, run the repository's own end-to-end test against the same bundles. In PowerShell, set `$env:BACKROOM_E2E_HYPERV_IMAGE='<bundle>'` and `$env:BACKROOM_E2E_HYPERV_GUEST='linux'` (or `'windows'`), then run `go test -count=1 -tags hyperv_integration -run '^TestE2EHyperVGuestLifecycle$' -v ./internal/cli`.

Pass: the script prints `all checks passed` and exits 0 for each bundle.

The script also copies a 1 KB and a 200 KB random file to the guest and back with `cp` and compares SHA-256 of the original and the returned file; it prints the time of each. `cp` goes over COM1, so the 200 KB file takes minutes each way (measured on a Windows 11 VM with nested Hyper-V on 2026-12-17: Windows guest 203 s up and 269 s back, Linux guest 810 s up and 703 s back; since the agent client pings before each request, the Linux guest took 888 s up). Known limit: the 200 KB copy back from a Linux guest can end with `lost the connection to the guest agent`; `-CpTimeoutSeconds` (default 1800) bounds each copy. The Linux image recipe includes Hyper-V integration daemons and CIFS tools, and one run on a Windows 11 PC with Hyper-V (2026-12-20) showed ports and shares working with this image; the script does not exercise them. A Hyper-V guest's disk cannot be larger than the image's disk (4 GiB for the Linux bundle, 64 GiB for the Windows one by default).

A Windows `exec` that hangs after a successful `up` means the image's agent predates the COM1 write fix (see above): rebuild the image, or check that `C:\backroom\agent.log` says `writes of at most 8B` when the port opens. If it does and `exec` still hangs, the `-Trace` logs and that log are the evidence the [trace guide](../backends/index.md#trace-a-hung-exec) asks for.

## Check 3: Ubuntu 24.04 amd64 host with KVM

This check runs backroom's own drivers on a Linux host: the built-in `qemu` driver for Linux and Windows 11 amd64 guests (decision 0047), and `libvirt` for Linux and Windows guests. It was run on an Ubuntu 24.04.5 amd64 VM with 32 vCPUs, 50 GiB of memory and nested KVM (`/dev/kvm` open read-write for the user), with 457 GB free. Keep at least 60 GB free: the Windows disk is a 64 GiB sparse file that used 16 GB, and the bundle is 9 GB more.

### Packages

```sh
sudo apt-get update
sudo apt-get install -y qemu-system-x86 qemu-utils ovmf swtpm swtpm-tools libvirt-daemon-system libvirt-clients xorriso
sudo usermod -aG libvirt,kvm "$USER"    # log out and back in before libvirt commands
```

`xorriso` is the ISO tool Packer's answer disc needs. `images/windows-amd64/build.sh --check` stops with an install hint when none of `xorriso`, `mkisofs`, `hdiutil` or `oscdimg` is on `PATH`. Also install Go, Docker (running `linux/amd64` containers for the disk image) and Packer from HashiCorp's release archive, checked against its `SHA256SUMS`.

The verified run used different builds of the same tools: QEMU 11.1.2, libvirt 12.8.0, swtpm 0.11.0 and xorriso 1.5.8 from Nix, with libvirt in session mode (`qemu:///session`). The Ubuntu 24.04 packages above (QEMU 8.2, libvirt 10.0, swtpm 0.7, OVMF 2024.02) were not run end to end on this host. A rerun on Ubuntu's own packages is the check that confirms them.

### Build the images on the host

Export the `PKR_VAR_*` inputs as in [Build the images on a Mac](#build-the-images-on-a-mac), with your Windows 11 x64 ISO under a local path.

```sh
make build
make e2e-image                          # bin/e2e-image.tar.gz, the minimal kernel image
make linux-amd64-disk-image             # bin/linux-amd64-disk-image.tar.gz, needs Docker
make agent-windows-amd64
sh images/windows-amd64/build.sh --check    # tools, firmware and inputs; fails without an ISO tool
make windows-amd64-disk                 # images/windows-amd64/packer/output/windows-amd64/windows-amd64.qcow2
make windows-amd64-image                # bin/windows-amd64-image.tar.gz
bin/backroom image import bin/windows-amd64-image.tar.gz win11-amd64:1 --digest sha256:<digest make windows-amd64-image printed>
```

On a host with KVM, `build.sh` picks `kvm` as the accelerator, so the Windows install is measured in hours on Apple silicon and under an hour here.

### qemu driver commands

```sh
make e2e                                # minimal image, CLI through the qemu driver
make e2e-amd64-disk                     # disk image, qemu with KVM
scripts/verify-remote-guest.sh -k qemu -i win11-amd64:1 -g windows -b bin/backroom   # Windows 11 amd64 on qemu; the recorded run did not include this step
scripts/verify-save-state.sh -b bin/backroom -c backroom.yaml -g linux   # pause to disk, see pause-to-disk.md
```

[Pause to disk](../backends/pause-to-disk.md) shows the definition `verify-save-state.sh` reads.

The recorded CLI pass ran its steps with a script outside the repository. The commands below run the same steps as backroom commands, since the repository has no script that runs them. Keep these files in one folder:

- `linux-check.yaml`, the definition below, with `backend: qemu` and the disk image
- `host/host-file.txt` and `copy-src/host-file.txt`, each holding one line of text
- `small.txt`, a 1 KB file
- `serve.pl`, a minimal web server for the guest, below

```yaml
version: 1
name: linux-check
backend: qemu
image:
  name: linux-amd64-disk
  tag: "1"
resources:
  cpus: 2
  memory: 2GiB
  disk: 4GiB
mounts:
  - source: ./host
    target: /work
  - source: ./copy-src
    target: /copy
    mode: copy
provision:
  - name: marker
    run: echo provisioned > /var/lib/provisioned
ports:
  - host: 8080
    guest: 80
```

The disk image has Perl with `IO::Socket::INET`, so `serve.pl` needs nothing installed. It answers every request with `ok`:

```perl
#!/usr/bin/perl
use strict;
use warnings;
use IO::Socket::INET;

my $srv = IO::Socket::INET->new(LocalAddr => '0.0.0.0', LocalPort => 80, Listen => 16, ReuseAddr => 1)
  or die "listen on port 80: $!";
while (my $client = $srv->accept) {
    while (my $line = <$client>) {
        last if $line =~ /^\r?\n$/;    # the request headers end at a blank line
    }
    print $client "HTTP/1.0 200 OK\r\nContent-Length: 3\r\n\r\nok\n";
    close $client;
}
```

Run the commands from that folder, with `B` set to the repository's `bin/backroom`:

```sh
B="/path/to/backroom/bin/backroom -c linux-check.yaml"
$B image import /path/to/linux-amd64-disk-image.tar.gz linux-amd64-disk:1 --digest sha256:<digest make printed>   # once
$B up                                                       # creates linux-check; mounts and provision run before it returns
$B exec linux-check -- cat /work/host-file.txt              # the share shows the host file
$B exec linux-check -- cat /copy/host-file.txt              # the copy mount has the host file
$B exec linux-check -- cat /var/lib/provisioned             # the provision step ran
$B cp ./small.txt linux-check:/tmp/small.txt
$B cp linux-check:/tmp/small.txt ./back.txt && cmp small.txt back.txt
$B cp ./serve.pl linux-check:/tmp/serve.pl
$B exec linux-check -- sh -c 'setsid -f perl /tmp/serve.pl </dev/null >/tmp/serve.log 2>&1'
sleep 1
curl -s http://127.0.0.1:8080/                              # ok, through the ports forward
$B exec linux-check -- sh -c 'echo before-pause > /tmp/marker'
$B pause linux-check && $B resume linux-check
$B exec linux-check -- cat /tmp/marker                      # before-pause
$B screenshot linux-check --file linux-check.png
$B input type linux-check "backroom-input-ok"
$B input key linux-check enter
$B down linux-check
```

Pass: `make e2e` and `make e2e-amd64-disk` exit 0, and `verify-save-state.sh` reports every check as passed (30 of 30 here). For the commands above: each exits 0, `cat` prints the line in each host file and `provisioned`, `cmp` prints nothing, `curl` prints `ok`, the marker reads `before-pause` after `resume`, the screenshot is a PNG, and `down` leaves no `linux-check` in `ls`.

### libvirt commands

Define a directory pool named `default` in the session once, then point the scripts at the session:

```sh
virsh -c qemu:///session pool-define-as default dir --target "$HOME/.local/share/libvirt/images"
mkdir -p "$HOME/.local/share/libvirt/images"
virsh -c qemu:///session pool-start default
export BACKROOM_LIBVIRT_URI=qemu:///session BACKROOM_LIBVIRT_NETWORK=user
sh images/linux-amd64-disk/verify-remote.sh libvirt bin/e2e-image.tar.gz kernel
sh images/linux-amd64-disk/verify-remote.sh libvirt bin/linux-amd64-disk-image.tar.gz
scripts/verify-remote-guest.sh -k libvirt -i win11-amd64:1 -g windows -b bin/backroom
```

The Windows script names its guest with 22 characters, and swtpm's certificate field caps a libvirt guest name at 18. Until that is fixed, run the script from a copy whose guest name is 18 characters or fewer. `up` fails with the name too long otherwise.

Pass: `verify-remote.sh` prints `all checks passed` for the kernel image.

The disk image run is expected to fail at `FAIL restore did not bring back the snapshot` until the first-`exec` hang below is fixed. In the recorded run the boot, `exec`, stdin, `cp`, console and root-device checks passed before that line. The first `exec` after a boot is the one that hangs. The likelier cause of this line is that the restore check's first `exec` after the snapshot restore's boot returned empty output, so the script read the marker as not restored; the write itself is not what failed. The line stays FAIL until the first-`exec` hang is fixed.

The shipped `scripts/verify-remote-guest.sh` does not finish the Windows check today. With a short guest name it passes `up` and the `exec` checks, then hangs at `cp: host to guest` with its 200,000-byte file (see below). It never reaches snapshot, restore, branch or down, and it has no screenshot, input or guest-state check. Until that is fixed, run the same checks by hand, with a 1,000-byte file (the size that passes). Keep this definition in its own folder as `win-check.yaml`:

```yaml
version: 1
name: win-check
backend: libvirt
image:
  name: win11-amd64
  tag: "1"
resources:
  cpus: 4
  memory: 8GiB
  disk: 64GiB
```

`win-check.yaml` uses the image from [Run it](windows-amd64.md#run-it). The marker is written after the snapshot, so a restore that did nothing would read `after`. Run the commands from that folder, with `B` set to the repository's `bin/backroom`:

```sh
B="/path/to/backroom/bin/backroom -c win-check.yaml"
head -c 1000 /dev/urandom > small.txt                       # 1,000 bytes, the size that passed
$B up                                                       # creates win-check and boots it, about two minutes
$B exec win-check -- cmd /c ver
$B exec win-check -- cmd /c exit 7; echo "exit $?"          # prints exit 7
$B cp ./small.txt win-check:C:/Windows/Temp/small.txt
$B cp win-check:C:/Windows/Temp/small.txt ./back.txt && cmp small.txt back.txt
$B exec win-check -- powershell -NoProfile -Command "Set-Content C:\marker.txt before; Write-VolumeCache -DriveLetter C"
$B snapshot create clean win-check --stop                   # the snapshot holds "before"
$B branch win-check-b win-check                             # a branch of the stopped VM
$B up win-check
$B exec win-check -- powershell -NoProfile -Command "Set-Content C:\marker.txt after"
$B restore clean win-check --stop                           # back to the snapshot, left stopped
$B up win-check
$B exec win-check -- powershell -NoProfile -Command "Get-Content C:\marker.txt"       # before
$B up win-check-b
$B exec win-check-b -- powershell -NoProfile -Command "Get-Content C:\marker.txt"     # before
$B input key win-check ctrl+alt+delete                      # the sign-in prompt
sleep 8                                                     # the prompt draws a few seconds later
$B screenshot win-check --file win-check.png
$B down win-check-b
$B down win-check
```

Pass: `cmd /c ver` prints the Windows version, `cmd /c exit 7` returns 7, `cmp` prints nothing, the marker reads `before` after the restore and in the branch, the screenshot is a PNG and shows the sign-in prompt, and `down` leaves no guest in `ls`.

In the first recorded run on this host the block exited 0, but both marker reads after boot printed eight NUL bytes each instead of `before`. Those eight bytes are the length of `before` with its line ending, so the file was there with no data: the marker write had not reached the disk when `snapshot create --stop` powered the guest off. The block now flushes the write before the snapshot and prints the exit code of `cmd /c exit 7`. On the rerun, both marker reads printed `before`, `cmd /c exit 7` printed `exit 7`, and the screenshot showed the sign-in prompt.

### Measured times

Each time is one run on this host, except the Linux disk build, whose first try stalled on a mirror and was restarted.

| Step | Result | Time |
| --- | --- | --- |
| `make e2e-image` (minimal image) | Pass | 6 s |
| `make linux-amd64-disk-image` | Pass | 2 min 56 s |
| `make agent-windows-amd64` | Pass | 3 s |
| `make windows-amd64-disk` (Windows 11 Pro 25H2) | Pass, peak 6.7 GiB memory | 56 min 15 s |
| `make windows-amd64-image` (9.0 GB bundle) | Pass | 8 min 24 s |
| `backroom image import` of the Windows bundle | Pass | 1 min 32 s |
| `make e2e` on qemu | Pass | 2 min 15 s |
| `make e2e-amd64-disk` on qemu | Pass | 2 min 56 s |
| `verify-save-state.sh` on the disk image, qemu | Pass, 30 of 30 | 38 s |
| CLI pass on qemu: `cp`, mounts, `provision`, `ports` | Pass | 6 min 26 s |
| `verify-remote.sh` kernel image, libvirt | Pass | 14 s |
| Windows guest boot to a first answer, libvirt | Pass, 110 to 145 s over 6 boots | 110 to 145 s |

### Known failures on this host

These failed in the verified run, so a pass needs them fixed or a different route. Each is an open defect, not part of this check:

- On libvirt, the first `exec` after a Linux disk guest boots hung with no timeout (4 of 5 boots) in a run made before decision 0054, which makes a request the agent never reads fail after one minute. The kernel image does not show it.
- `cp` to an amd64 Linux guest runs at about 10 KB/s in and 17 KB/s out on both drivers.
- A Windows guest name over 18 characters cannot start on libvirt (see above).
- `cp` from the host into a Windows guest over COM1 hangs or arrives short from 64 KB up. `cp` out and 1 KB in pass.
