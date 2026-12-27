---
title: macOS (Apple Virtualization)
order: 1
---

# macOS guests (Apple Virtualization)

The macOS backend runs macOS guests on Apple silicon with Apple's Virtualization framework. A guest runs headless: no window, no Dock icon, and the host keeps its focus. `up`, `status`, `ls`, `exec`, `screenshot`, `input`, `pause`, `resume`, `snapshot`, `restore`, `branch` and `down` work against it. `cp` does not: it exits 2 with `not_implemented`. On a macOS guest, `screenshot` can write a solid black PNG (BACK-210); see [troubleshooting](#troubleshooting).

Linux guests use the same backend; see [Linux guests on a Mac](linux-on-macos.md).

## Requirements

- A Mac with Apple silicon, macOS 13 or newer, and about 60 GiB free (the base image is a sparse 64 GiB disk; each VM is a copy-on-write clone that costs space only as the guest writes).
- Xcode command line tools, only if you build from source (`make build`). An installed `backroom` needs none.
- Apple allows at most **two** macOS guests running at once per host. `up` fails with a clear error before starting a third; stop one with `backroom down <name>`.

## What gets built

`make build` on an Apple silicon Mac produces three signed binaries in `bin/`:

| Binary | Role |
| --- | --- |
| `backroom` | The CLI. Pure Go. |
| `backroom-vzhost` | One process per running guest. Needs the `com.apple.security.virtualization` entitlement, which `make build` applies with an ad-hoc signature. Keep it next to `backroom`, or set `BACKROOM_VZHOST`. |
| `backroom-agent` | Runs inside the guest and serves `exec` over a virtio socket. Installed once into the base image. |

## One-time setup: build a base image

All steps run on the Mac. The base image is built once and reused by every VM.

1. **Install macOS.** This downloads Apple's latest restore image (about 25 GB), verifies and caches it by SHA-256, and installs macOS headless. It takes a few minutes.

    ```sh
    backroom image pull macos:latest
    ```

    From a source build, run `bin/backroom` instead. Use `--source ~/Downloads/restore.ipsw` for a restore image you already have, and `--sha256 <hex>` to pin its digest. Apple publishes no SHA-256 for restore images, so without `--sha256` the digest is recorded on first download and checked on every later use.

2. **Create the account and install the agent.** How this goes depends on the macOS versions.

    | Mac | Guest image | Setup |
    | --- | --- | --- |
    | macOS 27 or newer | macOS 27 or newer | [Without clicks](#without-clicks-macos-27) |
    | macOS 26 or older | any | [By hand](#by-hand-macos-26-and-older) |
    | any | macOS 26 or older | [By hand](#by-hand-macos-26-and-older) |

    Run `scripts/vz/prepare-image.sh` from a clone of this repository at the release tag you installed, with `BACKROOM_BIN_DIR` set to the folder that holds the installed `backroom` (after a source build, leave it unset so the clone's `bin/` is used). Its first line says which way it runs, and why when that is by hand. Either way it ends by booting the image once, checking that the agent answers, and marking the image ready. Without clicks it also checks that the desktop starts.

### Without clicks (macOS 27)

```sh
BACKROOM_BIN_DIR="$(dirname "$(command -v backroom)")" scripts/vz/prepare-image.sh --accept-macos-license macos:latest
```

No window opens and nothing waits for you. The script starts the guest with Apple's guest provisioning, which creates the account, signs it in automatically and turns on Remote Login. It then installs `backroom-agent` over SSH and shuts the guest down.

- **The license is yours to accept.** Setup without clicks skips the screen where you would press Agree, so the script refuses to run until you pass `--accept-macos-license`. Read Apple's [software license agreements](https://www.apple.com/legal/sla/) first.
- **The account** is `backroom` with the full name `Backroom Guest`. Change them with `--user` and `--full-name`. Neither may be your own account's name. The password is generated, unless `BACKROOM_GUEST_PASSWORD` sets it. The script writes both to `guest-account`, a file only you can read, in the image folder (`~/Library/Application Support/backroom/vz/images/<name>/<tag>/`).
- **The login keychain stays in the image.** A VM made from it unlocks that keychain with the account's password, so anything saved in the image's keychain reaches every VM made from the image.
- **Remote Login stays on** in the image and in every VM made from it. The guest is on the Mac's NAT network, so other computers cannot reach it unless you forward port 22.
- **It works once per pulled image.** macOS creates the account only on the first start after the restore. If a run fails after the guest started, or you set the image up before, remove the image folder and pull it again. The cached restore image is reused.
- **An image pulled by an older backroom** does not record its macOS version, so it is set up by hand. Pull it again to set it up without clicks.
- **Right after a pull**, the virtual machine service that restored the image can hold its auxiliary storage for a moment. The first start waits up to a minute for it, then stops and names the file that is still locked.

### By hand (macOS 26 and older)

```sh
BACKROOM_BIN_DIR="$(dirname "$(command -v backroom)")" scripts/vz/prepare-image.sh macos:latest
```

A window opens with the guest. Click through Setup Assistant, create a user (the examples use `admin` with password `admin`; pick your own for anything shared), and skip the Apple Account and other optional steps. Then open Terminal in the guest and run:

```sh
sudo "/Volumes/My Shared Files/agent/guest-install.sh"
```

That first waits until your first login has finished and your login keychain is written, and leaves that keychain in the image. It then installs `backroom-agent` as a system LaunchDaemon, so it starts at every boot before anyone logs in, and turns off sleep. A VM made from the image unlocks it with your account's password, so anything saved in it reaches every VM made from the image: save nothing there that not all of them should have. If the wait fails, nothing is installed. The image is marked ready only when `guest-install.sh` finished during this setup: log in, then run it again. Shut the guest down from the Apple menu, then press Return in the terminal running the script.

Optional: turn on automatic login in System Settings so screenshots show a desktop instead of the login window.

`--by-hand` runs this on macOS 27 too, for example to change what is baked into an image that was already set up. Run `guest-install.sh` again before you shut down, or the image is not marked ready: it waits until the login keychain is written, and only then updates the agent to the one you built. Anything you save in that keychain reaches every VM made from the image afterwards.

You only repeat this to update the guest's macOS or to change what is baked in.

## Build on a Mac

These are the steps of the [macOS getting-started guide](../getting-started/macos.md), in the clone its step 1 makes.

Two commands make a macOS base image. The first downloads Apple's latest restore image, about 25 GB, verifies it and installs macOS headless into a local image. It takes a few minutes after the download. Run it from the clone, so the `backroom` it uses matches the helpers you built in step 1 of the guide:

```sh
cd ~/backroom-src
bin/backroom image pull macos:latest
```

Apple publishes no SHA-256 for restore images, so the digest is recorded on the first download and checked on later uses. To use a restore image you already have, add `--source ~/Downloads/restore.ipsw`, and `--sha256 <hex>` to pin its digest.

The second command finishes the image. With macOS 27 on your Mac and in the image, it needs no window and no click:

```sh
scripts/vz/prepare-image.sh --accept-macos-license macos:latest
```

`--accept-macos-license` says that you accept Apple's macOS license for this guest. Read Apple's [software license agreements](https://www.apple.com/legal/sla/) first. It prints `image macos:latest is ready` when it is done. See [Without clicks](#without-clicks-macos-27) for the account it creates.

On macOS 26 and older, run `scripts/vz/prepare-image.sh macos:latest` and set the guest up [by hand](#by-hand-macos-26-and-older) in the window that opens.

A macOS guest on the default `vz` backend needs the image to be ready. The base image is a sparse 64 GiB disk, and each VM is a copy-on-write clone that costs space only as the guest writes.

Then go back to [step 4 of the macOS guide](../getting-started/macos.md#4-define-a-guest-once-per-project).

## Use it

```yaml
version: 1
name: ci-1
image: {name: macos, tag: latest}
resources: {cpus: 4, memory: 8GiB, disk: 64GiB}
mounts:
  - source: .
    target: /work
    readonly: true
```

```sh
backroom up                              # clone the base image, boot headless, wait for the agent
backroom exec ci-1 -- sw_vers            # run a command; its exit code is backroom's
backroom screenshot ci-1 --file s.png    # PNG of the guest display
backroom ls
backroom down ci-1                       # shut down and delete
```

Notes:

- `mounts` appear in the guest under `/Volumes/My Shared Files/<directory name>`. `target` is not used on macOS.
- `disk` larger than the base image grows the virtual disk; grow the guest's APFS container yourself (`diskutil apfs resizeContainer`) if you need the space.
- `down`, `--stop` and every other stop shut the guest down cleanly, in about 7 seconds. backroom has the guest agent run `halt` in the guest, which does the same shutdown as `shutdown -h now`. macOS ends the programs in the guest without asking, so changes in an unsaved document are lost. If the guest still runs after 60 seconds, or after the `stop_timeout` that `down` reads from the definition, backroom cuts its power. That also happens to a guest whose agent does not run. backroom then has only Apple's shutdown request, and macOS answers it with a question on the desktop and ignores it at the login window.
- `network.mode: none` removes the guest network device; `nat` is the default.
- `provision`, `ports` and `mode: copy` mounts work, as in [the other backends](index.md#linux-qemukvm). Provision steps and copies go through the guest agent, so the image must have it (`scripts/vz/guest-install.sh`); without it `up` is refused when the config uses either. The agent runs as root, and `sh`, `bash` and `powershell` (`pwsh`, which macOS does not ship) are the shells; `cmd` is refused. A copy lands as root-owned files, and `owner` on a mount is refused at `up` with `not_supported`: run `chown` in a provision step instead. `$VAR` in a mount `source` expands from the host environment.
- `ports` listen on `127.0.0.1` of the host, TCP and UDP, and relay to the guest's address on the NAT network, which backroom finds in the macOS DHCP leases (`/var/db/dhcpd_leases`) by the MAC address it gave the VM. A host port that is taken fails `up`. A connection made before the guest has an address is closed. The forwards live as long as the VM runs.
- `resources.cpus` and `resources.memory` must meet the minimums of the restore image; `up` fails with an error naming the key to raise. The default memory is usually too small, so set `resources.memory`.
- Unix sockets in the VM directory limit the path length to 104 bytes. A long VM name or `BACKROOM_HOME` makes `up` fail; use shorter ones.
- Guests have a NAT network unless `network.mode` is `none`. Nothing is reachable from outside the host.
- State lives under `$BACKROOM_HOME/vz` (default `~/Library/Application Support/backroom/vz`): `ipsw/` (restore image cache), `images/<name>/<tag>/` and `vms/<name>/`. Each VM directory has a `host.log`.

## Verify on this Mac

```sh
make build
scripts/vz/verify-local.sh          # needs the base image from the steps above
make test-vz-integration            # the same flow as a Go test, plus a save and a resume
```

`verify-local.sh` runs `up`, `status`, `ls`, `exec`, `screenshot`, the [host focus check](index.md#host-focus), the two-guest limit (a refused `up` leaves no VM behind) and `down`, and prints PASS or FAIL for each. The focus check compares the Mac's front app and pointer before and after it sends keys and clicks to the first guest. Leave the mouse and windows alone until its line appears. It needs no macOS permission. If macOS does not say which app is in front, the check prints FAIL and the reason.

## Troubleshooting

- `backroom-vzhost not found`: run `make build`, and keep the binary next to `backroom`.
- `The process doesn't have the com.apple.security.virtualization entitlement`: the helper lost its signature. Run `make build-vz`.
- `guest agent did not answer`: the image has no agent. Repeat step 2. For an image that was already started, add `--by-hand` and do the agent install in the guest, or pull the image again.
- `gave up waiting for Remote Login` or `the guest's network address`: macOS did not create the account, which happens when the image was started before. Remove the image folder and pull it again. A firewall or VPN that blocks the NAT network does the same.
- `No route to host` while waiting for Remote Login: macOS's Local Network privacy can block the app that runs the script. Run the script from Terminal or over SSH, which [Apple exempts](https://developer.apple.com/documentation/technotes/tn3179-understanding-local-network-privacy), or allow the app under System Settings > Privacy & Security > Local Network. Then remove the image folder and pull it again.
- A forwarded port connects and then closes, with no error in `host.log`: the same privacy setting blocks the app that ran `backroom up`, so backroom cannot reach the guest. Remove the VM with `backroom down`, then run `up` from Terminal or over SSH, or allow the app as above.
- A new VM shows no desktop and Finder never starts: a VM waiting at the login window looks the same from outside, so check the cause first. `backroom exec <name> -- log show --last boot --predicate 'process == "loginwindow" AND eventMessage CONTAINS "corrupted"'` shows a `Keychain corrupted` line when a shutdown during a VM's first login left the login keychain file damaged, and macOS then waits at a prompt about that keychain. With that line or that prompt, restart the VM once, with `backroom exec <name> -- shutdown -h now`, then `backroom up <name>` once `backroom ls` shows it `stopped`. macOS keeps the damaged file as `login_renamed_N.keychain-db` and makes a new one. What was saved in the damaged file is lost to that VM. If every new VM from the image has the same fault, the image's own file is damaged: remove the image folder, pull it again and repeat step 2.
- A black screenshot means that the guest's screen is black: the guest is still booting, or its display went to sleep. Send a key or move the pointer with `backroom input`, then take the screenshot again. backroom 1.3.1 and older write a black file for every macOS guest, so use a newer build.
- `the guest has not drawn a frame yet`: `screenshot` waited 10 seconds and the guest sent no picture. No file is written. Wait for the guest to boot, then try again.
- `aux.img is still locked after 15s`: something else is using the VM's files, such as a guest that has not ended. Apple's virtual machine service holds this file for a moment after a VM is saved or its host process ends, so every start waits for it first. The VM and its saved state are unchanged. Run `lsof` on the file that the error names to find what holds it, then run the command again. backroom 1.3.1 and older do not wait. There, `resume` right after `pause --save` can fail with `Failed to lock auxiliary storage`, and a second `resume` works.
- `This Mac's screen must be unlocked`: macOS withholds the key to a saved VM while the screen is locked, so `pause --save` and `resume` fail. Unlock the screen, then run the command again. See [A locked Mac](pause-to-disk.md#a-locked-mac).
- `host.log` in the VM directory holds the host process output.
