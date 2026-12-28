---
title: Backends
order: 5
---

# Backends

backroom talks directly to the hypervisor built into each operating system. Each OS has a default backend, and a guest can choose another with the `backend` field of its `backroom.yaml`. Where the native hypervisor is not available (an older Intel Mac, Windows Home), the desktop hypervisors VirtualBox and VMware are a fallback on every OS.

| OS | Backend | Name | Commands |
| --- | --- | --- | --- |
| macOS | Apple Virtualization | `vz` | up, down, status, list, exec, screenshot, input, provision, ports, copy mounts; see [macOS guests](macos.md) |
| macOS | Apple Virtualization, arm64 Linux guests | `vz` | up, down, status, list, exec, screenshot, input, provision, ports, copy mounts; see [Linux guests on a Mac](linux-on-macos.md) |
| macOS | Apple's `container` tool (a lightweight VM per OCI image), Linux guests | `container` | up, down, status, list, exec with stdin and terminal, cp, snapshot, restore, branch, mounts, provision, ports; no screenshot or input (no display); see [Apple's container tool](container.md) |
| macOS | QEMU with Hypervisor.framework, for Windows 11 ARM64 and arm64 Linux guests | `qemu` | up, down, status, list, exec, cp, screenshot, input; mounts and provision on Linux guests, copy mounts on Windows guests |
| macOS | UTM (QEMU backend), for Linux guests that boot their disk under UEFI, including emulated x86-64 | `utm` | up, down, status, list, exec, cp, screenshot, input, snapshot, restore, branch, copy mounts, provision, ports; see [UTM guests on a Mac](utm.md) |
| Windows | Hyper-V, controlled through its PowerShell cmdlets | `hyperv` | up, down, status, list, exec, cp, screenshot, input; mounts, provision and ports (see below) |
| Windows | WSL 2 distros as Linux guests, controlled through `wsl.exe` | `wsl2` | up, down, status, list, exec, cp, snapshot, restore, branch, mounts, provision, ports. No screenshot or input (a distro has no display); see [Linux guests on Windows](wsl2.md) |
| Linux | QEMU/KVM, controlled over QMP | `qemu` | up, down, status, list, exec, cp, screenshot, input, mounts, provision, ports; amd64 and arm64 Linux guests and Windows 11 amd64 guests (needs OVMF and swtpm, see [Windows 11 amd64](../images/windows-amd64.md#run-it-with-the-qemu-driver)) |
| Linux | Firecracker microVMs, controlled over its API | `firecracker` | up, down, status, list, exec, cp, provision, copy mounts, ports, snapshot, restore, branch. No screenshot, input or share mounts (`not_supported`); needs KVM and a matching-architecture image. See [Firecracker microVMs](firecracker.md) |
| Any | VirtualBox, controlled through `VBoxManage` | `virtualbox` | up, down, status, list, exec, cp, screenshot, keyboard input, snapshots, ports, copy mounts, provision; no pointer input; see [VirtualBox](virtualbox.md) |
| Any | VMware Fusion and Workstation, controlled through `vmrun` | `vmware` | up, down, status, list, exec, cp, snapshots, copy mounts, provision; no screenshot, input or ports; see [VMware](vmware.md) |
| any | A Proxmox VE host over its REST API | `proxmox` | up, down, status, list, exec, cp, snapshot, restore, branch, copy mounts, provision, screenshot, input, ports (through the agent channel), reap; amd64 Linux and Windows 11 guests; no arm64; see [Proxmox](proxmox.md) |
| Linux or macOS | A libvirt host over a libvirt URI | `libvirt` | up, down, status, list, exec, cp, screenshot, input, snapshot, restore, branch, copy mounts, provision, ports (through the agent channel), reap; amd64 Linux, Windows 11 amd64 and arm64 Linux guests; no share mounts; see [libvirt](libvirt.md) |

Which of these have been run on a real host is on [What works today](../status/index.md).

All backends implement the same operations: create, start, stop, delete, exec, copy, pause, resume, snapshot, restore, branch (copy-on-write), status, screenshot and input. `vz` has no `cp`: it exits 2 with `not_implemented` on macOS and Linux guests, so copy files with `mode: copy` mounts or use `backend: qemu` (see [macOS guests](macos.md)). The other exceptions are the `container`, `firecracker` and `wsl2` backends, which have no display and answer screenshot and input with a `not_supported` error, a remote hypervisor, which answers an operation it cannot do at all the same way (listed on its page), and the `virtualbox` and `vmware` desktop hypervisors, which cannot do some of them (pointer input, screenshot, input and ports respectively) and say so with exit code 1 and the error code `not_supported`; their pages list each case, and a branch there is a full copy (so is a `wsl2` snapshot). [Pause, resume and display](pause-display.md) says how each driver does `pause`, `resume` and the `display` section, and what a driver rejects; [Pause to disk](pause-to-disk.md) covers `pause --save`, which `qemu`, `vz` and `hyperv` do and the others answer with `not_supported`. Snapshot, restore and branch are disk-level on every backend; see [Snapshots and branches](../concepts/snapshots-and-branches.md).

## Remote hypervisors

`proxmox` and `libvirt` run the guest on a hypervisor you reach over the network, so a definition can use shared lab capacity. They work on every host OS (libvirt needs `virsh` and a Unix host), are never the default and are selected with `backend: proxmox` or `backend: libvirt`. Where the hypervisor is and how to log in come from the environment or a credentials file, never from `backroom.yaml`. Leaked guests are found by the label every guest carries and removed with [`backroom reap`](../cli/index.md#reap). They need an image that runs the guest agent on its first serial port: a bootable disk (qcow2 or raw) of amd64 Linux (see [Bootable amd64 Linux disk image](../images/linux-amd64-disk.md)), [Windows 11 amd64](../images/windows-amd64.md) on COM1, or on `libvirt` also arm64 Linux; on libvirt alone a kernel-only bundle such as `minimal` also runs; the agent protocol is relayed through the hypervisor's control plane, so no guest network or address is needed. See [Proxmox](proxmox.md) and [libvirt](libvirt.md).

Each backend must keep the host usable: input and screenshots target the guest only and never move the host cursor or take focus.

## Host focus

`scripts/verify-no-host-focus.sh [-b bin/backroom] [-c backroom.yaml] <name>` checks this against a running VM on any backend. It reads the host's focused window and pointer position twice to be sure the reading is stable, drives the guest (screenshot, key, type, move, click), reads them again and compares. macOS uses `osascript` and needs no Automation permission, Linux needs an X11 session and `xdotool`, Windows (Git Bash) uses PowerShell and needs a connected, unlocked desktop: while the session is locked or disconnected, Windows gives no focused window or pointer position. If the host cannot be probed it exits 2 and says why; it does not pass. Leave the mouse and windows alone while it runs.

## Linux (QEMU/KVM)

Implemented today: create, start, stop, delete, exec, copy, status, list, screenshot, input, snapshot, restore and branch, and the `mounts`, `ports` and `provision` parts of the config.

Requirements:

- `qemu-system-x86_64` (amd64 guests) or `qemu-system-aarch64` (arm64 guests), and `qemu-img`, on `PATH` (Debian and Ubuntu: `qemu-system-x86`, `qemu-system-arm` and `qemu-utils`).
- For `mounts`, a guest kernel with the 9p drivers (`9p` and `9pnet_virtio`, built in or loaded before the agent starts). QEMU needs 9p support too, which the Linux packages and Homebrew's `qemu` have.
- Optional: read and write access to `/dev/kvm`. With it the guest uses KVM. Without it the guest runs under TCG software emulation, which works but is much slower. backroom picks one automatically.
- A guest [image](../images/index.md) that includes the backroom guest agent. arm64 Linux images (`os: linux`, `arch: arm64`) run here as well as on the `vz` backend; set `backend: qemu` on a Mac, where `vz` is the default. An arm64 guest uses KVM on an arm64 Linux host, HVF on Apple silicon, and TCG anywhere else.

How it works:

- Each VM is a detached `qemu-system-x86_64` process with no display window, so nothing appears on your desktop and no focus is taken. Its files live in `<state dir>/vms/<name>/`.
- The state directory is `$BACKROOM_HOME`, else `$XDG_DATA_HOME/backroom`, else `~/.local/share/backroom`. Keep it short: unix socket paths are limited to about 100 characters.
- The guest disk is a qcow2 overlay over the image's base disk, if it has one. Its size is `resources.disk`. If you leave that out, the guest gets 20 GiB or the size of the image's disk, whichever is bigger. A Windows image with a 64 GiB disk needs no `resources.disk`. `up` and `doctor --config` refuse a `resources.disk` smaller than the image's disk, because the guest would lose the end of its disk. A VM that an earlier version made keeps the disk it has. If that disk is smaller than the image's, run `down`, which deletes the VM, and then `up`.
- Port forwards from the config are bound to `127.0.0.1` on the host.
- `exec` and `cp` talk to a small agent inside the guest. On amd64 it listens on the guest's first serial port, which QEMU exposes as a unix socket on the host. On an arm64 Linux guest, or an amd64 one whose image sets `agent_channel` to `virtio-serial` (the minimal test image does), it listens on a virtio-serial port named `org.backroom.agent.0`, which is much faster; `cp` moves megabytes per second there. The amd64 serial port is slow under KVM, because every byte costs at least one exit from the guest to QEMU. On an Ubuntu host that is itself a VM (nested KVM), `cp` measured about 10 KB/s into the guest and 17 KB/s out, and about half that on a busy host. At that rate a 2 MB file takes about 3.5 minutes in and 2 minutes out. `mode: copy` mounts use the same port. For large files, use a `mode: share` mount on a Linux guest, which does not go through the serial port, or put them in the image. No guest network is needed. `up` returns once the agent answers.
- `mounts` with `mode: share` (the default) are shared over virtio-9p, one device per mount, and mounted by the agent each time the VM boots. A guest process writes to the host directory as the user who runs backroom. `readonly: true` makes the guest mount read-only. With `mode: copy` the host directory is copied into `target` once, on the first boot, over the guest agent (like `cp -r`, merged into what the image already has there); after that the two sides are independent, and `readonly` is not allowed. A copy needs a regular-files-and-directories tree: a symlink fails `up`, like `cp`. A copy belongs to the agent's account (root) by default; `owner: <user>` (a name, a numeric id, or `user:group`, as `chown` reads it) hands the copied tree to that guest account with `chown -R` right after the copy, so a provision step with that `user` can write to it. `owner` is for copy mounts on Linux guests, and the guest needs a `chown` (the minimal images have one). On a Windows guest only `mode: copy` works (a share needs the 9p driver Windows lacks), and `target` is a drive path such as `C:\work` or `C:/work` (a path below `/` is the current drive); `owner` is refused there. `source` may use `$VAR` or `${VAR}` for host environment variables (`$$` is a literal dollar sign). A variable that is not set, or is empty, fails with its name; a variable that a `secrets` entry uses is refused, so a secret never lands in a path.
- `ports` entries may be ranges: `host: 8000-8010` with `guest: 9000-9010` forwards each host port to the guest port at the same offset. Both sides must be the same length (at most 1024 ports), within 1-65535, and host ranges must not overlap for the same protocol.
- `provision` steps run once, on the first boot after the mounts are in place, in the order written. `shell` picks the interpreter: `sh` (`/bin/sh -c`, the default on Linux), `bash`, `powershell` (`powershell.exe`, the default on Windows; `pwsh` on a Linux guest) or `cmd` (`cmd.exe /D /C`, Windows only). A shell the guest does not have is refused at `up`. `user` runs the step as that guest account (Linux guests; the default is the agent's own, root). The top-level `env`, `workdir` and `user` are for `exec` and do not apply to provision steps. A step that exits non-zero, or exceeds its `timeout`, fails `up`: the VM is stopped and the error carries the step name and the tail of its output. The next `up` starts it again and runs every step from the first, so write steps that are safe to repeat. The steps and mounts are stored when the VM is created, so a changed definition applies after `down` and `up`.
- A provision step ends when its script exits, also when the script leaves a process running in the background. If that process keeps the step's output open, `up` waits until it has written nothing for 3 seconds in all, and goes on. If it writes more than 1 MiB after the script exits, the step fails with `the output is incomplete`. Redirect the output of a process that must go on after the step: `server > /tmp/server.log 2>&1 &`. Without the redirect, its next write after the step can end it. To have the step wait for its background processes, end the script with `wait`. A guest image built before this waits until the process ends. Rebuild the image to change that.
- `kill 0` in a provision step ends the processes of that step and no others. The step's own shell is one of them, so the step fails, unless the shell ignores the signal. To end what a step started in the background and still succeed, begin the script with `trap 'trap "" TERM; kill 0' EXIT`. In a guest image built before this, `kill 0` also ends the guest agent, which stops the guest if the agent is its first process. Rebuild the image to change that.
- `cp` copies a file or directory between host and guest with the rules of `cp -r` (see the [CLI reference](../cli/index.md#cp)). The VM must be running.
- `screenshot` uses QEMU's QMP `screendump` on a virtual VGA card, so it captures the guest display only.
- `input` goes through QMP (`send-key` and `input-send-event`) to a USB keyboard and a USB tablet that every guest has (arm64 guests need the USB keyboard; amd64 guests also have PS/2). The tablet is an absolute pointer, so `click 640 360` lands on that pixel. The guest kernel needs USB HID (`xhci_pci`, `usbhid`) for the keyboard and tablet to do anything. A VM created before this feature has no tablet; run `down` and `up` again.
- `down` powers the guest off immediately, like pulling the plug. VMs are ephemeral, so the guest does not get to flush.
- `snapshot`, `restore` and `branch` freeze the qcow2 overlay into a read-only layer under `<state dir>/layers/` and put a new empty overlay on top. They need `qemu-img`.
- Set `BACKROOM_BOOT_TIMEOUT` (a Go duration such as `5m`) to change how long `up` waits for the guest. The default is 10 minutes for a Windows guest and 2 minutes for a Linux guest.

## Linux (Firecracker)

For fast headless Linux guests on a KVM host, `backend: firecracker` boots a microVM in a fraction of a second. See [Firecracker microVMs](firecracker.md) for requirements, images, networking, how to measure the boot time and the commands to verify it on a KVM host.

## Windows (Hyper-V)

Implemented today: create, start, stop, delete, exec, cp, status, list, screenshot, input, snapshot, restore and branch, and the `mounts`, `ports` and `provision` parts of the config.

Requirements:

- Windows 10 or 11 Pro, Enterprise or Education, or Windows Server, with the Hyper-V role or feature enabled. Check from an elevated PowerShell with `Get-WindowsOptionalFeature -Online -FeatureName Microsoft-Hyper-V-All`.
- Run backroom as an Administrator, or as a member of the local Hyper-V Administrators group.
- Windows PowerShell 5.1 (`powershell.exe`, present on every supported Windows). backroom runs the Hyper-V cmdlets in it. The execution policy does not matter: backroom writes no script file, passes each script to PowerShell on standard input, where the command line's 32,767-character limit does not apply, and adds `-ExecutionPolicy Bypass` anyway.
- An x86-64 guest [image](../images/index.md) with a `vhdx` base disk that boots with UEFI and runs the backroom guest agent on COM1.

How it works:

- Each VM is a generation 2 Hyper-V VM named `backroom-<name>`, with static memory, no checkpoints and Secure Boot off (images are not signed for it). It has no console window: nothing appears on your desktop and no focus is taken. Its files live in `<state dir>/vms/<name>/`. The state directory is `$BACKROOM_HOME`, else `%AppData%\backroom`. Hyper-V's service runs as SYSTEM and must be able to use that folder: a `BACKROOM_HOME` that grants only your user makes `up` fail with `Access is denied` and an error that names the folder. Give SYSTEM full control of it (`icacls "<folder>" /grant "*S-1-5-18:(OI)(CI)F"`) or use a folder that already grants it, as `%AppData%` does.
- The guest disk is a differencing VHDX over the image's base disk. Hyper-V cannot grow a differencing disk, so `resources.disk` must not be larger than the base disk, and the guest sees the base disk's size.
- The guest connects to the `Default Switch` when the host has one (Windows 10 and 11 do, Server does not), else it has no network. Set `BACKROOM_HYPERV_SWITCH` to use another virtual switch. `network.mode: none` removes the adapter instead.
- `exec` talks to the backroom guest agent over the guest's COM1, which Hyper-V exposes to the host as the named pipe `\\.\pipe\backroom-<name>`. No guest network is needed, and it works for Windows and Linux guests alike. `up` returns once the agent answers. When a command is done with the pipe, backroom lets go of it only once the guest has sent nothing for 0.2 s, which adds that much to every `exec`: leaving the pipe while the guest is still sending can stop COM1 carrying anything from the guest until the VM restarts. For the same reason the guest agent stops a command, and drops its answers, as soon as the `backroom` that started it goes away, such as one killed in the middle of the output. That half is in the agent, so it needs an image built with this version. COM1 is slow, as little as 0.25 KB/s from a Linux guest on a Hyper-V host nested in a VM, and `exec` prints the whole output before it exits, however long it takes. COM1 can lose short runs of what a Linux guest sends, so each piece of the output carries a checksum, and `exec` fails with `some of the command's output was lost on the way from the guest` when a piece did not arrive whole (decision 0071).
- `screenshot` asks Hyper-V for a frame of the guest's video console (`GetVirtualSystemThumbnailImage`), so it captures the guest display only and never opens `vmconnect`.
- `input` uses the hypervisor's virtual keyboard and mouse (`Msvm_Keyboard` and `Msvm_SyntheticMouse`), not a console window, so no `vmconnect` opens and the host cursor stays put. `input type` takes text of any length the US layout can type. The Hyper-V end-to-end test signs in at a Linux guest's text console and types a 373-character command with capitals and symbols.
- `cp` copies files and directories both ways on a running guest, Linux or Windows, through the agent. COM1 is slow: measured on a Hyper-V host nested in a VM, a Windows guest took 3.5 s up and 7.5 s back for 1 KB and 203 s up and 269 s back for 200 KB (about 1 KB/s up and 0.75 KB/s back), and a Linux guest took about 12 s each way for 1 KB and 14.4 min up and 13.1 min back for 200 KB (about 0.25 KB/s). A Linux guest's kernel polls COM1 instead of taking its interrupt. On the interrupt, a long copy held one of the guest's CPUs for tens of seconds at a time, with soft lockups in the kernel log, and the agent stalled for seconds to minutes at a time (decision 0075). An image built before this version keeps the interrupt. COM1 also loses short runs of the bytes a Linux guest sends, so a copy out of the guest asks for 16 KB at a time, checks each piece against a checksum the guest sends and asks again for one that arrived damaged (decision 0070). Use it for scripts, configs and small files; for anything large, put it in the image, or use a `mode: share` mount on a Linux guest. `mode: copy` mounts use the same channel at the same speed. COM1 loses long host to guest lines (a Windows guest over about 4 KB; a Linux guest never answered a 256 KB put line), so `cp`, copy mounts and stdin go in 2 KB pieces on every Hyper-V guest, a piece of stdin only once the guest took the one before (a Linux guest lost stdin pieces sent ahead, so the command never saw its input end), and an `exec` or `provision` request over about 3.8 KB (command, arguments and environment together) is refused with an error before it is sent, as on `qemu` (decisions 0046, 0047, 0049 and 0051).
- `down` turns the VM off immediately, like pulling the plug, then removes it from Hyper-V and deletes its files.
- `snapshot`, `restore` and `branch` freeze the differencing VHDX into a read-only layer under `<state dir>/layers/` and create a new differencing disk at the same path; a branch is a new VM over the same layer. The VM must be `Off`. The `-Snapshots` steps of `scripts/verify-hyperv.ps1` passed on 2026-12-16 on a Windows 11 VM with nested Hyper-V, with a Linux and a Windows guest; the script does not read the data back after a restore. An `exec` sent while the guest restarts waits up to a minute for the agent to answer, then fails with `guest agent did not answer` without sending the command. Before `up` boots a VM with a replacement disk, backroom restores read and write access on that disk for the VM's own Hyper-V account. The state folder and shared layers keep their permissions.
- `provision` works as on QEMU (see above): once, on the first boot, through the agent, with `shell` and `user`. A Windows guest runs `powershell` (the default) or `cmd`; `user` is refused on a Windows guest. A Linux guest runs `sh`, `bash` or `powershell` (`pwsh`).
- `mounts` with `mode: share` need a Linux guest and an elevated session (Administrator; the Hyper-V Administrators group is not enough). Hyper-V has no virtio-9p or virtiofs, so `mode: share` is an SMB share of the host directory: on every boot `up` creates a local Windows user (`brm-<id>`, random password, never stored) with access to those directories only, shares each one, opens TCP 445 to the guest's address only, and has the agent mount it with `mount -t cifs` at `target`. `down` removes the shares, firewall rule and user, and the user's access entry on each directory. The guest kernel needs the `cifs` module (and `md4`, `ccm` and `gcm` crypto), and the guest needs an address on the VM's virtual switch from the Hyper-V integration services. A guest writes to the host directory as that throwaway user, not as you; `readonly: true` is enforced by both the share and the guest mount. `mode: copy` works like QEMU: copied into `target` once on the first boot over the agent, independent afterwards. On a Windows guest only `mode: copy` works (as on QEMU); a share is refused.
- `ports` are TCP only (a `udp` entry is refused). Hyper-V's Default Switch cannot forward, so each forward is a `netsh interface portproxy` rule from `127.0.0.1:<host>` to the guest's address and port, added on every boot and removed by `down`. It needs an elevated session and the IP Helper service (`iphlpsvc`), and works for Windows and Linux guests. Ranges are one rule per port.
- Share and port forwarding need the guest's IPv4 address, which Hyper-V learns from the guest's integration services (`hv_kvp_daemon` on Linux) after the guest gets a DHCP lease. `up` waits up to a minute for it.
- Set `BACKROOM_BOOT_TIMEOUT` (a Go duration such as `5m`) to change how long `up` waits for the guest. The default is 10 minutes for a Windows guest and 2 minutes for a Linux guest. A Windows guest can need longer on a host with little CPU and memory, such as Hyper-V nested inside another VM; set `15m` there.

### Build a Hyper-V image

For a Windows 11 guest, the quickest way is one command on the Windows PC itself: `images/windows-amd64/Build-HyperVImage.ps1` turns your Windows 11 x64 ISO into the archive, see [Build the image on a Windows PC with Hyper-V](../images/windows-amd64.md#build-the-image-on-a-windows-pc-with-hyper-v). The steps below are the same work by hand, and the way for a Linux guest.

An image is a tar.gz with a `manifest.json` and a VHDX. Whatever the guest OS, it must start `backroom-agent` at boot on COM1.

```json
{ "schema": 1, "arch": "amd64", "os": "windows", "disk": "base.vhdx", "disk_format": "vhdx" }
```

Use `"os": "windows"` for a Windows guest and `"os": "linux"` for a Linux one; a manifest without `os` makes backroom treat the image as Linux.

- Windows guest: install a generation 2 Windows VM, then build the agent with `go build -o backroom-agent-amd64.exe ./cmd/backroom-agent` (with `GOOS=windows GOARCH=amd64`) and copy it into the guest. In the guest, run `powershell -ExecutionPolicy Bypass -File .\Install-Agent.ps1 -AgentPath .\backroom-agent-amd64.exe -Channel com1` ([Windows 11 amd64](../images/windows-amd64.md) has the script). It registers the `BackroomAgent` task, which starts at boot, restarts on failure and writes a log. The agent listens on `\\.\COM1`. Turn off automatic updates with `images/windows-arm64/scripts/Disable-AutomaticUpdates.ps1`, or an update's restart cuts off a running `exec` or `cp` (see [Windows Update](../images/windows-amd64.md#windows-update)). Set the display timeout to 0 with `images/windows-arm64/scripts/Disable-DisplayTimeout.ps1`, or a screenshot of an idle guest is black (see [Idle display](../images/windows-amd64.md#idle-display)). Shut the guest down and take its VHDX.
- Linux guest: use a UEFI-bootable cloud or server image converted with `qemu-img convert -O vhdx -o subformat=dynamic disk.qcow2 base.vhdx`. Build the agent with `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o backroom-agent ./cmd/backroom-agent` and run it from a systemd service (`ExecStart=/usr/local/bin/backroom-agent -dev /dev/ttyS0`).
- Pack it with `tar -czf win.tar.gz manifest.json base.vhdx` (`tar` ships with Windows), then `backroom image import win.tar.gz win:1`.

`images/linux-amd64-disk/make-hyperv-bundle.sh` and `images/windows-amd64/make-hyperv-bundle.sh` build these bundles from the amd64 Linux disk image and from the scripted Windows 11 build (`make linux-amd64-hyperv-image`, `make windows-amd64-hyperv-image`); see the [verification runbook](../images/verification-runbook.md). The Linux image recipe includes the Hyper-V integration daemons, whose `hv_kvp_daemon` gives Hyper-V the guest address that `ports` and share `mounts` need. One run on a Windows 11 PC with Hyper-V (2026-12-20) showed a `mode: share` mount and a `ports` forward working with an image built from this recipe; CI does not exercise them. CI boots the Linux bundle in Hyper-V on a GitHub-hosted Windows runner (`.github/workflows/hyperv.yml`); Windows guests are tested by hand on a Windows host. See [verify on a Windows host](#verify-on-a-windows-host).

### Verify on a Windows host

From an elevated PowerShell on a machine with Hyper-V, in a checkout of this repository, with Go installed. `-ExecutionPolicy Bypass` lets a locked-down host run the commands; backroom itself needs no script files.

```powershell
# 1. Hyper-V is available and you may use it. Prints the VMs, or nothing, never an error.
powershell -NoProfile -ExecutionPolicy Bypass -Command "Get-VM"

# 2. Unit tests, including the real PowerShell and named pipe tests.
go test ./internal/hyperv ./internal/backend ./internal/agent

# 3. Build, import an image and drive a guest.
go build -o backroom.exe ./cmd/backroom
.\backroom.exe image import .\win.tar.gz win:1
.\backroom.exe -c backroom.yaml up
.\backroom.exe -c backroom.yaml status
.\backroom.exe -c backroom.yaml list
.\backroom.exe -c backroom.yaml exec <name> -- cmd /c echo hello
.\backroom.exe -c backroom.yaml screenshot <name> --file screen.png
.\backroom.exe -c backroom.yaml down

# 4. The same flow as a script that reports PASS or FAIL per step, with a timeout on each call.
.\scripts\verify-hyperv.ps1 -Backroom .\backroom.exe -Image .\win.tar.gz -Guest windows

# 5. The same flow as an automated test (needs the image).
$env:BACKROOM_E2E_HYPERV_IMAGE = "$PWD\win.tar.gz"
$env:BACKROOM_E2E_HYPERV_GUEST = "windows"
go test -count=1 -tags hyperv_integration -run E2EHyperV -v ./internal/cli
```

While a guest runs, `powershell -NoProfile -ExecutionPolicy Bypass -Command "Get-VM backroom-*"` shows it. No `vmconnect.exe` window may appear at any point.

### Trace a hung `exec`

When `up` finishes but `exec` never returns, trace the request on both ends. The guest agent writes a log and the host prints a trace; neither holds environment variables, stdin, file data, command lines or command output, only each request's `op` and `id`, sizes, timings and the errors of the port and the pipe.

1. Build the agent for an amd64 guest and `backroom.exe` from the same checkout. `make agent-windows-amd64` writes `bin/backroom-agent-amd64.exe`; on Windows without `make`, run `$env:CGO_ENABLED=0; $env:GOOS="windows"; $env:GOARCH="amd64"; $commit = git rev-parse --short HEAD; go build -trimpath -ldflags "-s -w -X github.com/andrew-codes/backroom/internal/version.Commit=$commit" -o bin\backroom-agent-amd64.exe .\cmd\backroom-agent` and `go build -o backroom.exe .\cmd\backroom`. The agent logs its version and commit on its `starting` line, so check that it is the one you built (`commit unknown` means a plain `go build` without the flag).
2. Put the new agent in the guest as `C:\backroom\backroom-agent.exe`, then restart it with `schtasks /end /tn BackroomAgent` and `schtasks /run /tn BackroomAgent`. Use the VM console, or PowerShell Direct from the host (`Invoke-Command -VMName backroom-<name> -Credential ...`), which does not need the agent. Or rebuild the image with the new agent.
3. On the host, set `BACKROOM_DEBUG_AGENT=1` for one `up` and one `exec`. Every connection to the agent prints timestamped lines to stderr: the dial, each request (`op` and `id`), each read and write with its byte count and error, and the close.

   ```powershell
   $env:BACKROOM_DEBUG_AGENT = "1"
   .\backroom.exe -c backroom.yaml up 2> up-debug.txt
   .\backroom.exe -c backroom.yaml exec <name> -- cmd /c echo hello 2> exec-debug.txt
   ```

4. Read the agent's log at `C:\backroom\agent.log` in the guest. The image's `BackroomAgent` task starts the agent with `-log C:\backroom\agent.log`; without `-log` the agent traces nothing. The log has the serial port's line settings and timeouts when it opens, each request line it receives, each reply frame it writes (id, bytes written, how long the write took and its error), each read and write the port completes (the first 40, then only failures, empty and slow ones), and the entry and exit of each request loop with the error that ended it. If a read or a write stays pending while bytes wait in the serial driver's queue, it adds a `STUCK` line saying so (again at most once a minute while nothing changes).

Match the two by `id`. A request that appears in the host trace but not in the guest log never reached the agent's request loop; one that has a `req` line but no `resp` line was received and not answered; one that has a `resp` line with `err=<nil>` and no matching host `read` was written by the agent and lost on the way back.

When every command fails with `guest agent did not answer in 1m0s`, and the guest log shows each `ping` read and handled followed by `STUCK write of 8B has been pending for ... while 8 bytes wait in the send queue`, COM1 no longer carries anything from the guest to the host. A host that left the pipe while the guest was sending did it, such as a `backroom` from before this was fixed, or one killed in the middle of a command's output. Restarting the agent does not bring it back, nor does saving the VM to disk and starting it again (`down --keep`, then `up`). Restart the VM: `Stop-VM backroom-<name> -Force`, then `Start-VM backroom-<name>`.

## Windows (WSL 2)

The `wsl2` backend runs Linux guests as WSL 2 distros, without the Hyper-V role. Pick it per guest with `backend: wsl2`. It shares one kernel and one VM between guests, has no display (so `screenshot` and `input` return the `not_supported` error) and copies the whole file system for snapshots and branches. Requirements, the image format, mounts, ports and the commands to verify it on a Windows host are in [Linux guests on Windows](wsl2.md).

## macOS (Apple Virtualization)

Implemented: create, start, stop, delete, exec, status, list, screenshot, input, pause, resume, snapshot, restore and branch, headless. At most two macOS guests run at once. The one-time base image setup and the verification steps are in [macOS guests](macos.md).

## macOS (Apple Virtualization, Linux guests)

The same `vz` backend also runs arm64 Linux guests, from an image bundle in the shared image store instead of a restore image, with no one-time setup by hand and no two-guest limit. See [Linux guests on a Mac](linux-on-macos.md).

## macOS (Apple's container tool, Linux guests)

The `container` backend runs Linux guests as containers of Apple's `container` tool, each a lightweight VM started from an OCI image. Pick it per guest with `backend: container`. See [Apple's container tool](container.md).

## macOS (QEMU, Windows guests)

The QEMU backend also runs on macOS. It is not the default there: pick it per guest with `backend: qemu`. It exists so a Mac can run a Windows 11 ARM64 guest, which Apple Virtualization cannot. It uses the `hvf` accelerator on Apple silicon, UEFI firmware, no TPM (`hvf` cannot attach one; see [Windows 11 ARM64 on a Mac](../images/windows-arm64.md#no-tpm-on-a-mac)) and a `ramfb` display. The guest agent talks over a virtio-serial port instead of a UART.

Requirements: `brew install qemu` and a Windows 11 ARM64 image you supply. Setup, image build, registration and the commands to run are in [Windows 11 ARM64 on a Mac](../images/windows-arm64.md).

The default backend is unchanged: a config without `backend` uses `vz` on macOS, `hyperv` on Windows and `qemu` on Linux. `backroom list`, `status`, `exec` and the rest find the backend that owns a VM by name.

## macOS (UTM)

The `utm` backend drives UTM's QEMU backend through AppleScript and talks to the guest with the backroom agent. It needs UTM 5 or newer and an image that boots its disk under UEFI. See [UTM guests on a Mac](utm.md).

## Requirements elsewhere

The macOS requirements are in [macOS guests](macos.md). Expect hardware virtualization support on every platform.

## Building for other platforms

`make build-all` cross-compiles for macOS, Linux and Windows on amd64 and arm64.

## Known limits

- `cp` to an amd64 Linux guest runs at about 10 KB/s in and 17 KB/s out under KVM, so a few MB take minutes. See [how the `qemu` driver works](#linux-qemukvm).
- Windows guests on COM1 (libvirt, Proxmox, VirtualBox and VMware): `cp` into the guest is slow, and `exec` refuses a request over about 3.8 KB. On libvirt and Proxmox, uploads through a forwarded port are slow too. See [libvirt](libvirt.md#known-limits), [Proxmox](proxmox.md#known-limits), [VirtualBox](virtualbox.md#limits) and [VMware](vmware.md#limits).
- VirtualBox: a guest takes one command at a time. See [VirtualBox](virtualbox.md#limits).
