---
title: Getting started on Linux
order: 4
---

# Getting started on Linux

This walks through one VM on Linux with KVM: install the released backroom, build the minimal guest image, boot a VM, run commands in it, copy a file out, and delete it. Use a state folder that is empty when you start, as the steps below do.

## Requirements

- An x86-64 Linux host with `/dev/kvm`. Check with `ls -l /dev/kvm`; your user needs read and write access to it.
- QEMU, the image tools and git, on Ubuntu or Debian (step 2 builds the image on Ubuntu, or on Debian with `KERNEL` and `KMODULES` set):

  ```sh
  sudo apt-get install qemu-system-x86 qemu-utils cpio zstd git curl
  ```

- Go, for the version named in the repository's `go.mod`. The image build compiles the guest agent with it.

## 1. Install the released backroom

Pick the newest release on the [releases page](https://github.com/andrew-codes/backroom/releases/latest) and set `VERSION` to its number, without the `v`. Download its Linux archive and the checksums, check the archive, and put the program on your `PATH`:

```sh
VERSION=1.2.1
curl -fLO "https://github.com/andrew-codes/backroom/releases/download/v${VERSION}/backroom_${VERSION}_linux_amd64.tar.gz"
curl -fLO "https://github.com/andrew-codes/backroom/releases/download/v${VERSION}/checksums.txt"
sha256sum --ignore-missing -c checksums.txt
tar -xzf "backroom_${VERSION}_linux_amd64.tar.gz"
export PATH="$PWD/backroom_${VERSION}_linux_amd64:$PATH"
backroom --output toon version
```

The Homebrew tap installs the same release on Linux, in place of the download above. It is updated on every release; see [Releases](../contributing/releases.md#homebrew).

```sh
brew tap andrew-codes/tap
brew trust andrew-codes/tap
brew install backroom
backroom --output toon version
```

Newer Homebrew asks you to trust a third-party tap once before it loads formulas from it; `brew trust` does that for every tool in the tap. After a Homebrew install, set `VERSION` to the number `backroom version` reports, without the `v`, because step 2 clones that release.

## 2. Build the minimal image

The minimal guest is a Linux kernel with an initramfs whose `/init` is the backroom guest agent, plus busybox for a shell. Its build script is in the repository, so clone the same release and run the script from there. The script fetches the kernel, busybox and kernel modules from Ubuntu packages, so run it on an Ubuntu amd64 machine. On Debian, set `KERNEL` and `KMODULES` yourself as [the image notes](../images/index.md) describe:

```sh
mkdir -p ~/backroom-demo/state && cd ~/backroom-demo
export BACKROOM_HOME="$HOME/backroom-demo/state"
git clone --depth 1 --branch "v${VERSION}" https://github.com/andrew-codes/backroom.git
sh backroom/images/minimal/build.sh minimal.tar.gz
```

It prints the bundle's sha256 digest when it finishes. Other guests and the images they need are in [Images](../images/index.md).

## 3. Import the image

Name it in the local image store. The name is the one your definition will use:

```sh
backroom image import minimal.tar.gz minimal:1.0
```

## 4. Define a VM

Still in `~/backroom-demo`, create `backroom.yaml`. Only the image is a reference; the image itself lives in the local store:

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
backroom config validate
backroom doctor --config backroom.yaml
```

For machine-readable output, which is what agents should use, add `--output toon` to any command.

## 5. Run it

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

## Next

- [Config versus image](../concepts/config-versus-image.md) explains where the image comes from and what the definition controls.
- [Backends](../backends/index.md) lists the backend each host and guest uses, and what each one supports.
- [Images](../images/index.md) lists the images to build for each backend.
- [CLI reference](../cli/index.md) lists every command and flag.
- [`installable_skills/`](../../installable_skills/README.md) has task guides for agents that run backroom.
