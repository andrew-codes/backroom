# 0024 - WSL 2 driver (Linux guests on Windows)

Status: accepted (captain intent for issue 19). Refines 0003 and 0007; the behaviour contract is the `Backend` interface, as for issue 13.

## Evaluation

The issue asks to evaluate the limits (no display, shared kernel) before building. Facts below come from the `wsl.exe` command line and WSL documentation; nothing here was run against a real WSL, because the work was done on a Mac (`command -v wsl wsl.exe` finds neither). The guest-side commands were run against a Linux container instead (see Testing). Every row marked "to verify" is in the verify list of `docs/backends/wsl2.md`.

| Capability | WSL 2 | Verdict |
| --- | --- | --- |
| create, delete | `wsl --import <name> <dir> <rootfs.tar[.gz]> --version 2`, `wsl --unregister` | works |
| start, stop | a distro runs while it has a process; `wsl --terminate`; `wsl -l --running -q` lists what runs | works with a keeper process |
| exec, streaming, stdin, exit code | `wsl -d X --exec cmd args` has no shell, forwards stdin and standard streams, returns the command's exit code | works |
| exec env and secrets | `WSLENV` lists variables of the `wsl.exe` process to hand to the Linux process, so values stay off command lines | works (to verify) |
| exec user and dir | `--user <name>`, `--cd <dir>`; no numeric uid | works, uid resolved with `id -nu` |
| exec tty | `wsl.exe` needs a console for a pty; backroom's streams are pipes | works through util-linux `script` in the guest |
| cp | none built in; tar through `--exec` pipes | works |
| snapshot, restore, branch | `wsl --export` to tar, `wsl --import` from tar; no copy-on-write at the distro level | works as full copies, not CoW |
| ports | WSL forwards a guest listener to host localhost on the same port number; other mappings need `netsh interface portproxy` to the guest's NAT address | works (equal ports without admin; others elevated, NAT only) |
| mounts | the Windows drives are mounted in every distro under `/mnt` | share is a bind mount of the `wslpath -u` path; copy as everywhere |
| screenshot, input | no virtual display, keyboard or pointer. WSLg renders GUI apps as host windows over RDP, outside backroom's reach and not capturable without taking focus | not supportable |
| network none | all distros share one VM and one network | not supportable |
| resources | `.wslconfig` is global to the one VM; a distro's disk is a growing VHDX | not per guest |
| shared kernel | one Microsoft kernel for every distro, no per-guest kernel or modules | documented limit, not a blocker |

Decision: build it. The contract is met for create, start, stop, delete, exec (streaming, stdin, tty), cp, snapshot, restore, branch, status, ls and the config fields. Screenshot and input cannot exist on a distro, so they return `ErrNotSupported`, a typed error that is not `ErrNotImplemented`, and `docs/backends/wsl2.md` lists them. Stopping to report was only warranted if exec had been impossible.

## Shape

- Control plane: `internal/wsl`. `Runner` runs `wsl.exe` (`Output`, `Stream` with env and stdin, detached `Spawn`); `Client` builds the argument lists and parses the output; `ExecRunner` is the real one. `wsl.exe` prints UTF-16 to a pipe, so output is decoded (`Decode`), and it is asked for UTF-8 with `WSL_UTF8=1` too. Distros are listed with `--quiet` and `--running --quiet`, never by the translated state column, and only names that match `backroom-<dns-label>` are kept, so the user's own distros are never touched.
- Driver: `internal/backend/wsl2*.go` over the `wslControl` interface (`wsl.Client` implements it) and `wslPorts` (`hyperv.PowerShell` implements it with `netsh`). Tests use fakes for both, plus an opt-in Docker-backed `Runner` that runs the guest side against a real Linux userland (`wsl2_docker_test.go`).
- No agent. A guest is a plain root file system, so any distro image works. `guestClient` (in `provision.go`) is the two methods provision and copy mounts need (`Exec`, `PutAs`); `agent.Client` and the wsl2 guest both implement it. `agent.PackTar` and `agent.ExtractTar` export the cp tar code, with the same untrusted-stream checks.
- Image: manifest `disk_format` gains `rootfs` (a tar, tar.gz or tar.xz of a Linux root file system, no kernel, Linux only). The architecture must equal the host's. qemu, hyperv and vz refuse it; `doctor --config` says which backend to use.
- State: `<home>/wsl2/<name>/` (`vm.json`, `distro/` for the imported disk, `snapshots/<name>.tar`), not `<home>/vms/`, because the Hyper-V driver on the same host reads `vms/` and the router asks each driver in turn. Names are not unique across drivers; documented.
- Distro name `backroom-<name>`. Start launches a detached hidden `wsl.exe --exec tail -f /dev/null` as the keeper (WSL ends a distro with its last process, and a background process of a finished `wsl.exe` call does not count unless systemd runs), then polls until the distro runs `true`. Stop is `wsl --terminate` when it runs; a stopped distro is left alone because `wsl.exe` does not always accept it. `StopGraceful` runs `systemctl poweroff` or `kill -s TERM -- -1` and waits.
- Exec: `--exec` so no shell, `--cd ~` by default (`wsl.exe` would otherwise start in the Windows working directory), env via `WSLENV`. A terminal runs `script -qefc 'stty rows R cols C; tty > /tmp/.backroom-tty-<id>; exec <quoted argv>' /dev/null`; a resize runs `stty -F "$(cat <file>)" rows R cols C` as root, which makes the kernel send SIGWINCH.
- Snapshots: full copies by export and import; the record keeps the first-boot state with each so a restore repeats provisioning exactly when the snapshot predates it. A branch drops snapshots and `ports` like the other drivers.
- Ports: only host-differs-from-guest forwards use `netsh` (`proxied()`); equal ones rely on WSL localhost forwarding. NAT networking only; mirrored mode has no separate guest address and fails with a message.
- Not selectable by default: Hyper-V stays the Windows default; `optionalDrivers` on Windows offers `wsl2` (`drivers_windows.go`). `doctor` lists `wsl2` as a second, non-default Windows backend (checks `wsl.exe` and `wsl --status`).
- Error code: `not_supported`, exit code 1 (`ErrNotSupported`). Exit code 2 stays for planned work.

## Testing

- Unit tests: fakes for `Runner`, `wslControl` and `wslPorts` cover the driver on every OS; `ExecRunner` is tested with a shell script standing in for `wsl.exe` (not on Windows).
- `BACKROOM_E2E_WSL2_DOCKER=1 go test -run WSL2Docker ./internal/backend` drives the real driver against a Debian container: exec, env, users, stdin, copy mount and owner, provision once, cp both ways, terminal and resize, stop, snapshot, restore, branch, graceful stop, delete. It found two bugs the fakes could not (cp from the guest failing on tar padding, terminate of a stopped distro).
- `internal/cli/e2e_wsl2_windows_test.go`, tag `wsl2_integration`, runs the CLI against a real WSL on Windows. No CI job: hosted Windows runners have no nested virtualization for WSL 2 and a self-hosted job must not be reachable from fork PRs (`agent-docs/runners.md`).

## Not done

- Per-guest cpus, memory and disk (`wsl --manage --resize` could cap the disk).
- UDP forwards, mirrored networking forwards with different numbers.
- Share mounts from UNC paths, and from distros with `automount` off.
- Copy-on-write snapshots (`wsl --export --vhd` plus differencing is not supported by WSL).
- A published WSL image; `images/wsl2/build.sh` builds one from a container image.
