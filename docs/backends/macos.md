---
title: macOS (Apple Virtualization)
order: 1
---

# macOS guests (Apple Virtualization)

The macOS backend runs macOS guests on Apple silicon with Apple's Virtualization framework. A guest runs headless: no window, no Dock icon, and the host keeps its focus. `up`, `status`, `ls`, `exec`, `screenshot`, `input`, `pause`, `resume`, `snapshot`, `restore`, `branch` and `down` work against it. `cp` does not: it exits 2 with `not_implemented`.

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

2. **Finish Setup Assistant and install the agent.** This step needs you, because Apple requires a person to accept the macOS license and create the first account.

    Run it from a clone of this repository at the release tag you installed, with `BACKROOM_BIN_DIR` set to the folder that holds the installed `backroom` (after a source build, leave it unset so the clone's `bin/` is used):

    ```sh
    BACKROOM_BIN_DIR="$(dirname "$(command -v backroom)")" scripts/vz/prepare-image.sh macos:latest
    ```

    A window opens with the guest. Click through Setup Assistant, create a user (the examples use `admin` with password `admin`; pick your own for anything shared), and skip the Apple Account and other optional steps. Then open Terminal in the guest and run:

    ```sh
    sudo "/Volumes/My Shared Files/agent/guest-install.sh"
    ```

    That installs `backroom-agent` as a system LaunchDaemon, so it starts at every boot before anyone logs in, and turns off sleep. Shut the guest down from the Apple menu, then press Return in the terminal running the script. The script boots the image headless once, checks that the agent answers, and marks the image ready.

    Optional: turn on automatic login in System Settings so screenshots show a desktop instead of the login window.

You only repeat this to update the guest's macOS or to change what is baked in.

## Build on a Mac

These are the steps of the [macOS getting-started guide](../getting-started/macos.md), in the clone its step 1 makes.

Two commands make a macOS base image. The first downloads Apple's latest restore image, about 25 GB, verifies it and installs macOS headless into a local image. It takes a few minutes after the download. Run it from the clone, so the `backroom` it uses matches the helpers you built in step 1 of the guide:

```sh
cd ~/backroom-src
bin/backroom image pull macos:latest
```

Apple publishes no SHA-256 for restore images, so the digest is recorded on the first download and checked on later uses. To use a restore image you already have, add `--source ~/Downloads/restore.ipsw`, and `--sha256 <hex>` to pin its digest.

The second command finishes the image. It is the by-hand setup, because Apple requires a person to accept the macOS license and create the first account:

```sh
scripts/vz/prepare-image.sh macos:latest
```

A window opens with the guest. Do the following in it:

1. Click through Setup Assistant. Create a user with a password you choose. Skip the Apple Account and the other optional steps.
2. Open Terminal in the guest and run:

   ```sh
   sudo "/Volumes/My Shared Files/agent/guest-install.sh"
   ```

   This installs `backroom-agent` as a system LaunchDaemon, so it starts at every boot before anyone logs in, and turns off sleep.
3. Shut the guest down from the Apple menu.

Then press Return in the terminal that runs the script. The script boots the image once, checks that the agent answers, and marks the image ready. It prints `image macos:latest is ready` when it has done so.

Optional: turn on automatic login in System Settings, so screenshots show a desktop instead of the login window.

Two notes on this step:

- The Setup Assistant clicks are the by-hand setup. It stays the way to make an image for macOS 26 and older. A no-click path for macOS 27 is planned but is not in this release, so expect the clicks on every macOS version today.
- A macOS guest on the default `vz` backend needs the image to be ready. The base image is a sparse 64 GiB disk, and each VM is a copy-on-write clone that costs space only as the guest writes.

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
make test-vz-integration            # the same flow as a Go test
```

`verify-local.sh` runs `up`, `status`, `ls`, `exec`, `screenshot`, the two-guest limit (a refused `up` leaves no VM behind) and `down`, and prints PASS or FAIL for each.

## Troubleshooting

- `backroom-vzhost not found`: run `make build`, and keep the binary next to `backroom`.
- `The process doesn't have the com.apple.security.virtualization entitlement`: the helper lost its signature. Run `make build-vz`.
- `guest agent did not answer`: the image has no agent. Repeat step 2.
- A black screenshot means the guest is still booting or its display went to sleep. Try again in a few seconds.
- `This Mac's screen must be unlocked`: macOS withholds the key to a saved VM while the screen is locked, so `pause --save` and `resume` fail. Unlock the screen, then run the command again. See [A locked Mac](pause-to-disk.md#a-locked-mac).
- `host.log` in the VM directory holds the host process output.
