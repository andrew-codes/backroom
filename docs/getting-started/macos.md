---
title: macOS
order: 2
---

# Getting started on an Apple silicon Mac

This guide takes you from a new Apple silicon Mac to running guests, and back to a clean machine. It covers the macOS and Linux guests that the Apple Virtualization backend (`vz`) runs, and the Windows 11 ARM guest that the QEMU backend runs. Intel Macs are not covered.

> **What a new Mac has run.** A new Apple silicon Mac (a Mac mini, macOS 27) ran steps 1 to 5. Step 1 ran Homebrew's install of backroom 1.3.1 and `backroom doctor`, which reported `vz` ready. The other steps ran on builds from the clone at tag `v1.3.1` or from `main`. Not shown on that Mac:
>
> - The release-archive install in step 1.
> - The Windows image's checksum at the build. The saved ISO's digest matched Microsoft's English 64-bit entry when it was compared at review, after the build; the build did not check it.
> - The full cleanup at the end of this page. Stopping and deleting each guest with `down` ran; the rest did not.
> - A desktop in the macOS guest. Its screenshot is a solid black file (BACK-210), written before any typed text or click, so it shows neither a desktop nor their effect.
>
> These steps ran with exceptions:
>
> - The macOS image setup used the no-click path, which is not in backroom 1.3.1. It is in `main` through [pull request #246](https://github.com/andrew-codes/backroom/pull/246) (BACK-34). On 1.3.1, use the by-hand steps in the [1.3.1 macOS build steps](https://github.com/andrew-codes/backroom/blob/v1.3.1/docs/backends/macos.md#build-on-a-mac). The by-hand steps stopped before the agent was installed on this Mac, so they are unverified here.
> - On 1.3.1 with Homebrew's QEMU 11.2, the Windows image build and the Windows guest each needed one firmware override. See [the Windows image page](../images/windows-arm64.md#build-on-a-mac) and [troubleshooting](#troubleshooting). The build finished with its override set.
> - Right after an image install, the first start can fail with `Failed to lock auxiliary storage`. See [troubleshooting](#troubleshooting).
>
> The Windows 11 guest's first screenshot shows the lock screen, not a desktop. The Linux guest and the Windows guest ran their commands and screenshots as written on builds with those fixes.

## At a glance

You do steps 1 to 4 once. After that, only step 5 repeats.

| Step | How often | Rough time and size |
| --- | --- | --- |
| [1. Install](#1-install-once-per-computer) | Once per computer | A 7 MB archive or a Homebrew install, then a source clone and a build |
| [2. Check the host](#2-check-the-host-once-per-computer) | Once per computer | Under a minute |
| [3. Build or import an image](#3-build-or-import-an-image-once-per-image) | Once per image | macOS: a 25 GB download. Windows: a long unattended install. Linux: a small bundle |
| [4. Define a guest](#4-define-a-guest-once-per-project) | Once per project | A few minutes of editing |
| [5. Run it](#5-run-it-every-time) | Every time | A guest boot, then your commands |

## What you need

- An Apple silicon Mac on macOS 13 or newer, with about 140 GB free if you build all three images before you delete any of them. Building one image at a time needs less. See [Clean up](#clean-up) for the sizes.
- The Xcode command line tools, for `make` and the Apple signing tools. Install them with `xcode-select --install` if `make` is missing.
- [Homebrew](https://brew.sh), for the build tools, even if you install backroom from the archive.

## 1. Install (once per computer)

Install with Homebrew, or from the release archive if you prefer to manage the files yourself. Use one of the two.

### With Homebrew

```sh
brew tap andrew-codes/tap
brew trust andrew-codes/tap
brew install backroom
backroom version
```

`brew trust` lets Homebrew load formulas from the third-party tap. Newer Homebrew asks for it once per tap. The formula installs `backroom`, `backroom-vzhost` and `backroom-agent`.

### From the release archive

Download the newest release and its checksums into a folder you keep, and check the archive:

```sh
mkdir -p ~/backroom-release && cd ~/backroom-release
VERSION=$(curl -fsSL -o /dev/null -w '%{url_effective}' https://github.com/andrew-codes/backroom/releases/latest | sed 's|.*/v||')
curl -fLO "https://github.com/andrew-codes/backroom/releases/download/v${VERSION}/backroom_${VERSION}_darwin_arm64.tar.gz"
curl -fLO "https://github.com/andrew-codes/backroom/releases/download/v${VERSION}/checksums.txt"
shasum -a 256 --ignore-missing -c checksums.txt
```

Go on only if it prints `OK` for the archive. Then extract it and put the folder on your `PATH`:

```sh
mkdir -p bin && tar -xzf "backroom_${VERSION}_darwin_arm64.tar.gz" --strip-components=1 -C bin
export PATH="$HOME/backroom-release/bin:$PATH"
backroom version
```

[Step 5](#5-run-it-every-time) sets the `PATH` again in a new shell. The archive's programs are not notarized. `curl` downloads run without a prompt; for a browser download, see [troubleshooting](#troubleshooting).

### Get the matching source

The image builds need the repository at the tag for the release you installed, so the helpers you build match `backroom`:

```sh
git clone --branch "v$(backroom version | awk '{print $2}')" https://github.com/andrew-codes/backroom.git ~/backroom-src
cd ~/backroom-src
brew install go xz
make build
```

## 2. Check the host (once per computer)

Keep every image and guest this guide makes under `~/backroom-lab`, and the definition files under `~/backroom-guests`, so that you can remove them together:

```sh
export BACKROOM_HOME="$HOME/backroom-lab"
mkdir -p ~/backroom-guests
backroom doctor
```

Run the `export` in every shell you use for this guide. A new shell without it uses the default state folder.

`doctor` only reads the Mac and changes nothing. Look for these lines:

- `vz` is ready. This is the default backend on a Mac. If it is not ready, run `brew reinstall backroom`, which installs the signed `backroom-vzhost` that the Homebrew `backroom` looks for. With the release archive, extract it again as in [step 1](#from-the-release-archive), and keep `backroom-vzhost` beside `backroom`. Only in the clone's own build, `make build` signs `bin/backroom-vzhost` with the virtualization entitlement.
- `qemu` is not ready yet unless you already have QEMU. It needs `qemu-system-aarch64`, which the Windows guest build installs. Leave it for now.
- `utm`, `container`, `virtualbox` and `vmware` are optional. Each may read NOT READY with install suggestions. You can ignore them; this guide uses only `vz` and `qemu`.

## 3. Build or import an image (once per image)

> [!NOTE]
> Each guest has its own build steps. Follow only the ones you need, in the same shell. Each page brings you back to step 4.
>
> - [arm64 Linux](../backends/linux-on-macos.md#build-on-a-mac)
> - [macOS](../backends/macos.md#build-on-a-mac). On 1.3.1, use the [1.3.1 steps](https://github.com/andrew-codes/backroom/blob/v1.3.1/docs/backends/macos.md#build-on-a-mac) instead.
> - [Windows 11 ARM64](../images/windows-arm64.md#build-on-a-mac). On 1.3.1 with Homebrew's QEMU 11.2, also set its Packer firmware variable.

An image stays in the local store after you delete its guests, so you build it once. If you already have an image bundle, import it:

```sh
backroom image import <archive> <name>:<tag>
```

List the images you have:

```sh
backroom image ls
```

## 4. Define a guest (once per project)

Each guest has its own definition file in `~/backroom-guests`. A definition names the image and the resources. It does not contain the image (see [config versus image](../concepts/config-versus-image.md)). Write only the ones for the images you have.

### A Linux guest

Save this as `~/backroom-guests/backroom.yaml`:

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

### A macOS or Windows guest

The macOS and Windows definitions share a sample folder, `guest-sample`, next to them. Create it, with one small file in it, so the mounts have something to show:

```sh
mkdir -p ~/backroom-guests/guest-sample && echo hello > ~/backroom-guests/guest-sample/hello.txt
```

Save the macOS one as `~/backroom-guests/macos.yaml`:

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

Save the Windows one as `~/backroom-guests/windows.yaml`:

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

## 5. Run it (every time)

A guest runs headless: it never takes focus or moves the pointer on your Mac. The first start of each guest uses `-c` with its definition file. Later starts use the guest's name, such as `backroom up lx1`.

Start here each time. These lines set up a new shell, and do no harm in the shell you already have. The `PATH` line is for an archive install and changes nothing after a Homebrew install:

```sh
export PATH="$HOME/backroom-release/bin:$PATH"
export BACKROOM_HOME="$HOME/backroom-lab"
cd ~/backroom-guests
```

### A Linux guest

```sh
cd ~/backroom-guests
backroom -c backroom.yaml up
backroom exec lx1 -- uname -sm
backroom screenshot lx1 --file lx.png
```

The first start boots the guest and waits for its agent. `exec` prints the command's output and exits with its exit code. `screenshot` writes a PNG of the guest display.

### A macOS guest

Start the guest, then try each part. The first start boots the image headless and waits for the agent. `exec` prints the guest's `sw_vers` output, and the `ls` lists the share. `input type` sends one key press per character, and `input click` moves the pointer and clicks:

```sh
backroom -c macos.yaml up
backroom exec ci-1 -- sw_vers
backroom exec ci-1 -- ls "/Volumes/My Shared Files/guest-sample"
backroom screenshot ci-1 --file s.png
backroom input type ci-1 "ls -l"$'\n'
backroom input click ci-1 640 360
backroom ls
```

Notes on what each part does on `vz`:

- **Screenshots.** On a macOS guest, `screenshot` can write a solid black PNG while the guest runs. That is the known fault BACK-210, which this guide has no fix for yet; a black file can also mean the guest is still booting or its display went to sleep. A black file does not show whether the desktop, the typed text or the click worked. Until BACK-210 is fixed, treat those three as unverified on a macOS guest: `exec` results are the evidence you can rely on.
- **Shares.** A `mounts` entry appears in the guest under `/Volumes/My Shared Files/<directory name>`, read-only here. The `target` is not used on macOS.
- **Copies.** `vz` has no `backroom cp`. A copy mount, `mode: copy`, copies the host folder into the guest once, on the first boot. It does not sync changes after that, in either direction. To move files later, use a Linux or Windows guest on the `qemu` backend, which has `cp`. The macOS guest in this guide runs only on `vz`.
- **Ports.** `ports` listen on `127.0.0.1` of your Mac and forward to the guest. They last as long as the VM runs.
- **Disk.** A `disk` larger than the base image grows the virtual disk. Grow the guest's APFS container yourself with `diskutil apfs resizeContainer` if you need the space.
- **Two guests.** Apple allows at most two macOS guests at once. A third `up` fails with a clear error. Stop one with `backroom down <name>`. Linux guests are not limited this way.

### A Windows guest

Start the guest, then run a command and take a screenshot. The copy mount is copied in once, on the first boot, and `exec` reads it back:

```sh
backroom -c windows.yaml up
backroom exec win1 -- powershell -Command "Get-ComputerInfo OsName"
backroom exec win1 -- powershell -Command "Get-Content C:\sample\hello.txt"
backroom screenshot win1 --file win.png
```

The screenshot of a freshly started Windows guest shows the lock screen, not a signed-in desktop, because nobody signs in to a headless guest. Commands with `exec` still run.

On a Windows guest, mounts are copies only, with a drive path as `target`. `cp` is listed as working on `qemu`. backroom sends `input` to the guest's virtual USB devices, but nobody has verified it on a Windows guest, so test it on your own guest before you rely on it.

### Snapshot and branch

A snapshot needs the guest stopped. `--stop` stops `ci-1` first. It is not deleted, and it stays stopped afterwards. `restore` returns the disk to the snapshot and leaves the guest stopped, and `up` starts it again:

```sh
backroom snapshot create before-tests ci-1 --stop
backroom snapshot ls ci-1
backroom restore before-tests ci-1
backroom up ci-1
```

`restore` takes the same `--stop` if the guest is running.

`branch` makes a new VM from a copy-on-write copy of another. The branch has no port forwards, so it can run beside its source. In backroom 1.3.1 and older, a branch on `vz` keeps the source's forwards and MAC address, so branch only guests without `ports` there, and do not run the two at the same time.

### Stop the guests

Stop each guest when you are done. `down` stops a guest and deletes it. A macOS guest takes 60 seconds today, because it does not act on the shutdown request (BACK-220). `ls` should then list nothing:

```sh
backroom down ci-1
backroom down win1
backroom down lx1
backroom ls
```

## Clean up

To see where the space went, look at the state folder. With the `BACKROOM_HOME` from step 2 it is `~/backroom-lab`; without it, it is `~/Library/Application Support/backroom`:

```sh
du -sh "$BACKROOM_HOME/vz" "$BACKROOM_HOME/images" "$BACKROOM_HOME/vms" "$BACKROOM_HOME/layers" 2>/dev/null
du -sh ~/backroom-guests ~/backroom-src 2>/dev/null
```

The folders are named without globs, so a folder that does not exist yet is skipped instead of stopping the command in zsh.

What takes the space:

| What | Where | Size |
| --- | --- | --- |
| macOS restore image download | `vz/ipsw/` | about 25 GB, kept as a cache |
| macOS base image | `vz/images/macos/latest/` | a sparse disk of up to 64 GiB; the space used is what macOS writes |
| Each macOS or Linux guest on `vz` | `vz/vms/<name>/` | a copy-on-write clone; it grows only as the guest writes |
| Each Linux or Windows guest on `qemu` | `vms/<name>/` | the guest's disk; a copy-on-write layer over the image |
| Snapshots of a `qemu` guest | `layers/` | a copy-on-write layer for each snapshot |
| Windows 11 ARM image | `images/` (the imported bundle) and the bundle file in `~/backroom-guests` | the size of the disk the build wrote |
| Windows build output | `images/windows-arm64/packer/output/` in the clone | the disk plus the build's working files |
| Linux image | `images/` (the imported bundle) and `bin/linux-arm64-image.tar.gz` in the clone | small; check it with `du` |

The sizes above are what the tool writes; `du` shows the real figures on your Mac.

### Clean up everything this guide made

Stop and delete every guest first (`backroom ls`, then `backroom down` for each). Then:

- **Everything backroom stored, with the `BACKROOM_HOME` from step 2.** If you used that folder for the whole guide, deleting it removes every image, guest, snapshot and layer the guide made, and nothing else:

  ```sh
  rm -rf ~/backroom-lab
  ```

- **Imported bundles without that folder.** backroom has no `image rm` command yet. `backroom image ls` lists the imported bundles and tags. To remove one, delete its tag pointer, `images/refs/<name>/<tag>`, and the bundle folder, `images/blobs/<digest hex>`, under the state folder. Do this only when no other tag uses the same digest.
- **The macOS restore image and base image** are under `vz/ipsw/` and `vz/images/macos/`. The restore image cache is safe to delete: `backroom image pull` downloads it again.
- **Files this guide made in your folders.** `~/backroom-guests`, which holds the definition files, the sample folder and the Windows bundle, and `~/backroom-src`, the clone with its `bin/` and the Windows build output. Delete them once you no longer need them.
- **Downloads.** The two ISOs in `~/isos`, and the folder itself. Delete them only if nothing else uses them.
- **Go's caches.** `make build` in the clone downloads Go modules into `~/go/pkg/mod` and fills Go's build cache. Run `go clean -cache` and `go clean -modcache` to remove them, both before you uninstall Go below. Run `go clean -modcache` only if you do not use Go for anything else.
- **Packer's plugins.** `packer init` in the Windows build installs its plugins under `~/.config/packer`. Delete that folder once you no longer build Windows images.
- **The release archive.** If you installed from the archive, delete `~/backroom-release`.
- **Homebrew packages this guide installed.** `brew uninstall backroom` and `brew untap andrew-codes/tap` remove backroom. `brew uninstall go xz qemu swtpm` and `brew uninstall hashicorp/tap/packer` remove the build tools, and `brew untap hashicorp/tap` removes its tap. Some of these may be used by other software on your Mac. Check with `brew uses --installed <formula>` before you remove one.
- **What stays.** Homebrew and the Xcode command line tools are prerequisites this guide starts from, so it does not remove them.

## Troubleshooting

- **`backroom-vzhost not found`.** Run `brew reinstall backroom`. With the release archive, keep `backroom-vzhost` in the same folder as `backroom`. If you run the clone's own build, run `make build` in the clone and keep the binary next to `backroom`, or set `BACKROOM_VZHOST`.
- **`The process doesn't have the com.apple.security.virtualization entitlement`.** The helper lost its signature. Run `brew reinstall backroom`. With the release archive, extract it again and keep `backroom-vzhost` beside `backroom`. If you run the clone's own build, run `make build-vz` in the clone.
- **macOS refuses to open a file from a browser download.** A browser adds the quarantine attribute, and the archive's programs are not notarized. Run `xattr -dr com.apple.quarantine <extracted folder>`.
- **`guest agent did not answer`.** The image has no agent. For macOS, run `prepare-image.sh` again, as in [the macOS build](../backends/macos.md#build-on-a-mac). For an image that was already started, add `--by-hand` and do the agent install in the guest, or pull the image again.
- **`No route to host` for a guest's address, or a forwarded port that connects and then closes.** macOS's Local Network privacy can block the app that runs the command, because a guest's address is on your local network. For a forwarded port, that is the app that ran `backroom up`. The forward listens on `127.0.0.1`, so your client connects first, and `host.log` shows no error. Run `backroom` from Terminal or over SSH, which [Apple exempts](https://developer.apple.com/documentation/technotes/tn3179-understanding-local-network-privacy). For another app, such as an editor or an agent, allow it under System Settings > Privacy & Security > Local Network. On a Mac mini, one script that forwards three ports failed this way from an app's shell and passed over SSH.
- **`arm64 UEFI firmware not found` on a Windows guest.** backroom 1.3.1 looks only for `edk2-arm-vars.fd`, but Homebrew's QEMU 11.2 ships `edk2-aarch64-vars.fd`. Use a build of `main`, which looks for both (BACK-204). Or set `BACKROOM_UEFI_CODE` and `BACKROOM_UEFI_VARS` to the two files in `$(brew --prefix)/share/qemu`, `edk2-aarch64-code.fd` and `edk2-aarch64-vars.fd`.
- **`Failed to lock auxiliary storage`.** It can come from the first start of a macOS image right after its install. Exit the failed setup command completely, wait a minute, then run the setup again, with no new install. On 1.3.1 the setup script then waits at a `Press Return` prompt: press Control-C there rather than Return, because the guest never started. The cause is Apple's Virtualization service holding the file for a moment after the install returns. The fix merged into `main` in [pull request #246](https://github.com/andrew-codes/backroom/pull/246) (BACK-34), so it is not in 1.3.1.
- **`not_found` on `up`.** The image was never imported under the name the file uses. Check `backroom image ls`.
- **A black screenshot.** A black file can mean the guest is still booting or its display went to sleep, or on a macOS guest it can be the known fault in [step 5](#a-macos-guest) (BACK-210), which waiting does not fix. The file alone does not tell which. Send a key or move the pointer with `backroom input`, take the screenshot again, and if it is still black on a macOS guest, treat it as BACK-210.
- **`host.log`.** Each VM directory has a `host.log` with the output of the host process. For a Linux guest, `console.log` has the guest console.
- **`qemu` refuses a TPM under `hvf`.** That is expected on a Mac: the Windows image has no TPM.
