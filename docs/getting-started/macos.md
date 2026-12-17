---
title: macOS
order: 2
---

# Getting started on an Apple silicon Mac

This guide takes you from a new Apple silicon Mac to running guests, and back to a clean machine. It covers the macOS and Linux guests that the Apple Virtualization backend (`vz`) runs, and the Windows 11 ARM guest that the QEMU backend runs. Intel Macs are not covered.

> **Steps nobody has followed on a new Mac yet.** Steps 5 to 8 have not been followed on any Mac. Steps 1 to 4 have not yet been followed on a new Mac either: they are being checked on a GitHub-hosted Apple silicon Mac, which is not a new Mac. GitHub's hosted Macs cannot start a guest, so the guest steps need a person on a real Mac. If a step fails for you, the [troubleshooting](#troubleshooting) section and the [macOS backend page](../backends/macos.md) describe what backroom expects.

You need:

- An Apple silicon Mac on macOS 13 or newer, with about 100 GB free for the macOS guest and the Windows guest (see [step 8](#8-snapshot-stop-and-clean-up) for the sizes).
- The Xcode command line tools, for `make` and the Apple signing tools. Install them with `xcode-select --install` if `make` is missing.
- [Homebrew](https://brew.sh), for step 1.

This guide was written against release 1.2.1. Step 1 tells you which release Homebrew installed. Steps 3 and 5 need a clone of the repository at the tag for that same release, so the helpers you build match the installed `backroom`.

## 1. Install with Homebrew

This is the only place this guide installs backroom. Run these three commands once:

```sh
brew tap andrew-codes/tap
brew trust andrew-codes/tap
brew install backroom
```

`brew trust` lets Homebrew load formulas from the third-party tap. Newer Homebrew asks for it once per tap.

The formula installs `backroom`, `backroom-vzhost` and `backroom-agent`. Check which release you got:

```sh
backroom version
```

If it names 1.2.1, use the `v1.2.1` tag in step 3. If it names a later release, use that release's tag (`v` and its version number) instead, so the clone matches the installed binary.

## 2. Check the host with `backroom doctor`

```sh
backroom doctor
```

`doctor` only reads the Mac and changes nothing. Look for these lines:

- `vz` is ready. This is the default backend on a Mac. If it is not ready, the line gives the fix, usually `make build` in the clone, which signs `backroom-vzhost` with the virtualization entitlement.
- `qemu` is not ready yet. It needs `qemu-system-aarch64`, which step 6 installs for the Windows guest. Leave it for now.
- `utm` is optional. You can ignore it.

## 3. Build the arm64 Linux image

A Linux guest runs on `vz` from an image bundle. The bundle is built from Debian's arm64 kernel and busybox, with the backroom guest agent, so it needs the source. Clone the repository at the tag from step 1 into `~/backroom-src` and build there:

```sh
export BACKROOM_HOME="$HOME/backroom-lab"
mkdir -p ~/backroom-guests
git clone --branch v1.2.1 https://github.com/andrew-codes/backroom.git ~/backroom-src
cd ~/backroom-src
brew install go xz
make build
make linux-arm64-image
```

`make linux-arm64-image` downloads the Debian packages, checks each against the SHA-256 in Debian's package index, and writes `bin/linux-arm64-image.tar.gz`. It prints the archive's digest, a line that starts with `sha256:`. Import the bundle:

```sh
backroom image import bin/linux-arm64-image.tar.gz linux:arm64
backroom image ls
```

The image has no persistent disk. For a disk-backed Linux image with a desktop, see [Disk-backed arm64 Linux](../images/linux-arm64-disk.md).

The steps below keep the images and guests under `~/backroom-lab` (the `BACKROOM_HOME` exported above), and the definition files in `~/backroom-guests`, so that step 8 can remove all of it at once. Run the `export` in every shell you use for this guide. A new shell without it uses the default state folder.

## 4. Write the Linux definition

Save this as `~/backroom-guests/backroom.yaml`. It names the image and the resources. It does not contain the image (see [config versus image](../concepts/config-versus-image.md)):

```yaml
version: 1
name: lx1
image: {name: linux, tag: arm64}
resources: {cpus: 2, memory: 1GiB, disk: 4GiB}
```

Check that it parses and names an image:

```sh
cd ~/backroom-guests
backroom config validate backroom.yaml
```

Each guest has its own file. The macOS and Windows definitions in steps 7 and 8 are `macos.yaml` and `windows.yaml` in the same folder. Start a guest with its file, using `-c`, the first time:

```sh
backroom -c backroom.yaml up
```

After the first `up`, a guest is started by its name, such as `backroom up lx1`. A bare `backroom up` reads `backroom.yaml` in the current folder.

## 5. Build the macOS image

Two commands make a macOS base image. The first downloads Apple's latest restore image, about 25 GB, verifies it and installs macOS headless into a local image. It takes a few minutes after the download. Run it from the clone, so the `backroom` it uses matches the helpers you built in step 3:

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

- The Setup Assistant clicks are the by-hand setup. It stays the way to make an image for macOS 26 and older. A no-click path for macOS 27 is planned in BACK-34 and is not in this release, so expect the clicks on every macOS version today.
- A macOS guest on the default `vz` backend needs the image to be ready. The base image is a sparse 64 GiB disk, and each VM is a copy-on-write clone that costs space only as the guest writes.

## 6. Build the Windows 11 ARM image

Windows runs on QEMU with the Hypervisor framework (`hvf`), not on `vz`, because Apple's framework cannot run Windows. backroom does not ship or download Windows. You need a Windows 11 ARM64 ISO that you are licensed to use, and the virtio-win ISO for its ARM64 drivers.

Install the host tools. `swtpm` is installed because the build script checks for it; a Mac guest runs without a TPM (see [Windows 11 ARM64 on a Mac](../images/windows-arm64.md#no-tpm-on-a-mac)):

```sh
brew install qemu swtpm
brew tap hashicorp/tap && brew install hashicorp/tap/packer
```

Get the two ISOs. Download the Windows 11 ARM64 ISO from Microsoft's Windows 11 download page, choosing the ARM64 edition, and the virtio-win ISO from the [Fedora virtio-win page](https://fedoraproject.org/wiki/Windows_Virtio_Drivers). Keep them in `~/isos`.

Check the tools, then build from the clone. The build runs unattended. Packer waits up to 90 minutes for Windows to answer over WinRM before it gives up, so expect a long run. Compare the ISO's hash with the checksum Microsoft or Fedora publishes for it before you trust the download; the line below takes the hash of the file you have, which Packer then checks the ISO against:

```sh
cd ~/backroom-src
sh images/windows-arm64/build.sh --check
make agent-windows-arm64
export PKR_VAR_windows_iso_path="$HOME/isos/Win11_ARM64.iso"
export PKR_VAR_windows_iso_checksum="sha256:$(shasum -a 256 "$HOME/isos/Win11_ARM64.iso" | awk '{print $1}')"
export PKR_VAR_virtio_iso_path="$HOME/isos/virtio-win.iso"
export PKR_VAR_agent_binary="$PWD/bin/backroom-agent.exe"
export PKR_VAR_windows_image_name="Windows 11 Pro"
export PKR_VAR_build_password="$(openssl rand -base64 24)"
sh images/windows-arm64/build.sh
```

`build.sh --check` only verifies that `qemu-system-aarch64`, `qemu-img`, `swtpm` and `packer` are on `PATH`, and prints the install command for any that is missing.

The finished disk is written to **`images/windows-arm64/packer/output/windows-arm64/windows-arm64.qcow2`**, inside your clone. The path is relative to the repository root, not to the `output` folder the script uses internally.

Wrap the disk into a bundle and import it. The bundle's digest is the hash of the bundle file itself, which the command computes for you:

```sh
sh images/windows-arm64/make-bundle.sh "$PWD/images/windows-arm64/packer/output/windows-arm64/windows-arm64.qcow2" "$HOME/backroom-guests/win11-arm64.tar.gz"
backroom image import "$HOME/backroom-guests/win11-arm64.tar.gz" win11-arm64:1 --digest "sha256:$(shasum -a 256 "$HOME/backroom-guests/win11-arm64.tar.gz" | awk '{print $1}')"
```

If the build stops, the [Windows ARM64 page](../images/windows-arm64.md) has the diagnostics: a build that waits for WinRM, a shutdown that fails with 401, and a boot that stops at the UEFI shell.

Each Windows guest needs its own Windows licence. backroom does not supply one, and the build installs a generic key that installs Windows but does not activate it.

Once `qemu-system-aarch64` is installed, `backroom doctor` reports `qemu` as ready.

## 7. Start guests and use them

Run these from `~/backroom-guests`. A guest runs headless: it never takes focus or moves the pointer on your Mac.

### A macOS guest

Save this as `~/backroom-guests/macos.yaml`:

```yaml
version: 1
name: ci-1
image: {name: macos, tag: latest}
resources: {cpus: 4, memory: 8GiB, disk: 64GiB}
mounts:
  - source: ./guest-sample
    target: /work
    readonly: true
```

Create the folder the mount shares, with one small file in it, so the share has something to show:

```sh
mkdir -p ~/backroom-guests/guest-sample && echo hello > ~/backroom-guests/guest-sample/hello.txt
```

```sh
backroom -c macos.yaml up                    # first start: clone the base image, boot headless, wait for the agent
backroom exec ci-1 -- sw_vers                # run a command; its exit code is backroom's
backroom exec ci-1 -- ls "/Volumes/My Shared Files/guest-sample"
backroom screenshot ci-1 --file s.png        # PNG of the guest display
backroom input type ci-1 "ls -l"$'\n'        # keyboard input, one key press per character
backroom input click ci-1 640 360            # move the pointer, then click
backroom ls
```

Notes on what each part does on `vz`:

- **Shares.** A `mounts` entry appears in the guest under `/Volumes/My Shared Files/<directory name>`, read-only here. The `target` is not used on macOS.
- **Copies.** `vz` has no `backroom cp`. A copy mount, `mode: copy`, copies the host folder into the guest once, on the first boot. It does not sync changes after that, in either direction. To move files later, use a Linux or Windows guest on the `qemu` backend, which has `cp`. The macOS guest in this guide runs only on `vz`.
- **Ports.** `ports` listen on `127.0.0.1` of your Mac and forward to the guest. They last as long as the VM runs.
- **Disk.** A `disk` larger than the base image grows the virtual disk. Grow the guest's APFS container yourself with `diskutil apfs resizeContainer` if you need the space.

The two-guest limit: Apple allows at most two macOS guests at once. A third `up` fails with a clear error. Stop one with `backroom down <name>`. Linux guests are not limited this way.

### A Linux guest

```sh
backroom exec lx1 -- uname -sm               # Linux aarch64
backroom screenshot lx1 --file lx.png
```

### A Windows guest

Save this as `~/backroom-guests/windows.yaml`:

```yaml
version: 1
name: win1
backend: qemu
image: {name: win11-arm64, tag: "1"}
resources: {cpus: 4, memory: 8GiB, disk: 64GiB}
mounts:
  - source: ./guest-sample
    target: 'C:\sample'
    mode: copy
```

```sh
backroom -c windows.yaml up
backroom exec win1 -- powershell -Command "Get-ComputerInfo OsName"
backroom exec win1 -- powershell -Command "Get-Content C:\sample\hello.txt"
backroom screenshot win1 --file win.png
```

On a Windows guest, mounts are copies only, with a drive path as `target`, copied once on the first boot. `cp` is listed as working on `qemu`. Whether `backroom input` reaches a Windows guest is not verified; see [Known limits](#known-limits).

## 8. Snapshot, stop and clean up

A snapshot needs the guest stopped. `--stop` stops it first, and it stays stopped afterwards:

```sh
backroom snapshot create before-tests ci-1 --stop   # powers ci-1 off; it is not deleted
backroom snapshot ls ci-1
backroom restore before-tests ci-1                  # return the disk to the snapshot; ci-1 stays stopped
backroom up ci-1                                    # start it again
```

`restore` takes the same `--stop` if the guest is running.

`branch` makes a new VM from a copy-on-write copy of another. Do not branch a guest that forwards ports. On `vz` a branch is meant to start with no port forwards of its own, and BACK-65 tracks that it does not yet do so. Branch guests without `ports` until that is fixed.

Stop each guest when you are done. `down` shuts it down and deletes it:

```sh
backroom down ci-1
backroom down win1
backroom down lx1
backroom ls                                         # should list nothing
```

To see where the space went, look at the state folder. With the `BACKROOM_HOME` from step 3 it is `~/backroom-lab`; without it, it is `~/Library/Application Support/backroom`:

```sh
du -sh "$BACKROOM_HOME"/vz/* "$BACKROOM_HOME"/images 2>/dev/null
du -sh ~/backroom-guests/*.tar.gz 2>/dev/null
```

What takes the space:

| What | Where | Size |
| --- | --- | --- |
| macOS restore image download | `vz/ipsw/` | about 25 GB, kept as a cache |
| macOS base image | `vz/images/macos/latest/` | a sparse disk of up to 64 GiB; the space used is what macOS writes |
| Each macOS guest | `vz/vms/<name>/` | a copy-on-write clone; it grows only as the guest writes |
| Windows 11 ARM image | `images/` (the imported bundle) and the bundle file in `~/backroom-guests` | the size of the disk the build wrote |
| Windows build output | `images/windows-arm64/packer/output/` in the clone | the disk plus the build's working files |
| Linux image | `images/` (the imported bundle) and `bin/linux-arm64-image.tar.gz` in the clone | small; check it with `du` |

The sizes above are what the tool writes; `du` shows the real figures on your Mac.

### Clean up everything this guide made

Stop and delete every guest first (`backroom ls`, then `backroom down` for each). Then:

- **Guests and the macOS image, with the `BACKROOM_HOME` from step 3.** If you used that folder for everything, deleting it removes every image, guest and snapshot the guide made, and nothing else:

  ```sh
  rm -rf ~/backroom-lab
  ```

- **Imported bundles without that folder.** backroom has no `image rm` command yet. `backroom image ls` lists the imported bundles and tags. To remove one, delete its tag pointer, `images/refs/<name>/<tag>`, and the bundle folder, `images/blobs/<digest hex>`, under the state folder. Do this only when no other tag uses the same digest.
- **The macOS restore image and base image** are under `vz/ipsw/` and `vz/images/macos/`. The restore image cache is safe to delete: `backroom image pull` downloads it again.
- **Build artifacts in the clone.** `bin/`, `images/windows-arm64/packer/output/`, and the clone itself, once you no longer need it.
- **Files you downloaded.** The two ISOs in `~/isos` and the bundles in `~/backroom-guests`. Delete them only if nothing else uses them.
- **Homebrew.** `brew uninstall backroom` and `brew untap andrew-codes/tap` remove backroom itself, and `brew uninstall qemu swtpm` and `brew uninstall hashicorp/tap/packer` remove the Windows build tools.

## Troubleshooting

- **`backroom-vzhost not found`.** Run `make build` in the clone and keep the binary next to `backroom`, or set `BACKROOM_VZHOST`.
- **`The process doesn't have the com.apple.security.virtualization entitlement`.** The helper lost its signature. Run `make build-vz` in the clone.
- **`guest agent did not answer`.** The image has no agent. For macOS, run step 5's `prepare-image.sh` again and do the agent install in the guest.
- **`not_found` on `up`.** The image was never imported under the name the file uses. Check `backroom image ls`.
- **A black screenshot.** The guest is still booting, or its display went to sleep. Send a key or move the pointer with `backroom input` to wake it, then take the screenshot again. Waiting alone may not help.
- **`host.log`.** Each VM directory has a `host.log` with the output of the host process. For a Linux guest, `console.log` has the guest console.
- **`qemu` refuses a TPM under `hvf`.** That is expected on a Mac: the Windows image has no TPM.

## Known limits

- `vz` has no `cp`. A copy mount copies the host folder into the guest once, on the first boot, and does not sync after that. For `cp`, use a Linux or Windows guest on the `qemu` backend.
- Do not branch a guest that forwards ports (`ports`); see BACK-65.
- Setup Assistant is by hand for every macOS version in this release. The by-hand setup stays the way for macOS 26 and older. A no-click path for macOS 27 is planned in BACK-34.
- Each Windows guest needs a Windows licence of its own.
- Input to a Windows guest is not verified here. The `qemu` backend sends keyboard and pointer input to the guest's virtual USB devices, but the [Windows ARM64 page](../images/windows-arm64.md) lists input events as not implemented for Windows guests. Test `backroom input` on your own Windows guest before you rely on it.
- Intel Macs are not covered by this guide.
