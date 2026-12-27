---
title: Linux guests on a Mac
order: 2
---

# Linux guests on a Mac (Apple Virtualization)

The `vz` backend runs arm64 Linux guests on an Apple silicon Mac as well as macOS guests. A Linux guest runs headless: no window, no Dock icon, and the host keeps its focus. `up`, `status`, `ls`, `exec`, `screenshot`, `input`, `pause`, `resume`, `snapshot`, `restore`, `branch` and `down` work against it, the same as for a [macOS guest](macos.md). `cp` does not: it exits 2 with `not_implemented`.

It needs no macOS restore image and no one-time setup by hand. The base image is an ordinary [image bundle](../images/index.md) that you import once.

## Requirements

- A Mac with Apple silicon and macOS 13 or newer.
- `make build` has been run, so `bin/backroom`, `bin/backroom-vzhost` and `bin/backroom-agent` exist. See [macOS guests](macos.md#what-gets-built).
- An arm64 Linux image bundle. To build the minimal one this repository ships you also need `curl`, `ar`, `xz`, `cpio` and Go.
- Unlike macOS guests, Linux guests are not limited to two at a time. Apple's limit applies to macOS guests only.

## Build and import a minimal image

```sh
make linux-arm64-image                                   # writes bin/linux-arm64-image.tar.gz
bin/backroom image import bin/linux-arm64-image.tar.gz linux:arm64
```

`make linux-arm64-image` downloads the current Debian arm64 kernel and busybox, checks each against the SHA-256 in Debian's package index, and packs them with `backroom-agent` into a bundle. The guest boots the kernel and an initramfs directly: it loads the virtio modules, configures the network, starts a shell on the display and runs the agent. It has no persistent disk, so snapshot, restore and branch run but keep no guest state; for that and for a desktop, build the [disk-backed image](../images/linux-arm64-disk.md) instead. It prints the archive's `sha256:` digest.

## Build on a Mac

These are the steps of the [macOS getting-started guide](../getting-started/macos.md), in the clone its step 1 makes.

```sh
cd ~/backroom-src
make linux-arm64-image
```

`make linux-arm64-image` downloads the Debian packages, checks each against the SHA-256 in Debian's package index, and writes `bin/linux-arm64-image.tar.gz`. It prints the archive's digest, a line that starts with `sha256:`. Import the bundle:

```sh
backroom image import bin/linux-arm64-image.tar.gz linux:arm64
backroom image ls
```

The image has no persistent disk. For a disk-backed Linux image with a desktop, see [Disk-backed arm64 Linux](../images/linux-arm64-disk.md).

Then go back to [step 4 of the macOS guide](../getting-started/macos.md#4-define-a-guest-once-per-project).

## Use it

```yaml
version: 1
name: lx1
image: {name: linux, tag: arm64}
resources: {cpus: 2, memory: 1GiB, disk: 4GiB}
```

```sh
bin/backroom up                               # boot headless, wait for the agent
bin/backroom exec lx1 -- uname -sm            # Linux aarch64; the guest's exit code is backroom's
bin/backroom screenshot lx1 --file s.png      # PNG of the guest console
bin/backroom ls
bin/backroom down lx1
```

No `backend:` is needed: `vz` is the default on macOS, and it treats an image from the bundle store as a Linux guest. An image that is in the macOS image store (`backroom image pull`) is a macOS guest.

## Bring your own image

A bundle is a tar or tar.gz with a `manifest.json` and flat files. For `vz` it must say `"arch": "arm64"` and, if it sets `os`, `"os": "linux"`. Two boot styles work:

- **Direct kernel boot.** The manifest names a `kernel`, optionally an `initrd` and a `cmdline`. The kernel must be an uncompressed arm64 `Image` (Apple's boot loader does not take a gzip one). Add `console=hvc0` to the command line to log the kernel to the guest console file.
- **UEFI boot.** The manifest names only a `disk`. The guest boots it through UEFI, like a normal VM. backroom creates the UEFI variable store per VM, so a `uefi_vars` file in the bundle is ignored.

```json
{ "schema": 1, "arch": "arm64", "os": "linux", "disk": "root.img", "disk_format": "raw" }
```

- The disk must be `raw`. Convert a qcow2 with `qemu-img convert -O raw disk.qcow2 root.img`. Each VM gets a copy-on-write clone (APFS) of it. A larger `resources.disk` grows the clone; grow the guest's filesystem yourself.
- Every image must run the backroom agent on virtio socket port 1024: `backroom-agent -vsock-port 1024`. Build it with `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o backroom-agent ./cmd/backroom-agent` and start it from your init system. The guest kernel needs virtio vsock (`vsock`, `virtio_vsock`), built in or as modules loaded before the agent starts. Without the agent `up` fails after a timeout and shows the end of the guest console.
- For a screenshot the guest needs a virtio GPU driver (`virtio_gpu`) and a framebuffer console, or a display server. For keyboard input it needs USB HID (`xhci_pci`, `usbhid`).
- `mounts` in the definition are shared with virtio-fs under the tag `backroom`: run `mount -t virtiofs backroom /mnt` in the guest and each host directory appears as a subdirectory named after it. `target` is not used.

## Run the same image on QEMU

The image also runs on the `qemu` backend (`backend: qemu`), which on Apple silicon uses `hvf`. Install QEMU with `brew install qemu` first. The image's `/init` sees `backroom.agent=virtio-serial` on the kernel command line, which the QEMU driver adds, and starts the agent on the virtio-serial port instead of vsock. Unlike `vz`, QEMU mounts `mounts` (virtio-9p) at each `target` and has `cp`. `make e2e-arm64` runs the whole flow. See [Backends](index.md#linux-qemukvm).

## What it uses

A virtio block device for the disk, virtio network with NAT (omitted for `network.mode: none`), virtio GPU, USB keyboard and pointer, virtio entropy, virtio socket and a virtio console that backroom logs to `console.log` in the VM directory. The guest agent speaks to the host over the virtio socket; the host proxies it to `agent.sock`, so `exec` needs no guest network.

## Shutdown

`down` asks the guest to shut down, and powers it off after 5 seconds if it has not. The minimal image does not handle the request, so `down` takes about 5 seconds for it. VMs are ephemeral: the guest does not get to flush unless its init handles the power button.

## Snapshots and branches

`snapshot`, `restore` and `branch` work: the disk, UEFI variables and macOS auxiliary storage are APFS clones. See [Snapshots and branches](../concepts/snapshots-and-branches.md).

## Limits

`network.mode: none` works on `vz` (no network device). `provision`, `ports` and `mode: copy` mounts work on `vz` the same way as for [macOS guests](macos.md): steps and copies go through the guest agent on the first boot, `owner` on a mount is refused, and ports are forwarded from `127.0.0.1` to the guest's NAT address. A `mode: share` mount is attached as a virtio-fs device under the tag `backroom` and not mounted at `target` for you. Rosetta, audio and bridged networking are not set up. The guest display is 1280 by 800 by default; `display.width` and `display.height` set another size.

## Verify on this Mac

```sh
make build
scripts/vz/verify-linux.sh               # builds the image if needed; prints PASS or FAIL per step
make test-vz-linux-integration           # the same flow as a Go test, in a private state directory
```

`verify-linux.sh` runs `up`, `status`, `ls`, `exec` (output, exit code, stderr), `screenshot`, the [host focus check](index.md#host-focus), three guests at once, and `down`. The focus check compares the Mac's front app and pointer before and after it sends keys and clicks to the first guest. Leave the mouse and windows alone until its line appears. It needs no macOS permission. If macOS does not say which app is in front, the check prints FAIL and the reason.

## Troubleshooting

- `the guest agent did not answer in time`: the image does not run `backroom-agent -vsock-port 1024`, or its kernel lacks virtio vsock. The error ends with the guest console; `console.log` in the VM directory has all of it.
- A screenshot shows only the guest's own output, and is black until the guest draws something. A guest with no virtio GPU driver always shows black.
- `This Mac's screen must be unlocked`: macOS withholds the key to a saved VM while the screen is locked, so `pause --save` and `resume` fail. Unlock the screen, then run the command again. See [A locked Mac](pause-to-disk.md#a-locked-mac).
- `backroom-vzhost not found`, signing errors, and a forwarded port that connects and then closes: see [macOS guests](macos.md#troubleshooting).
- State lives under `$BACKROOM_HOME/vz` (default `~/Library/Application Support/backroom/vz`); a Linux VM's directory has `host.log` and `console.log`.
