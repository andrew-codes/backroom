---
title: Getting started on Linux
order: 4
---

# Getting started on Linux

This guide installs backroom on a Linux computer with KVM, builds an image, boots a VM, runs commands in it, copies a file out, and deletes it. It follows the minimal Linux guest, and links the steps for the other guests. Use a state folder that is empty when you start, as the steps below do.

## At a glance

You do steps 1 to 4 once. After that, only step 5 repeats.

| Step | How often | Rough time and size |
| --- | --- | --- |
| [1. Install](#1-install-once-per-computer) | Once per computer | A 4 MB archive or a Homebrew install, then a small source clone |
| [2. Check the host](#2-check-the-host-once-per-computer) | Once per computer | Under a minute |
| [3. Build or import an image](#3-build-or-import-an-image-once-per-image) | Once per image | Minimal Linux: under a minute for an 18 MB archive. Windows 11: about an hour |
| [4. Define a guest](#4-define-a-guest-once-per-project) | Once per project | A few minutes of editing |
| [5. Run it](#5-run-it-every-time) | Every time | The minimal guest boots in seconds |

## What you need

- An x86-64 Linux host with `/dev/kvm`. Check with `ls -l /dev/kvm`; your user needs read and write access to it.
- QEMU, the image tools and git, on Ubuntu or Debian (the minimal image builds on Ubuntu, or on Debian with `KERNEL` and `KMODULES` set):

  ```sh
  sudo apt-get install qemu-system-x86 qemu-utils cpio zstd git curl
  ```

- Go, for the version named in the repository's `go.mod`. The image build compiles the guest agent with it.

## 1. Install (once per computer)

Install with Homebrew, or from the release archive if you prefer to manage the files yourself. Use one of the two.

### With Homebrew

The Homebrew tap is updated on every release; see [Releases](../contributing/releases.md#homebrew).

```sh
brew tap andrew-codes/tap
brew trust andrew-codes/tap
brew install backroom
backroom --output toon version
```

Newer Homebrew asks you to trust a third-party tap once before it loads formulas from it; `brew trust` does that for every tool in the tap.

### From the release archive

Download the newest Linux archive and its checksums into a folder you keep, and check the archive:

```sh
mkdir -p ~/backroom-release && cd ~/backroom-release
VERSION=$(curl -fsSL -o /dev/null -w '%{url_effective}' https://github.com/andrew-codes/backroom/releases/latest | sed 's|.*/v||')
curl -fLO "https://github.com/andrew-codes/backroom/releases/download/v${VERSION}/backroom_${VERSION}_linux_amd64.tar.gz"
curl -fLO "https://github.com/andrew-codes/backroom/releases/download/v${VERSION}/checksums.txt"
sha256sum --ignore-missing -c checksums.txt
```

Go on only if it prints `OK` for the archive. Then extract it and put the folder on your `PATH`:

```sh
mkdir -p bin && tar -xzf "backroom_${VERSION}_linux_amd64.tar.gz" --strip-components=1 -C bin
export PATH="$HOME/backroom-release/bin:$PATH"
backroom --output toon version
```

[Step 5](#5-run-it-every-time) sets the `PATH` again in a new shell.

### Get the matching source

The image build scripts are in the repository. Clone the release you installed into the folder this guide works in:

```sh
mkdir -p ~/backroom-demo/state && cd ~/backroom-demo
git clone --depth 1 --branch "v$(backroom version | awk '{print $2}')" https://github.com/andrew-codes/backroom.git
```

## 2. Check the host (once per computer)

Keep the images and guests of this guide in its own state folder, then check the host:

```sh
export BACKROOM_HOME="$HOME/backroom-demo/state"
backroom doctor
```

`qemu` is the default backend on Linux and must read ready. Run the `export` in every shell you use for this guide.

## 3. Build or import an image (once per image)

> [!NOTE]
> Each guest has its own build steps. Follow only the ones you need, in the same shell. Each page brings you back to step 4. To try backroom for the first time, build the minimal image.
>
> - [Minimal Linux image](../images/index.md#build-on-linux)
> - [Linux disk image](../images/linux-amd64-disk.md#build-on-linux)
> - [Windows 11 amd64](../images/windows-amd64.md#build-on-linux)

An image stays in the local store after you delete its guests, so you build it once. If you already have an image bundle, import it:

```sh
backroom image import <archive> <name>:<tag>
```

List the images you have:

```sh
backroom image ls
```

## 4. Define a guest (once per project)

### The minimal Linux guest

In `~/backroom-demo`, create `backroom.yaml`. Only the image is a reference; the image itself lives in the local store:

```yaml
version: 1
name: web-tests
image:
  name: minimal
  tag: "1.0"
resources:
  cpus: 2
  memory: 1GiB
mounts:
  - source: .
    target: /work
    readonly: true
provision:
  - name: make-app-dir
    run: mkdir -p /srv/app
```

The `provision` step runs once, on the first boot, with the guest's busybox shell. A fuller example is in [`examples/backroom.yaml`](../../examples/backroom.yaml) in the clone.

Check the file, and check that this host can run it:

```sh
cd ~/backroom-demo
backroom config validate
backroom doctor --config backroom.yaml
```

For machine-readable output, which is what agents should use, add `--output toon` to any command.

### The Linux disk guest

For the disk image, save this as `~/backroom-demo/disk.yaml`:

```yaml
version: 1
name: lab1
image: {name: linuxdisk, tag: amd64}
resources: {cpus: 2, memory: 2GiB, disk: 8GiB}
```

### The Windows 11 guest

Save this as `~/backroom-demo/windows.yaml`:

```yaml
version: 1
name: win1
image: {name: win11-amd64, tag: "1"}
resources: {cpus: 4, memory: 8GiB, disk: 64GiB}
```

## 5. Run it (every time)

Start here each time. These lines set up a new shell, and do no harm in the shell you already have. The `PATH` line is for an archive install and changes nothing after a Homebrew install:

```sh
export PATH="$HOME/backroom-release/bin:$PATH"
export BACKROOM_HOME="$HOME/backroom-demo/state"
cd ~/backroom-demo
```

Then start the guest:

```sh
backroom up
backroom status web-tests
backroom exec web-tests -- uname -a
backroom exec web-tests -- ls /work
backroom exec web-tests -- sh -c 'echo hello from the guest > /srv/app/hello.txt'
backroom cp web-tests:/srv/app/hello.txt ./hello.txt
backroom screenshot web-tests --file shot.png
backroom down web-tests
```

`cp` copies from the guest to the host here; the first path is the guest's, prefixed with the VM name. `down` deletes the VM and its disk. The image in the store is kept, so `backroom up` boots a new VM from it next time.

A relative mount `source` is resolved against the directory you run `backroom` from, so run these commands from `~/backroom-demo`. The minimal image has 9p, so `mounts` work on it; `ls /work` in the guest lists the folder with `backroom.yaml`.

For another guest, start it with its definition file, run a command, and delete it. Run only the lines for the images you built:

```sh
backroom -c disk.yaml up
backroom exec lab1 -- uname -a
backroom down lab1
backroom -c windows.yaml up
backroom exec win1 -- cmd /c ver
backroom down win1
```

## Clean up

`down` deletes a guest and its disk, not the imported images. To remove everything this guide made, first make sure that `ls` lists none of its guests:

```sh
cd ~/backroom-demo
backroom ls
```

Then delete the folder, which holds the clone, the built bundles and the state folder:

```sh
cd ~
rm -rf ~/backroom-demo
unset BACKROOM_HOME
```

Delete `~/backroom-release` if you installed from the archive. With Homebrew, `brew uninstall backroom` and `brew untap andrew-codes/tap` remove backroom.

## Troubleshooting

- **`/dev/kvm` is missing or not writable.** Turn on virtualization in the firmware settings. If only your user lacks access, run `sudo usermod -aG kvm "$USER"`, then log in again.
- **The image build cannot download a package.** Run `sudo apt-get update`, then build again.
- **`not_found` on `up`.** The image was never imported under the name the file uses. Check `backroom image ls` with the same `BACKROOM_HOME`.
- **A mount shows the wrong folder.** A relative mount `source` is resolved against the folder you run `backroom` from. Run from `~/backroom-demo`.

## Next

- [Config versus image](../concepts/config-versus-image.md) explains where the image comes from and what the definition controls.
- [Backends](../backends/index.md) lists the backend each host and guest uses, and what each one supports.
- [Images](../images/index.md) lists the images to build for each backend.
- [CLI reference](../cli/index.md) lists every command and flag.
- [`installable_skills/`](../../installable_skills/README.md) has task guides for agents that run backroom.
