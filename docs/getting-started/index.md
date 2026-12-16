---
title: Getting started
order: 1
---

# Getting started

## Build

You need the Go version named in `go.mod`.

```sh
make build
```

This writes `bin/backroom`. Put it on your `PATH`.

## Define a VM

Create `backroom.yaml` in your project and commit it:

```yaml
version: 1
name: web-tests
image:
  name: ubuntu-24.04
  tag: "1.2.0"
resources:
  cpus: 4
  memory: 8GiB
  disk: 40GiB
mounts:
  - source: .
    target: /work
    readonly: true
ports:
  - host: 8080
    guest: 80
provision:
  - name: install-tools
    run: apt-get update && apt-get install -y curl
```

A fuller example is in [`examples/backroom.yaml`](../../examples/backroom.yaml).

## Validate it

```sh
backroom config validate
```

For machine-readable output, which is what agents should use:

```sh
backroom --output toon config validate
```

## Get an image

The config only references an image; you bring the image. See [Images](../images/index.md) to build the minimal Linux guest and import it:

```sh
sh images/minimal/build.sh minimal.tar.gz
bin/backroom image import minimal.tar.gz ubuntu-24.04:1.2.0
```

## Run it

On Linux with QEMU installed (see [Backends](../backends/index.md)):

```sh
backroom up
backroom exec web-tests -- uname -a
backroom screenshot web-tests --file shot.png
backroom down
```

The example config above also uses `mounts` and `provision`. They need a guest image whose kernel has the 9p drivers, which the image from `images/minimal/build.sh` has. A relative mount `source` is resolved against the directory you run `backroom` from.

## What works today

On Linux and Windows: `up`, `down`, `status`, `ls`, `exec`, `screenshot`, `image ls`, `image import`, `pause`, `resume`, `snapshot`, `restore`, `branch`, `version` and `config validate`. `cp`, `mounts`, `ports` and `provision` work on the `qemu` backend (`provision` and share `mounts` on Linux guests only; `mode: copy` mounts work on Windows guests too), `cp` (slow: about 1 KB/s on a Windows guest, 0.25 KB/s on a Linux one), `mounts` (share on Linux guests only), `ports` and `provision` work on Hyper-V, `image push` and `image pull` work against an OCI registry on every platform (see [Registry images](../images/registry.md)), `image pull` of a name without a registry host works only on macOS (it installs macOS from Apple's restore image), and on macOS the default `vz` backend runs macOS and arm64 Linux guests (with `ports`, `provision` and `mode: copy` mounts), Windows 11 ARM64 guests on the `qemu` backend work, and the `container` backend runs Linux guests through Apple's `container` tool, without `screenshot` or `input` (see [Backends](../backends/index.md)). On a Linux host with KVM, `backend: firecracker` boots fast headless microVMs (no `screenshot`, `input` or share `mounts`; see [Firecracker microVMs](../backends/firecracker.md)). On a Windows host, `backend: wsl2` runs Linux guests as WSL 2 distros, without `screenshot`, `input` or `network.mode: none` (see [Linux guests on Windows](../backends/wsl2.md)). On any OS, `backend: virtualbox` or `backend: vmware` is a fallback where the native hypervisor is unavailable (see [Backends](../backends/index.md)). Stubs exit with code 2 and a "not implemented" error. See the [CLI reference](../cli/index.md).

## Agent guides

Agents that run backroom can load the task guides in [`installable_skills/`](../../installable_skills/README.md): test a desktop app, run guests in parallel, tear down, and author a config.

## Next

Read [config versus image](../concepts/config-versus-image.md) to understand where the image comes from.
