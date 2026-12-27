---
name: backroom-test-desktop-app
description: Use when you must run, drive and check a desktop app (or any program that needs a real display) inside a throwaway local VM with backroom, without taking the host's focus, mouse or keyboard. Covers boot, copying the app in, launching it, screenshots, keyboard and mouse input, exit codes and cleanup.
---

# Test a desktop app in a backroom guest

backroom runs ephemeral local VMs. This guide boots one, puts your app in it, drives the guest display with `screenshot` and `input`, and deletes the VM when done. The host is never touched: guests run headless, and `input` and `screenshot` go to the guest's virtual devices.

## When to use it

- The app needs a real OS or a display, and you do not want it on the host.
- You need to see the screen (`screenshot`) or press keys and click (`input`) without stealing the user's focus.

Do not use it for work a plain process can do. Use the host directly.

## Which backend and guest

| Host | Guest | Backend | Works today |
| --- | --- | --- | --- |
| macOS (Apple silicon) | arm64 Linux | `vz` (default) | up, exec, screenshot, input, provision, ports, copy mounts. No `cp` |
| macOS (Apple silicon) | macOS | `vz` (default) | same as above, at most two guests at once; needs a one-time base image (`backroom image pull`) |
| macOS (Apple silicon) | arm64 Linux | `qemu` (`backend: qemu`) | up, exec, `cp`, screenshot, input, mounts, provision |
| macOS 26 (Apple silicon) | Linux from an OCI image | `container` (`backend: container`) | up, exec, `cp`, mounts, provision, ports. No screenshot and no input (no display), so it cannot test a desktop app |
| macOS (Apple silicon) | Windows 11 ARM64 | `qemu` (`backend: qemu`) | exec, `cp`, screenshot, input, copy mounts. You supply the image, see [the Windows ARM64 image guide](https://github.com/andrew-codes/backroom/blob/main/docs/images/windows-arm64.md) |
| Linux | amd64 or arm64 Linux | `qemu` | up, exec, `cp`, screenshot, input, mounts, provision, ports. `cp` to an amd64 guest is slow under KVM (about 10 KB/s in and 17 KB/s out), so keep files small or use a share mount |
| Linux with KVM | Windows 11 amd64 | `qemu` | exec, `cp`, screenshot, input, copy mounts, ports. You supply the image, see [the Windows amd64 image guide](https://github.com/andrew-codes/backroom/blob/main/docs/images/windows-amd64.md). Needs OVMF and swtpm |
| Linux with KVM | Linux of the host's architecture | `firecracker` | up, exec, `cp`, copy mounts, provision, ports. **No screenshot and no input** (`not_supported`), so it cannot run a desktop app: use `qemu` for that. Project docs only, not run live here |
| Windows | Windows or Linux x86-64 | `hyperv` | up, exec, `cp`, screenshot, input, mounts, provision, ports. `cp` is slow (about 1 KB/s into a Windows guest and 0.75 KB/s back, about 0.25 KB/s into a Linux one), so keep files small. Needs an elevated session |
| Windows | Linux, host architecture | `wsl2` (`backend: wsl2`) | no display: `screenshot` and `input` fail with `not_supported`, so it cannot test a desktop app. Use it for command-line work, see [the WSL 2 backend doc](https://github.com/andrew-codes/backroom/blob/main/docs/backends/wsl2.md) |

The image from `make linux-arm64-disk-image` is checked by the Go tests `TestVZLinuxDiskIntegration` (X session drawn, seen in a screenshot) and `TestE2EArm64DiskImageStateOnQEMU`; both skip without their image variable. The `xcalc` and `input` steps in this guide were not run end to end by the guide's author. macOS guests were not run (they need an image and a Mac); Windows guests were run on `qemu` (below) and on `hyperv` by the project's Hyper-V checks, not by this guide. Hyper-V keyboard input is tested in CI on a real Linux guest; Hyper-V pointer input (`input click`) is not in CI and was checked live on a Windows 11 guest's sign-in screen.

Known limits: the image bundle comes from you (backroom ships none; the repo can build a minimal arm64 Linux console image with `make linux-arm64-image`, which has no desktop and keeps no state, and a disk-backed arm64 Linux image with Xorg, `xterm`, `xcalc` and a `builder` user with `make linux-arm64-disk-image`; otherwise use a guest image that has the display stack your app needs). `input type` assumes a US layout. On `vz` only the left mouse button works. Windows guests take `exec -t` (ConPTY, needs an image with a current agent) and reject `user`. The guest display is 1280 by 800 on `vz` Linux guests by default; `display: {width, height}` changes it.

## On a Windows guest

Verified on Windows 11 ARM64 (QEMU, Apple silicon Mac, hvf, Windows 10.0.26300.9457) on 2026-12-02, except: `input type` and `input click` were not run because they change the guest app. `exec`, exit codes, `cp` both ways, a background process, `screenshot`, `input move` and `input key` (`shift+home`; a bare modifier such as `shift` is not a key) passed. The Unix steps below (`sh -c`, `nohup ... &`, `runuser`, `grep`, `mount -t virtiofs`, `xcalc`) do not exist there. Use these instead:

- Run a command: `backroom exec <name> -- cmd /c ver`, or `-- powershell -NoProfile -Command "..."`. The exit code is still the command's.
- Launch in the background: `backroom exec <name> -- powershell -NoProfile -Command "Start-Process -WindowStyle Hidden <exe>"`, then read its log with `cmd /c type C:\path\app.log`.
- `cp` takes a guest path with a drive letter: `backroom cp ./app.exe <name>:C:\Temp\app.exe`. Mounts must be `mode: copy`.
- `screenshot` and `input` work as written. `input key` needs a real key: a modifier alone is an error (`unknown key "shift"`), so send `shift+home` or `ctrl+s`, never `shift`. The agent runs as SYSTEM, so a GUI app it starts may not appear on the interactive desktop; check with a screenshot.

## Prerequisites

1. `backroom doctor` exits 0 (at least one backend ready). A missing required check prints the exact fix.
2. The image is in the local store: `backroom image ls` shows it. If not: `backroom image import <file|url> <name>:<tag>`.
3. A `backroom.yaml` for the guest (see the `author-config` guide), checked with:

   ```sh
   backroom doctor --config backroom.yaml
   ```

   Exit 0 means the host, the image, and the definition's resources, network-mode, display, mounts, ports and provision rules that doctor checks are fine. Exit 1 prints which check failed (image missing, backend cannot boot the image, missing `qemu-system`, `swtpm` or firmware).

## Steps

Use `--output toon` everywhere you parse results. Take the VM name from `name:` in the definition.

1. Boot and wait until usable. Add a `ready:` probe to the definition if "agent answered" is too early:

   ```sh
   backroom --output toon up --wait
   ```

   It prints `{"vm": ..., "state": "running", "ready": true, "attempts": 1}`. `up` fails with exit 1 and leaves the VM running if the probe never passes. Running `up` again on a VM that is already running is safe: it exits 0 and starts nothing, so no status check is needed first.

2. Get the app in. Pick one:

   - Copy at first boot: `mounts: [{source: ./dist, target: /app, mode: copy}]` in the definition.
   - Live host directory: `mode: share` (the default). It works on `qemu` and Hyper-V Linux guests. On `vz` it is attached as virtio-fs tag `backroom` and you mount it yourself: `backroom exec <name> -- mount -t virtiofs backroom /mnt`.
   - After boot with `cp` (every backend except `vz`; slow on `hyperv`): `backroom cp ./app.bin <name>:/tmp/app.bin`.

3. Launch the app in the background so `exec` returns. On the repo's disk-backed image the display is `:0` and apps run as `builder`: `backroom exec <name> -- sh -c 'runuser -u builder -- env DISPLAY=:0 nohup xcalc > /tmp/app.log 2>&1 &'`. In general, the guest agent returns when the command exits, so background it and send output to a file:

   ```sh
   backroom exec <name> -- sh -c 'nohup /app/run > /tmp/app.log 2>&1 &'
   ```

   On a macOS guest, start an app with `backroom exec <name> -- open -a TextEdit`: it opens in the signed-in user's session. `nohup` fails there with `can't detach from console`, so leave it out for a background command. The command keeps running after `exec` returns.

4. Look at the screen. Wait until the app has drawn, then capture:

   ```sh
   backroom --output toon screenshot <name> --file shot.png
   ```

   Result: `{"file": "shot.png", "bytes": N}`. Look at the PNG with your image reader. A black frame means the guest has not drawn yet (or has no virtio GPU driver); wait and retry. If it stays black on a Windows guest, its display turned off while idle: press a key (`backroom input key <name> escape`), then retry.

5. Drive it. Coordinates are guest pixels from the top-left, so read them off the screenshot:

   ```sh
   backroom input type <name> "hello"$'\n'      # a newline presses enter
   backroom input key <name> ctrl+s             # modifiers: shift ctrl alt super, combined with a key
   backroom input click <name> 640 360          # --button right|middle (not on vz)
   backroom input move <name> 100 100
   ```

   On an X11 guest, `input move <name> X Y` first, then `input click <name> X Y`: a click that also has to move the pointer is ignored by some toolkits (xcalc). Each prints what it sent (`--output toon`: `{"vm", "kind", "sent"}`). A key or character backroom cannot type, or a point outside the display, is an error and nothing is sent.

6. Check the result with commands, not just pixels:

   ```sh
   backroom --output toon exec <name> -- grep -q "ready" /tmp/app.log
   ```

   Read `exit_code` from the result. Do not rely on the shell exit code alone: `exec` exits with the guest command's code, so a guest `1` or `2` looks like a backroom error. A real backroom failure prints `{"error": {"code": ...}}` on stderr and has no `exit_code`.

7. Repeat 4 to 6 as needed. Save a clean state with `backroom snapshot create ready --stop` (see the `parallel-guests` guide).

8. Clean up, always (see the `teardown` guide):

   ```sh
   backroom down <name>
   ```

For a single one-off check, `backroom run -- <cmd>` creates a VM, runs one command and deletes the VM even on failure. It cannot drive a display afterwards, so use `up` for desktop work.

## Reading output and exit codes

| Result | Meaning |
| --- | --- |
| `exec` or `run` exit N | the guest command exited N |
| exit 130 | you or SIGTERM interrupted it; output so far is kept |
| exit 1 with `{"error": ...}` | backroom failed. `code` is `error`, `invalid_config`, `not_supported`, `not_found`, `exists`, `running`, `paused`, `saved` or `saved_stale` |
| exit 2 | the command is not implemented for this backend (for example `cp` on `vz`) |
| exit 1 with code `not_supported` | the backend cannot do it by design (`screenshot` or `input` on `firecracker`); pick a backend with a display |
| `doctor` exit 1 | no backend ready, or the definition cannot run here |

## Never take the host's focus

- Never open a console window or `vmconnect`. backroom guests have none.
- Use `input` and `screenshot`, not OS automation of the host.
- To check a backend leaves the host alone, record the host's frontmost window and pointer position, run your `screenshot` and `input` steps against the running guest, then record them again. If either changed, the backend took focus. Leave the mouse and windows alone while you do this. If you cannot read the host state, you could not tell, which is not a pass.

## Common failures

| Symptom | Fix |
| --- | --- |
| `image ... not_found` | `backroom image import` the bundle, or fix `image:` in the definition |
| `the guest agent did not answer in time` | the image does not run `backroom-agent`, or its kernel lacks virtio vsock. On a Linux guest the error ends with the guest console. `vz` always waits 5 minutes and ignores `BACKROOM_BOOT_TIMEOUT`; on the other drivers, raise the wait with `BACKROOM_BOOT_TIMEOUT=5m` |
| `exec` or `cp` fails with `guest agent did not answer in 1m0s, so the request was not sent` | the guest is restarting or its agent stopped. The request did not reach the guest, so run the command again once the guest is back. If it keeps failing on a running Hyper-V guest, restart the VM (`Stop-VM backroom-<name> -Force`, then `Start-VM backroom-<name>`): its COM1 stopped sending to the host |
| `exec` or `cp` fails with `lost the guest agent's answer` | the guest or its agent restarted or stopped while the command ran. The command can have run, so look in the guest before you run it again |
| `exec`, `input` or `cp` fails with code `paused` | the VM was paused: `backroom resume <name>` |
| `exec`, `input` or `cp` fails with code `saved` | the VM was saved to disk with `pause --save`: `backroom resume <name>` |
| `resume` or `up` fails with code `saved_stale` | the VM changed since it was saved; `backroom up --fresh <name>` discards the saved memory and boots from the disk |
| `pause --save`, `resume` or `up` on a Mac fails with `This Mac's screen must be unlocked` | macOS withholds the key to a saved VM while the screen is locked, so a retry fails too. Ask the person to unlock the screen, then run the command again. `backroom up --fresh <name>` works on a locked screen but discards the saved memory |
| screenshot is black | guest has not drawn yet, or has no virtio GPU driver; wait and retry. A Windows guest from an older image turns its display off after 5 idle minutes: press a key (`backroom input key <name> escape`), or run `powercfg /change monitor-timeout-ac 0` in the guest to keep it on |
| `input` does nothing | guest kernel needs USB HID (`xhci_pci`, `usbhid`). A `qemu` VM created before input existed needs `down` then `up` |
| `backroom-vzhost not found` on a Mac | run `make build` from the backroom repo and keep `backroom-vzhost` next to `backroom` |
