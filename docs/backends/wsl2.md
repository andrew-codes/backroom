---
title: Linux guests on Windows (WSL 2)
order: 3
---

# Linux guests on Windows (WSL 2)

The `wsl2` backend runs a Linux guest as a WSL 2 distro. It is the light way to get a Linux guest on a Windows machine: there is no Hyper-V role to enable, no administrator rights for most things, and a guest is up in seconds. It is not the default on Windows. Pick it per guest with `backend: wsl2`; a definition without `backend` still uses `hyperv`.

A WSL 2 distro is not a separate machine. Read [what is different](#what-is-different-from-a-vm) before you rely on it for isolation.

## Requirements

- Windows 10 (build 19041 or newer) or Windows 11 with WSL 2: `wsl --install --no-distribution` from an elevated PowerShell, then a reboot. `backroom doctor` checks it.
- An image bundle whose disk is a Linux root file system archive, built for the host's architecture (`amd64` or `arm64`). See [build an image](#build-an-image). The image needs no backroom agent and no kernel.
- For `exec -t` (a terminal) the image needs util-linux `script`; for `mounts`, `mount` and `mkdir`; for `cp`, `tar`. Every mainstream distro has them.

## What works

| Command or field | Behaviour |
| --- | --- |
| `up`, `down`, `status`, `ls` | work. `down` stops the distro and unregisters it, deleting its disk. `ls` shows only the distros named `backroom-<name>`, never your own |
| `exec` | works, including streaming output, stdin (a pipe or a file, or `-i`), exit codes, `env`, `workdir`, `user` and secrets. `user` may be a name or a numeric id |
| `exec -t` | works. The command gets a pseudo-terminal made by `script` in the guest, of the size asked for, and a resize reaches it. stderr is merged into stdout, as on every terminal |
| `run` | works, it is `up`, `exec` and `down` |
| `cp` | works both ways, with the rules of `cp -r`; only regular files and directories |
| `snapshot`, `restore`, `branch` | work, but they are full copies, not copy-on-write; see [snapshots](#snapshots-and-branches) |
| `mounts` | `mode: share` bind-mounts the host folder from WSL's own drive mounts; `mode: copy` copies it once. See [mounts](#mounts) |
| `ports` | TCP only. See [ports](#ports) |
| `provision` | works as on every Linux guest: once, on the first boot, `sh`, `bash` or `powershell` (`pwsh`), with `user` and `timeout` |
| `ready`, `stop_timeout` | work. `stop_timeout` asks the guest to shut down (`systemctl poweroff` on a systemd distro, else SIGTERM to every process) and waits that long before it terminates the distro |
| `doctor`, `doctor --config` | check `wsl.exe`, WSL itself, and that the image is a Linux rootfs of the host's architecture; `--config` also judges the fields this table and the next one list |

Not supported, each with the error code `not_supported` (exit code 1, never exit code 2, because it is not planned work):

| Command or field | Why |
| --- | --- |
| `screenshot` | a WSL 2 distro has no display. WSLg draws Linux GUI apps as windows on the host desktop, outside the guest's control, and backroom does not capture them |
| `input key`, `type`, `click`, `move` | there is no keyboard or pointer device in the guest. Drive it with `exec` |
| `display.width` and `display.height`, `display.scale: 2` | a WSL 2 distro has no display |
| `network.mode: none` | every WSL 2 distro shares one virtual machine and one network, so a guest cannot be cut off from it |
| `ports` with `protocol: udp` | the host side is TCP only |
| `pause --save`, `down --keep` | a WSL 2 distro has no memory snapshot; use `down` |

`pause` and `resume` are not implemented and exit 2 with `not_implemented`.

## What is different from a VM

- **One kernel, one VM.** All WSL 2 distros on the host, backroom's and yours, run inside one lightweight VM on one Microsoft-built Linux kernel. A guest cannot choose its kernel, load its own modules, or be isolated from another distro the way a Hyper-V guest is. Treat it as a container-like sandbox, not as a security boundary against code you do not trust.
- **No per-guest resources.** `resources.cpus`, `memory` and `disk` are not applied. The WSL VM's limits come from `%UserProfile%\.wslconfig` (`[wsl2] processors=`, `memory=`) and are shared by every distro; each distro's disk grows as needed up to 1 TB. The fields are accepted so a definition can be shared between backends.
- **The host's architecture only.** A distro runs on the host's CPU, so an `amd64` image needs an `amd64` Windows host and an `arm64` image an `arm64` one. Nothing is emulated.
- **Names.** A guest is the distro `backroom-<name>`. The name must be unique among backroom's guests on every backend: a Hyper-V guest and a WSL 2 guest of the same name confuse `down` and `exec`, which find the guest by name.
- **No agent.** backroom runs `wsl.exe --exec` for everything. Environment variables, including secrets, reach the command through the process environment (`WSLENV`), never a command line.
- **The host is reachable from the guest.** WSL mounts the Windows drives (`/mnt/c`, ...) in every distro and can run Windows programs. That is WSL's design; it is why `mounts` is cheap, and why a guest is not a place to run untrusted code. Setting `automount` and `interop` to `false` in the image's `/etc/wsl.conf` turns it off, and also turns off `mode: share` mounts.

## Build an image

An image is a bundle with a `manifest.json` and a root file system archive:

```json
{ "schema": 1, "arch": "amd64", "os": "linux", "disk": "rootfs.tar.gz", "disk_format": "rootfs" }
```

`disk` is anything `wsl --import` accepts: a tar, tar.gz or tar.xz of a root file system. `images/wsl2/build.sh` makes one from a container image with Docker, on any machine:

```sh
sh images/wsl2/build.sh wsl2-debian.tar.gz            # Debian stable, for this machine's architecture
ARCH=amd64 BASE_IMAGE=ubuntu:24.04 sh images/wsl2/build.sh wsl2-ubuntu.tar.gz
backroom image import wsl2-debian.tar.gz debian:wsl2 --digest sha256:<digest the script printed>
```

Any file system works as long as it has `/bin/sh`, `tar`, `mount`, `mkdir`, and `script` from util-linux if you want `exec -t`. Systemd is optional: add `[boot]` / `systemd=true` to the image's `/etc/wsl.conf` to run it.

## Build on a Windows PC

These are the steps of the [Windows getting-started guide](../getting-started/windows.md), in the demo folder it creates.

Ubuntu publishes a root filesystem archive; this route does not need Docker. The outer archive contains the root filesystem and the manifest backroom expects.

```powershell
New-Item -ItemType Directory wsl-image | Out-Null
Invoke-WebRequest 'https://cloud-images.ubuntu.com/wsl/releases/noble/current/ubuntu-noble-wsl-amd64-wsl.rootfs.tar.gz' -OutFile wsl-image\rootfs.tar.gz
'{"schema":1,"arch":"amd64","os":"linux","disk":"rootfs.tar.gz","disk_format":"rootfs"}' | Set-Content -Encoding Ascii wsl-image\manifest.json
tar -czf wsl-ubuntu.tar.gz -C wsl-image manifest.json rootfs.tar.gz
backroom image import .\wsl-ubuntu.tar.gz ubuntu:wsl
```

WSL shares a kernel and network with other distros. It is not a security boundary for untrusted code, and it has no backroom screenshot or input device. See [what is different from a VM](#what-is-different-from-a-vm).

Then go back to [step 4 of the Windows guide](../getting-started/windows.md#4-define-a-guest-once-per-project).

## Use it

```yaml
version: 1
name: dev
backend: wsl2
image: { name: debian, tag: wsl2 }
mounts:
  - source: C:\src\app
    target: /work
ports:
  - host: 8080
    guest: 8080
provision:
  - name: tools
    run: apt-get update && apt-get install -y git
```

```powershell
backroom doctor --config backroom.yaml
backroom up
backroom exec dev -- uname -a
backroom exec -t dev -- bash
backroom down
```

## How it works

- `up` imports the image's root file system with `wsl --import <distro> <dir> <rootfs> --version 2`. The distro's disk (`ext4.vhdx`) lives in `<state dir>/wsl2/<name>/distro/`. The state directory is `$BACKROOM_HOME`, else `%AppData%\backroom`. The record of the guest is `<state dir>/wsl2/<name>/vm.json`.
- WSL opens its "Welcome to Windows Subsystem for Linux" window on the desktop when a user registers their first distro and has never run one. So before every import (`up`, `restore`, `branch`) backroom sets the flag WSL keeps for that window, the DWORD `OOBEComplete` under `HKCU\Software\Microsoft\Windows\CurrentVersion\Lxss`, to 1, and the window does not open. WSL sets the same flag itself after an import, so nothing else changes. If backroom cannot set it, it prints a warning and the import goes on.
- WSL stops a distro as soon as its last process ends, so `up` starts one detached, hidden `wsl.exe` that runs `tail -f /dev/null` in it. That keeper holds the distro open until `down` or `wsl --terminate`. If you terminate the distro yourself, `status` reports it stopped.
- `up` waits until the distro runs a command, then does the mounts, ports, copy mounts and provision steps. `BACKROOM_BOOT_TIMEOUT` (a Go duration such as `5m`) bounds the wait; the default is 2 minutes.
- If the distro is already running because something else started it (`wsl -d backroom-<name>`) and backroom has not set it up yet, `up` still starts the keeper and does that same setup.
- `exec` runs `wsl.exe --distribution backroom-<name> [--user ...] --cd <workdir> --exec <command>`. `--exec` runs the command directly with no shell, so arguments arrive as written. Without `workdir` the command starts in the user's home. A distro's default user is root unless its `/etc/wsl.conf` says otherwise.
- `cp` streams a tar archive through `wsl.exe`'s standard input and output, packed on one side by backroom and unpacked on the other by the guest's `tar`.
- `down` terminates and unregisters the distro, removes its port proxies and deletes its files.

### Mounts

- `mode: copy` works as on every driver: the folder is copied into `target` once, on the first boot. `owner:` is honoured.
- `mode: share` finds the host folder inside the guest with `wslpath -u` (WSL mounts each Windows drive under `/mnt`) and bind-mounts it on `target` on every boot. A write in the guest is a write to the host folder as you. `readonly: true` makes the bind mount read-only. The `source` must be on a local drive; a UNC path (`\\server\share`) is not mounted. The guest sees Windows file systems through WSL's 9p bridge, so file permissions, symlinks and speed are those of `/mnt/c`, not of ext4.

### Ports

WSL 2 already forwards a port a guest listens on to `localhost` on the host, when the guest listens on the same port number. So a `ports` entry whose `host` and `guest` are equal needs nothing from backroom, and it works without administrator rights. The guest service has to listen on `0.0.0.0` or `localhost`, which is WSL's rule. An entry with different numbers (`host: 8080`, `guest: 80`) is a `netsh interface portproxy` rule from `127.0.0.1:<host>` to the guest's address, added on every boot and removed by `down`. That needs an elevated shell and the IP Helper service, and the default NAT networking of WSL (`networkingMode=nat` in `.wslconfig`). backroom does not check WSL's networking mode. A forward with different numbers has only been run under the default NAT networking.

### Snapshots and branches

`snapshot` runs `wsl --export` to a tar archive under `<state dir>/wsl2/<name>/snapshots/`; `restore` unregisters the distro and imports that archive again, which keeps the snapshot (if the import fails, run `restore` again: it imports without the unregister step); `branch` exports the source and imports it as a new distro. They are full copies of the file system, so each costs its size in disk and time, unlike the copy-on-write snapshots of `qemu`, `hyperv` and `vz`, and the VM must be stopped (`--stop` does that). A branch keeps its source's `provision` and `mounts`, but no snapshots, and not its `ports`, so two guests do not claim the same host port.

## Verify on a Windows host

backroom's own tests run the driver against a fake `wsl.exe`, and the guest side of every operation against a Linux container (`BACKROOM_E2E_WSL2_DOCKER=1 go test -run WSL2Docker ./internal/backend`). Only the steps below run `wsl.exe` itself. From a PowerShell on a Windows host with WSL 2, Docker (or a bundle built elsewhere) and Go:

```powershell
# 1. WSL works, and backroom agrees.
wsl --status
go build -o backroom.exe ./cmd/backroom
.\backroom.exe doctor

# 2. Build and import an image (Git Bash for the script; or build the bundle on another machine).
sh images/wsl2/build.sh wsl2.tar.gz
.\backroom.exe image import .\wsl2.tar.gz debian:wsl2

# 3. Drive a guest by hand, with the definition from "Use it" saved as backroom.yaml (its mount source must exist).
.\backroom.exe doctor --config backroom.yaml
.\backroom.exe -c backroom.yaml up
.\backroom.exe -c backroom.yaml exec dev -- sh -c "echo hello; id; uname -r"
"from stdin" | .\backroom.exe -c backroom.yaml exec dev -- cat
.\backroom.exe -c backroom.yaml exec -t dev -- sh -c "stty size; ls --color"
.\backroom.exe -c backroom.yaml cp .\README.md dev:/tmp/README.md
.\backroom.exe -c backroom.yaml snapshot create s1 --stop
.\backroom.exe -c backroom.yaml branch dev-b --stop
.\backroom.exe -c backroom.yaml -o toon screenshot dev --file shot.png   # must fail with code not_supported
.\backroom.exe down dev-b
.\backroom.exe -c backroom.yaml down

# 4. The same flow as an automated test.
$env:BACKROOM_E2E_WSL2_IMAGE = "$PWD\wsl2.tar.gz"
go test -count=1 -tags wsl2_integration -run E2EWSL2 -v ./internal/cli
```

While a guest runs, `wsl --list --running --quiet` shows `backroom-<name>` and no window may be open, not even WSL's welcome window on a host that never ran a distro. After `down`, `wsl --list --quiet` must not list it.

backroom lists distros with `wsl --list --quiet` and `wsl --list --running --quiet`. On a Windows 11 host with WSL 3.0.5, both exit 0 and print nothing when no distro is registered or running, so backroom reads an empty list (decision 0050). The forms without `--quiet` exit 0xFFFFFFFF (-1) there and print "has no installed distributions" or "There are no running distributions". backroom also reads exit 1 or -1 as an empty list, but only with no backroom distro printed and that English sentence, and treats every other failure as an error, so a non-English `wsl.exe` fails closed. A first `up` with no distros registered passed end to end on that host.
