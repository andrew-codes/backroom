---
title: Getting started
order: 1
---

# Getting started

This walks through one VM on Linux with KVM, from an empty state folder: build backroom, build the minimal guest image, boot a VM, run commands in it, copy a file out, and delete it. Every command here was run in that order on Ubuntu 24.04 with `/dev/kvm`.

## Requirements

- An x86-64 Linux host with `/dev/kvm`. Check with `ls -l /dev/kvm`; your user needs read and write access to it.
- QEMU and the image tools, on Ubuntu or Debian:

  ```sh
  sudo apt-get install qemu-system-x86 qemu-utils cpio zstd
  ```

- Go, for the version named in `go.mod`, to build backroom and the guest agent.

## 1. Build backroom

Clone the repository and build the binary:

```sh
git clone https://github.com/andrew-codes/backroom.git
cd backroom
make build
```

This writes `bin/backroom`. The commands below run it as `backroom`, so put it on your `PATH`:

```sh
export PATH="$PWD/bin:$PATH"
```

## 2. Build the minimal image

The minimal guest is a Linux kernel with an initramfs whose `/init` is the backroom guest agent, plus busybox for a shell. The build script fetches the kernel, busybox and kernel modules from Ubuntu or Debian packages, so run it on one of those, from the clone:

```sh
sh images/minimal/build.sh minimal.tar.gz
```

It prints the bundle's sha256 digest when it finishes. Other guests and the images they need are in [Images](../images/index.md).

## 3. Import the image

Name it in the local image store. The name is the one your definition will use:

```sh
backroom image import minimal.tar.gz minimal:1.0
```

## 4. Define a VM

Create `backroom.yaml` in the folder you want mounted into the guest. Only the image is a reference; the image itself lives in the local store:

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

The `provision` step runs once, on the first boot, with the guest's busybox shell. A fuller example is in [`examples/backroom.yaml`](../../examples/backroom.yaml).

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
backroom exec web-tests -- sh -c 'echo hello from the guest > /srv/app/hello.txt'
backroom cp web-tests:/srv/app/hello.txt ./hello.txt
backroom screenshot web-tests --file shot.png
backroom down web-tests
```

`cp` copies from the guest to the host here; the first path is the guest's, prefixed with the VM name. `down` deletes the VM and its disk. The image in the store is kept, so `backroom up` boots a new VM from it next time.

A relative mount `source` is resolved against the directory you run `backroom` from. The minimal image has 9p, so `mounts` work on it; `ls /work` in the guest lists the folder with `backroom.yaml`.

## Next

- [Config versus image](../concepts/config-versus-image.md) explains where the image comes from and what the definition controls.
- [Backends](../backends/index.md) lists the backend each host and guest uses, and what each one supports.
- [Images](../images/index.md) lists the images to build for each backend.
- [CLI reference](../cli/index.md) lists every command and flag.
- [`installable_skills/`](../../installable_skills/README.md) has task guides for agents that run backroom.
