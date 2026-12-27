---
title: CLI reference
order: 3
---

# CLI reference

```text
backroom [--output text|toon|json] [--config backroom.yaml] <command>
```

## Global flags

| Flag | Default | Meaning |
| --- | --- | --- |
| `-o`, `--output` | `text` | `text` for people, `toon` for agents, `json` for programs |
| `-c`, `--config` | `backroom.yaml` | VM definition file |

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success |
| 1 | Error, including invalid config and bad usage |
| 2 | Command is planned but not implemented yet |

`exec` and `run` are the exception: they exit with the exit code of the command they ran in the guest, whatever that is (`run` exits 130 when interrupted). A guest command that exits with 1 or 2 is then ambiguous with a backroom error, so agents should use `--output toon` and read `exit_code` from the result.

## Output formats

`--output` picks one of three formats. The default stays `text`.

| Format | For | Notes |
| --- | --- | --- |
| `text` | people | Not a stable interface |
| `toon` | agents | [TOON](https://toonformat.dev/), a compact, indented encoding of the same data as `json`. Lists of flat objects (a port list, `snapshot ls`) print as one header and a row per item, which costs fewer tokens than JSON. Use it when an agent reads the result |
| `json` | programs | One JSON document, indented. A stable interface for scripts and parsers |

`toon` and `json` carry the same keys and values for every command, the error body included. The JSON examples in this reference show the shape; `toon` prints that same document. For example `backroom -o toon ls` prints:

```text
vms[2]:
  - vm:
      id: web-tests
      name: web-tests
    state: running
    addr: 10.0.2.15
  - vm:
      id: api
      name: api
    state: stopped
```

`exec -t` and `run -t` need a terminal, so they cannot be combined with `toon` or `json`.

## Errors

Errors go to stderr. With `--output json` they look like this:

```json
{"error": {"code": "invalid_config", "message": "invalid config: name: ...", "details": ["name: ..."]}}
```

With `--output toon` the same error is:

```text
error:
  code: invalid_config
  message: "invalid config: name: ..."
  details[1]: "name: ..."
```

`code` is one of `error`, `invalid_config`, `not_implemented` (planned, not built yet), `not_supported` (the backend cannot do it by design or on its platform, for example `screenshot` on `firecracker`, or on a WSL 2 distro; it exits 1), `not_found` (unknown VM or image) or `exists`, `running`, `paused` (the VM is paused and the command needs it running), `saved` (the VM is [saved to disk](../backends/pause-to-disk.md) and the command needs it running or its disk changed) or `saved_stale` (its saved state no longer matches the VM and was not used). See [Pause, resume and display](../backends/pause-display.md) for what `not_supported` covers.

## Commands

| Command | Status | Purpose |
| --- | --- | --- |
| `version` | works | Print version, commit, build date and platform |
| `doctor` | works | Check which backends are ready on this host and what to install when one is not |
| `config validate [file]` | works | Validate a VM definition |
| `image ls` | works | List images in the local image store |
| `image import <file\|url> <name>[:tag]` | works | Verify and add an image bundle to the local store |
| `image pull <registry>/<repo>[:tag\|@digest]` | works | Pull an image from an OCI registry into the local store, resumable and verified. See [Registry images](../images/registry.md) |
| `image push <name>[:tag] <registry>/<repo>:<tag>` | works | Push a local image to an OCI registry; refuses Windows images for public-looking registries |
| `image pull <name>[:tag]` | macOS only | A name without a registry host installs macOS from Apple's restore image into a base image (`--source`, `--sha256`). See [macOS guests](../backends/macos.md) |
| `up [name]` | works | Create (if needed), start and wait for the VM from the definition |
| `down [name]` | works | Stop and delete a VM; `down --keep` saves it to disk and keeps it instead |
| `status [name]` | works | Show the state of a VM |
| `pause [name]` | works on `qemu`, `vz`, `firecracker` and `hyperv` | Freeze a running VM, keeping its memory |
| `pause --save [name]` | works on `qemu`, `vz` and `hyperv` | Save a running VM's memory to disk and stop it, so it survives a restart. See [Pause to disk](../backends/pause-to-disk.md) |
| `resume [name]` | works on `qemu`, `vz`, `firecracker` and `hyperv` | Continue a paused VM, or start a saved one again from its saved state |
| `ls`, `list` | works | List VMs |
| `exec <name> -- <cmd...>` | works | Run a command in a VM |
| `run -- <cmd...>` | works wherever `up` and `exec` do | Run one command in a throwaway VM and delete it |
| `screenshot <name>` | works on `qemu`, `vz`, `hyperv`, `virtualbox`, `utm`, `proxmox` and `libvirt`; `container`, `firecracker`, `wsl2` and `vmware` return `not_supported` | Capture the guest display as a PNG |
| `input key\|type\|click\|move <name> ...` | works on `qemu`, `vz`, `hyperv`, `proxmox` and `libvirt`; keys and text only on `virtualbox`; keys, text and click on `utm` (no move); `container`, `firecracker`, `wsl2` and `vmware` return `not_supported` | Send keyboard and mouse input to the guest display |
| `cp <src> <dst>` | works with the `qemu`, `hyperv`, `container`, `firecracker`, `wsl2`, `virtualbox`, `vmware`, `utm`, `proxmox` and `libvirt` backends; `vz` has no `cp` and exits 2 with `not_implemented` | Copy files between host and VM |
| `snapshot create\|ls\|rm` | works on `qemu`, `hyperv`, `vz`, `firecracker`, `container`, `wsl2`, `virtualbox`, `vmware`, `utm`, `proxmox` and `libvirt` | Save, list and delete disk snapshots of a VM |
| `restore <snapshot> [vm]` | works on `qemu`, `hyperv`, `vz`, `firecracker`, `container`, `wsl2`, `virtualbox`, `vmware`, `utm`, `proxmox` and `libvirt` | Return a VM's disk to a snapshot |
| `branch <new-vm> [source-vm]` | works on `qemu`, `hyperv`, `vz`, `firecracker`, `container`, `wsl2`, `virtualbox`, `vmware`, `utm`, `proxmox` and `libvirt` (a full copy on `wsl2`) | Create a VM from a copy of another, copy-on-write where the backend supports it (see [Snapshots and branches](../concepts/snapshots-and-branches.md)) |
| `reap` | works with `proxmox` and `libvirt`; removes same-named Proxmox guests by vmid | Delete guests leaked on a remote hypervisor |

Exit code 2 (`not_implemented`) is left for a `vz` `cp`, a plain-name `image pull` off macOS, `reap` with no remote backend, and `pause` on drivers without it.

`name` defaults to the `name` in the definition file for `down` and `status`. VM states are `created`, `running`, `paused`, `saved` and `stopped`, and `unknown` when a driver cannot read the state. On `vz`, `ls` and `status` also show `starting` or `stopping` while a guest changes state, and `error` when Apple's Virtualization framework reports one.

### up

Resolves the image named in the definition from the local store (it fails with `not_found` if it was never imported, unless the name starts with a registry host: then `up` [pulls it](../images/registry.md#reference-an-image-in-backroomyaml) first), creates the VM if it does not exist, starts it and waits until the guest agent answers. It is safe to repeat: on a VM that is already running it changes nothing, exits 0 and prints `<name>: running (already running, left alone)` (with `--output toon` or `--output json` the plain status). `mounts` are attached and `provision` steps run (once, on the first boot) before `up` returns; a failing step fails `up`. See [Backends](../backends/index.md#linux-qemukvm).

A VM [saved to disk](../backends/pause-to-disk.md) with `pause --save` is started again from its saved state; `up --fresh` discards the saved state and boots the VM from its disk instead. With `--wait`, `up` then runs the definition's [`ready` probe](../concepts/config-versus-image.md#ready-probe) in the guest until it exits 0, so a script can start using the guest as soon as `up` returns. If the probe still fails after its `retries` attempts, `up` exits 1 and the error names the probe and the last failure; the VM is left running so you can look at it. Without a `ready` block it returns at once, since the guest agent already answered. With `--output toon` or `--output json` it prints the status plus `ready` and `attempts`.

If `up` created the VM in this call and the start is refused or fails before the guest ran (a missing hypervisor binary, a port another program took a moment ago, a host that is down), `up` deletes that VM again, prints `removed <name>` on stderr and exits 1 with the start error, so `ls` shows nothing left over. It never removes a VM that existed before the call, and it never removes a guest that booted: when the guest ran but never became ready, or a `mounts` copy or `provision` step failed, the VM stays so you can look at it, and `backroom down` removes it.

`backroom up <name>` starts the existing VM `<name>` (for example a branch) without reading the definition file. It never creates a VM: an unknown name fails with `not_found`.

### down

Stops and deletes the VM; with `--keep` it saves the VM to disk and keeps it instead (see [Pause to disk](../backends/pause-to-disk.md#keeping-a-vm-with-down---keep)). When the definition sets `stop_timeout` and names this VM, `down` first asks the guest OS to shut down and waits up to that long, then forces it off. The setting is read from `--config` only when the VM being removed is the one the definition names; otherwise each driver's own stop behavior applies. A driver that cannot ask a guest to shut down fails with exit code 2 and leaves the VM alone instead of ignoring the setting. The `qemu` driver sends an ACPI power-down, `vz` has the agent of a macOS guest shut it down and asks a Linux guest to stop, `hyperv` uses the shutdown integration service, and `utm` asks UTM to request a guest stop; the guest must act on the request (a minimal image without an init that handles ACPI power-down is forced off after the timeout).

With `--keep` the VM is not deleted: a running or paused VM is saved to disk like `pause --save` and stops, and `resume` or `up` starts it again where it left off. It prints `demo: kept, saved` (JSON: `{"name", "deleted": false, "kept": true, "state"}`). A VM that is already saved, or stopped, is left as it is. `stop_timeout` does not apply, since nothing is shut down. A driver that cannot save to disk fails with `not_supported` and leaves the VM alone. See [Keeping a VM](../backends/pause-to-disk.md#keeping-a-vm-with-down---keep).

### pause and resume

```text
backroom pause [--save] [name]
backroom resume [name]
```

`pause` freezes a running VM: its CPUs stop and its memory stays where it is, so `resume` continues exactly where the guest left off, with every process still running. Nothing is written to disk and nothing survives `down`, a host reboot or the VM's process dying. Both print the resulting status, `demo: paused` or `demo: running`, and both are safe to repeat. `name` defaults to the definition file's.

A paused VM is still a live VM: it keeps its memory and its name. `exec`, `cp`, `input` and `up` refuse it with the `paused` error and tell you to `resume`. `status` and `ls` show `paused`, `down` removes it, and `snapshot`, `restore` and `branch` refuse it like a running one (they need a stopped VM). `screenshot` still works on `qemu` and returns the last frame. On `qemu` and `vz` the guest's clock does not advance while paused, so `resume` sets it to the host's time through the guest agent. It does so for Linux guests on both, and for Windows guests on `qemu`, where it takes several seconds. See [The guest clock after a pause](../backends/pause-display.md#the-guest-clock-after-a-pause) for each driver.

A VM that is not running (`created` or `stopped`) cannot be paused. The drivers use QMP `stop` and `cont` (`qemu`), the Virtualization framework's pause and resume (`vz`), the Firecracker API (`firecracker`) and `Suspend-VM` and `Resume-VM` (`hyperv`). The `container` and `utm` backends cannot freeze a guest and return `not_supported`.

`pause --save` is the variant that survives a host reboot or the VM's process dying. It does not survive a plain `down`, which deletes the VM, its disk and its saved state together (a saved state is only valid for that VM's disk); `down --keep` is the way to stop a VM and keep it. It writes the memory to disk and stops the VM, which then shows as `saved`; `resume` or `up` starts it again where it left off, after checking that its disk, firmware and machine settings are unchanged (a mismatch fails with `saved_stale` and starts nothing). `up --fresh` throws the saved memory away and boots from the disk. `exec`, `cp` and the other verbs that need a running guest fail with `saved`, and `snapshot`, `restore` and `branch` refuse a saved VM unless `--stop` discards its memory. It works on `qemu`, `vz` (macOS 14 and newer) and `hyperv`; the other drivers return `not_supported`. See [Pause to disk](../backends/pause-to-disk.md).

### cp

```sh
backroom cp ./build.sh demo:/tmp/build.sh   # host to guest
backroom cp demo:/var/log ./logs            # guest to host
```

Exactly one side is `<name>:<path>`, a path inside the named running VM. The other is a host path. A host path that contains a colon can be written with a leading `./`. Like `cp -r`, the copy goes into the destination when that is an existing directory, else it becomes the destination. Regular files and directories are copied with their permission bits; symlinks, devices, sockets and pipes are an error. Entries in a guest-to-host copy that would land outside the destination are refused. With `--output toon` or `--output json` it prints `{name, src, dst, copied}`.

A copy can be slow, because on several backends it goes over the guest's serial port. An amd64 Linux guest under KVM measured about 10 KB/s in and 17 KB/s out, so a 2 MB file takes minutes, and a Hyper-V guest is slower still. For large files, see the [known limits](../backends/index.md#known-limits) of each backend.

Ctrl-C (or SIGTERM) stops the copy, prints `interrupted` and exits 130. A second Ctrl-C quits backroom at once. A copy into the guest that stops early leaves the destination as it was, since the guest unpacks the copy only once the last of it has arrived; a copy out of the guest keeps what it has written so far. A copy out of the guest checks each part it gets, by its length and a checksum the guest sends, and asks again for a part that arrived damaged or whose connection dropped, up to 4 times in all. When a part never arrives whole it fails, with `did not arrive whole in 4 tries` or `lost the connection to the guest agent`, and also keeps what it has written so far. A guest image built before this check sends no checksum, so the last part of a copy is not checked there, and a damaged last part fails the copy; rebuild the image to get the whole check. Like [`exec`](#exec), a copy waits up to a minute for the guest agent to answer before it sends each part, and fails with `guest agent did not answer` when it does not.

While a copy runs, the guest keeps it in a `backroom-xfer-*` file in its temp folder (`C:\Windows\SystemTemp` in a Windows guest). A copy out tells the guest to delete that file once it has the whole copy, and a copy that stops early, in either direction, tells it too. When backroom cannot tell it, because backroom was killed or lost the guest, the guest deletes the file once the copy has gone 10 minutes without a chunk, also after a guest restart. A guest image built before this keeps such files; rebuild it to get the cleanup.

On the `qemu` backend, a copy to or from an arm64 Linux guest can pause for 15 seconds at a time when the image was built with backroom 1.3.0 or earlier. The agent in such an image can sleep through a request until backroom sends the next one. Rebuild the image to get the fix. If your host also runs backroom 1.3.0 or earlier, such a copy never finishes.

### exec

```sh
backroom exec [-t] [-i] [--env KEY=VALUE]... [--dir /path] [--user name] <name> -- <command> [args...]
```

Runs the command in the guest and waits. Stdout and stderr are streamed to backroom's own as the command produces them, so a long build or test run shows progress as it goes. The two streams stay separate, and backroom exits with the command's exit code. The definition's `env`, `secrets`, `workdir` and `user` are applied first; `--env`, `--dir` and `--user` override them (see [secrets](../concepts/config-versus-image.md#secrets)). Windows guests run commands as the agent's own account, so `user` is rejected there.

Ctrl-C (or SIGTERM) stops the command in the guest, keeps everything it printed so far and exits 130. A second Ctrl-C quits backroom at once. With `--output toon` or `--output json`, stdout is one document, `{"exit_code": 0, "stdout": "...", "stderr": "..."}`, written when the command ends or is interrupted, so nothing streams in that mode.

**The whole output.** backroom prints everything the command wrote before it exits with the command's code, however slowly the guest's console or your terminal takes it. A process that the command started in the background can keep the output open after the command exits. backroom then waits until that process has written nothing for 3 seconds in all, and exits with the command's code. When such a process writes more than 1 MiB after the command exits, `exec` stops reading and fails with `the output is incomplete`. On a slow console that takes minutes, so redirect the output of a background process: `backroom exec demo -- sh -c 'server > /tmp/server.log 2>&1 &'`. When the guest's console loses part of the output on the way, as COM1 can for a Linux guest on Hyper-V, `exec` fails with `some of the command's output was lost on the way from the guest` and says how many bytes did not arrive. The command ran in both cases, so look in the guest before you run it again. A guest image built before these checks can still drop the end of a slow output and exit 0. Rebuild the image to get them.

**A guest that is restarting.** Before it sends the command, backroom pings the guest agent and waits for the answer, pinging again every 2 seconds while nothing comes back. A guest that is restarting answers once its agent is back, and the command then runs. When nothing comes back for a minute, `exec` fails with `guest agent did not answer in 1m0s, so the request was not sent` and closes its connection to the guest, so the next command can reach the agent (a Hyper-V guest takes one command at a time). The command did not run, so running it again is safe. Every command that talks to the agent waits the same way, `cp` included.

**A guest that stops answering.** A command can run for hours and print nothing, so backroom sets no limit on it. While nothing comes back, backroom asks the agent every 15 seconds whether it still runs the command. `exec` fails with `lost the guest agent's answer` in two cases:

- The guest or its agent restarted. `exec` fails within 30 seconds after the agent is back.
- Nothing came back for 5 minutes. The guest or its agent has probably stopped.

The command can have run in both cases, so look in the guest before you run it again. A paused VM does not count as a guest that stopped: the command continues after `resume`. `cp` ends the same way.

The first case needs an agent that can answer the question. With an older guest image, a restart in the middle of a command leaves `exec` waiting. Rebuild the image to get the error.

**Stdin.** When backroom's stdin is a pipe or a file, it is sent to the command, and the command sees end of file when the input ends. `backroom exec demo -- cat < notes.txt` and `cat notes.txt | backroom exec demo -- wc -l` work, and so does feeding a script to a shell. A terminal stdin is not forwarded unless you pass `-i`; `/dev/null` (`NUL` on Windows) is never forwarded. Input is flow controlled, so a command that does not read its stdin does not make backroom buffer it.

**Terminal.** `-t` runs the command on a pseudo-terminal in the guest, for programs that want one: `backroom exec -t demo -- sh`, `backroom exec -t demo -- top`. The pseudo-terminal starts at the size of yours and follows your window as you resize it. While the command runs your terminal is in raw mode, so every key goes to the guest, Ctrl-C included (the guest turns it into SIGINT for the foreground program), and it is restored when the command ends. A terminal has one output, so stderr arrives mixed into stdout. The guest gets `TERM=xterm` unless you set `TERM` with `--env`. `-t` cannot be combined with `--output toon` or `--output json`. With `-t` and a piped stdin, the pipe is sent as keystrokes and the pseudo-terminal echoes it. Terminals work in Linux, macOS and Windows guests. In a Windows guest the command runs on a ConPTY pseudo-console (Windows 10 version 1809 or later), so `backroom exec -t win -- cmd` and `backroom exec -t win -- powershell` give an interactive shell and resizing your window resizes the console. A Windows terminal ends its input with Ctrl-Z and Enter rather than Ctrl-D, which is what backroom types when a piped stdin ends, and `TERM` means little to Windows programs. An image built before this agent has no terminal support and `-t` tells you to rebuild it (`make agent-windows-arm64`).

A guest image built before stdin support has an agent that cannot read stdin: backroom prints a note on stderr and runs the command with no input, and `-t` fails with a message telling you to rebuild the image. Rebuild the image to get both.

A guest image built before streaming existed still works: its agent runs the command buffered, so the output arrives when the command finishes and an interrupt cannot keep it. Rebuild the image to get streaming.

### run

```sh
backroom run [-t] [-i] [--env KEY=VALUE]... [--dir /path] [--keep] -- <command> [args...]
```

Creates a throwaway VM from the definition file, starts it, runs one command and deletes the VM. Use it for one-off work where `up`, `exec` and `down` would be three steps. The image must already be in the store, as for `up`.

- The VM is named `<name>-run-<6 hex>`, so several runs can go in parallel and none collides with the VM `up` manages. Names longer than 52 characters are shortened to fit.
- The command's stdout and stderr are streamed as it produces them, as for `exec`, and `backroom` exits with its exit code. With `--output toon` or `--output json`, stdout is one `{"name": "...", "exit_code": 0, "stdout": "...", "stderr": "..."}` document written at the end.
- The VM is deleted whether the command succeeds, fails or the run is interrupted with Ctrl-C or SIGTERM. An interrupt stops the command, keeps the output shown so far and exits 130. If the delete itself fails, the error names the VM so you can run `backroom down <name>`.
- `--keep` skips the delete and prints the VM name on stderr, for inspecting a failure. It does not keep a VM whose start was refused before the guest ran (nothing to inspect): that one is deleted as for `up`, and the error is printed without a `kept` line.
- Like `exec`, `run` forwards stdin and takes `-t` and `-i` (see [exec](#exec)), and flags after `--` belong to the guest command. Your terminal goes into raw mode only while the command runs, not while the VM is created or deleted. It also applies the definition's `env`, `secrets`, `workdir` and `user` the same way; `--env` and `--dir` override them, and there is no `--user`.

### doctor

```sh
backroom doctor
backroom doctor --output toon
backroom doctor --output json
backroom doctor --config backroom.yaml
```

Checks every backend this OS offers and says whether it is ready, with the reason and the exact fix for anything missing. It only reads the host and changes nothing, so run it first on a new machine or in a script before `up`.

- Linux: `qemu` (the `qemu-system` binary for the host architecture, `qemu-img`, access to `/dev/kvm`; optional `swtpm`, and on an x86-64 host the OVMF firmware, for Windows 11 guests).
- Linux: `firecracker` (see [Firecracker microVMs](../backends/firecracker.md)).
- macOS: `vz` (Apple silicon, macOS 13 or newer, `backroom-vzhost` next to `backroom` and signed with the `com.apple.security.virtualization` entitlement, Rosetta) and `qemu` (`qemu-system-aarch64`, `qemu-img`) and `utm` (`osascript` and UTM 5 or newer).
- macOS: `container` (Apple's `container` tool).
- Windows: `hyperv` (Windows PowerShell, the Hyper-V service, Administrator or Hyper-V Administrators rights) and `wsl2` (`wsl.exe` and a working WSL 2).
- Every OS also lists `virtualbox` (`VBoxManage`) and `vmware` (`vmrun`) as optional fallbacks that are never the default. They are ready when their tool is found.
- Any OS: `proxmox` and `libvirt`, listed only when their `BACKROOM_PROXMOX_*` or `BACKROOM_LIBVIRT_*` settings (or `BACKROOM_REMOTE_CREDENTIALS`) are present. Doctor reads the settings, asks the hypervisor over the network (reachable, credentials accepted, certificate verified) and warns about leaked guests past their TTL. `doctor --config` checks the backend a definition names even when nothing is configured, and says which variables to set. See [Proxmox](../backends/proxmox.md) and [libvirt](../backends/libvirt.md).

Each check is `required` or optional. A missing required check makes its backend `NOT READY`. A missing optional check only warns, and says what it is for: `/dev/kvm` (without it guests run under slow software emulation), `swtpm`, the arm64 UEFI firmware and `packer` (Windows guests and building their images), the other `qemu-system` architecture, Rosetta, and `save-state` (whether this host can [save a VM to disk](../backends/pause-to-disk.md): macOS 14 on Apple silicon for `vz`, and which way the installed QEMU does it).

The exit code is 0 when at least one backend is ready and 1 when none is, so a script can gate on it. With `--output toon` or `--output json` the report goes to stdout in both cases:

```json
{
  "os": "darwin",
  "arch": "arm64",
  "ready": true,
  "backends": [
    {
      "name": "vz",
      "default": true,
      "ready": false,
      "reason": "backroom-vzhost: backroom-vzhost not found next to backroom or on PATH",
      "checks": [
        {"name": "backroom-vzhost", "status": "fail", "required": true,
         "detail": "backroom-vzhost not found next to backroom or on PATH",
         "hint": "make build  # builds and signs bin/backroom-vzhost; keep it next to backroom or set BACKROOM_VZHOST"}
      ]
    }
  ]
}
```

`status` is `ok`, `warn` or `fail`. `hint` is present on every check that is not `ok` and has a known fix. `default` marks the backend `up` uses when the definition sets no `backend`.

#### Check one definition

```sh
backroom doctor --config backroom.yaml
backroom doctor -c backroom.yaml -o toon
```

Giving `--config` (or `-c`) with a file answers one question: would `up` take this definition here? A script can gate `up` on it. The flag takes a path; a bare `--config` is not enough. `doctor` reads the file like `up` does (an invalid file is an `invalid_config` error), then checks:

- Only the backend the definition selects: its `backend` field, else the host default. A backend this OS does not offer fails with `backend-available`.
- The image: `image` fails when `up` would not find the image either. An image that is only in a registry passes: doctor reads its manifest there and downloads no disk, and `up` pulls it. `image-backend` fails when the backend cannot boot the image. The `virtualbox` backend needs a `vdi`, `vmdk` or `vhd` disk and the `vmware` backend a `vmdk` disk, and both need an image of the host's architecture (`guest-arch`). The Hyper-V backend needs a `vhdx` disk, the qemu backend refuses a `vhdx` disk, and the vz backend needs an arm64 Linux bundle with a raw disk or a macOS base image.
- The rest of the definition, one check per field (shown once the image is readable). Each is the verdict of the same function the selected driver runs at create, so `up` does not refuse a field that passes here, and a failing one carries the driver's own message and a fix:
  - `resources`: less memory or fewer CPUs than the guest needs (2GiB for a Windows guest on `qemu`, what the image asks for with a macOS guest), a `resources.disk` the backend cannot grow the image's disk to (`hyperv`, and a raw disk on `utm`), or one smaller than the image's disk (`qemu` and `libvirt`). If the definition leaves `resources.disk` out on `qemu` or `libvirt`, the check says when the guest gets the image's own size.
  - `network-mode`: `none` fails on `utm`, `wsl2` and `container`, which cannot cut a guest off.
  - `display`: a size or scale the backend cannot apply, see [display](../concepts/config-versus-image.md#display).
  - `mounts`: the source must exist on this host, and a share's source must be a directory. A Windows guest takes `mode: copy` only (a share needs a Linux guest) and no `owner`; a Linux guest takes no Windows drive path as a target; `utm`, `firecracker`, `virtualbox`, `vmware`, `proxmox` and `libvirt` take `mode: copy` only; on the vz backend a copy mount needs the guest agent, which a macOS base image built without it lacks, and takes no `owner`.
  - `ports`: the Hyper-V and WSL 2 backends forward TCP only, so a `udp` port fails there, `vmware` takes no `ports`, and the remote backends need a Linux or macOS host for them.
  - `provision`: a step's `shell` must exist in the guest (`cmd` and `powershell.exe` only on Windows, `sh` and `bash` elsewhere) and `user` is refused on a Windows guest; on the vz backend provision needs the guest agent of a macOS base image.
- `state-path`: whether the VM's socket in the state directory (`BACKROOM_HOME`) fits the length limit of a unix socket path. A long state directory or VM name fails it.
- `up-preflight`: what `up` asks before it creates a VM.
  - `up` looks for the VM on every backend that has settings, so Proxmox or libvirt settings that are incomplete or wrong stop it even for a definition on a local backend.
  - A host port under `ports` must be free on `qemu`, `vz`, `firecracker`, `proxmox` and `libvirt`.
  - The VM's name must be free in the hypervisor on `hyperv`, `wsl2`, `container`, `virtualbox`, `vmware`, `proxmox` and `libvirt`, also when backroom did not make the VM that has it.
  - On a Mac, two running macOS guests are the most Apple allows.
- On `proxmox` and `libvirt`, `guest-support` asks the hypervisor whether it can run this guest. On Proxmox that includes whether the node's console accepts an API token.
- What the guest needs, as required checks: the `qemu-system` binary for the image's architecture and `qemu-img`; `swtpm` for a Windows guest, except on a Mac running a guest of its own architecture (no TPM under `hvf`) or when the image manifest says `"tpm": false`; the UEFI firmware (OVMF for amd64, the arm64 firmware for arm64) for a Windows guest or an arm64 image that boots from its disk. The host-wide extras (`packer`, Rosetta, the other `qemu-system` architecture) are left out; `/dev/kvm` stays a warning.

Doctor judges the definition as if the VM did not exist yet. If it does, `up` starts it as it was created, and `up-preflight` says so. Doctor does not answer for free disk space and memory, for a guest that does not boot, or for a name UTM already uses (asking UTM would start it). A port or a name can also be taken between `doctor` and `up`. For an image that is only in a registry, doctor reads the size of a `raw` or `qcow2` disk there. The size of any other disk, such as a `vhdx` for `hyperv`, is not known until `up` has pulled it. The `resources` check then says that it could not compare it.

The exit code is 0 when the definition can run here and 1 when it cannot. The report has the same shape as above with one backend and a `config` object:

```json
{
  "os": "darwin",
  "arch": "arm64",
  "ready": false,
  "config": {"name": "win", "backend": "qemu", "backend_from": "config", "image": "win:11", "guest": "windows/arm64"},
  "backends": [{"name": "qemu", "default": false, "ready": false, "reason": "swtpm: swtpm not found on PATH", "checks": []}]
}
```

`backend_from` is `config` or `default`. Checks of a ready host are not repeated here; the list is cut for the example.

### screenshot

```sh
backroom screenshot <name> --file shot.png
```

Without `--file`, the PNG bytes go to stdout. With `--output toon` or `--output json`, `--file` is required and the result is `{"file": "shot.png", "bytes": 4428}`.

### snapshot, restore and branch

```text
backroom snapshot create <snapshot> [vm] [--stop]
backroom snapshot ls [vm]
backroom snapshot rm <snapshot> [vm]
backroom restore <snapshot> [vm] [--stop]
backroom branch <new-vm> [source-vm] [--stop]
```

Disk-level copies, copy-on-write on most backends; see [Snapshots and branches](../concepts/snapshots-and-branches.md). The VM name defaults to the one in the definition file. The VM must be stopped: without `--stop` a running VM is refused (error code `running`), with it backroom powers the guest off first (`vz` shuts a macOS guest down cleanly and asks a Linux guest to shut down, and `container` sends SIGTERM and waits a second; the other backends cut power at once, like `down`). A snapshot holds the disk only, never memory.

- `snapshot create` fails with code `exists` if the name is taken. Names are letters, digits, `.`, `_` and `-`, up to 63 characters.
- `snapshot ls` prints name and creation time; `--output toon` and `--output json` print `{"vm", "snapshots": [{"id", "name", "created"}]}`. `snapshot rm` works on a running VM.
- `restore` discards every write since the snapshot and keeps the snapshot, so it can be restored again. The VM is left stopped.
- `branch` creates the new VM stopped, with the source's resources, mounts and exec defaults, and none of its snapshots. A branch gets none of the source's host port forwards either, so both can run at the same time. Start it with `backroom up <new-vm>`.

### input

```sh
backroom input key demo ctrl+alt+delete    # one key, with optional modifiers
backroom input type demo "ls -l"$'\n'       # text, one key press per character
backroom input move demo 640 360           # guest pointer to x,y
backroom input click demo 640 360          # move, then click
backroom input click demo 640 360 --button right
```

Input goes to the guest's virtual keyboard and pointer only. The host's focus, keyboard and cursor are never used, so you can keep working while a guest is driven.

- `key` takes one key with modifiers joined by `+`: `shift`, `ctrl`, `alt` and `super` (`cmd` and `win` are aliases). Keys are letters, digits, US punctuation, `enter`, `tab`, `space`, `backspace`, `delete`, `escape`, `insert`, `home`, `end`, `pageup`, `pagedown`, the arrows and `f1` to `f12`.
- `type` assumes a US keyboard layout. A newline presses `enter`. A character that is not on a US keyboard is an error and nothing is sent.
- `x` and `y` are guest display pixels from the top-left. Take a [screenshot](#screenshot) to see the size. A point outside the display is an error.
- `--button` is `left` (default), `right` or `middle`. The `vz` backend only supports `left` and says so.
- With `--output toon` or `--output json` the result is `{"vm": "demo", "kind": "key", "sent": "key ctrl+c"}`.

To check that a backend leaves the host alone, run `scripts/verify-no-host-focus.sh <name>` against a running VM. It compares the host's focused window and mouse position before and after driving the guest. It exits 0 when nothing changed, 1 when something did, and 2 when it could not tell (for example no X11 session, a Mac that does not say which app is in front, or a locked or disconnected Windows session). Exit 2 is never a pass. See [Backends](../backends/index.md#host-focus).

### reap

```sh
backroom reap --dry-run
backroom reap
backroom reap --owner ci-4 --all
```

Deletes the guests that the `proxmox` and `libvirt` backends created and left behind, for example when a CI job was killed before `down`. Each remote guest carries a label with its owner and its expiry (the TTL, `BACKROOM_REMOTE_TTL`, 8 hours by default), stored on the hypervisor, so `reap` works from any machine and finds guests made by any other. It never touches a guest without the backroom label.

- With no flags it deletes the guests of every owner that are past their TTL.
- `--owner <name>` limits the sweep to one owner. The name is lowercased and reduced to letters, digits and `-`, as in the label; a name with none of those is an error.
- `--all` also deletes guests that have not expired. It needs `--owner`, so one command cannot take every guest on a shared host.
- `--dry-run` lists what would go and deletes nothing. Run it first.

Reap deletes each guest by the hypervisor's own id (the Proxmox vmid, shown in the `ID` column), not by name. Proxmox allows two guests with one name, which two simultaneous creates of the same name can produce; every other command refuses that name, but `reap` lists both guests, one row each with its own id, and deletes the ones that are expired. The local record of a name goes only when no guest of that name is left.

A guest that fails to delete is shown with its error, the sweep carries on and the exit code is 1. With `--output toon` or `--output json` the result is `{"dry_run": false, "guests": [{"driver", "name", "id", "owner", "created", "expires", "expired", "deleted", "error"}]}`; `id` is empty where the hypervisor has no id beyond the name. Exit code 2 means no remote backend is configured.

### image import

```sh
backroom image import ./minimal.tar.gz minimal:1.0 --digest sha256:<hex>
backroom image import https://example.com/minimal.tar.gz minimal:1.0
```

The tag defaults to `latest`. `--digest` makes the import fail if the archive's sha256 differs. See [Images](../images/index.md).

### image push and image pull

```sh
backroom image push minimal:1.0 localhost:5050/team/minimal:1.0 --chunk-size 256MiB
backroom image pull localhost:5050/team/minimal@sha256:<digest>
```

Both print `<reference> <image digest>`; with `--output toon` or `--output json` push prints `{"reference", "digest"}` and pull prints `{"image", "cached"}`. A Windows image is never pushed to ghcr.io, docker.io, quay.io and similar registries unless `--allow-public-windows` is given. `--insecure` allows plain HTTP to a registry outside loopback and private networks. Credentials, resuming and the artifact format are in [Registry images](../images/registry.md).

## Examples

```sh
backroom version
backroom --output toon config validate examples/backroom.yaml

backroom image import minimal.tar.gz minimal:1.0
backroom up
backroom exec web-tests -- uname -a
backroom exec web-tests -- sh -c 'cat > /tmp/in' < notes.txt
backroom exec -t web-tests -- sh
backroom --output toon status
backroom screenshot web-tests --file shot.png
backroom down

backroom run -- sh -c 'uname -a && make test'
```
