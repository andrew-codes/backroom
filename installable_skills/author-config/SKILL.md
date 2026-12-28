---
name: backroom-author-config
description: Use when you must write or fix a backroom.yaml - the VM definition - for a project. Covers every field, how to point at an image without putting image data in the config, validating it, and checking it can run on this host before booting anything.
---

# Author a backroom.yaml

`backroom.yaml` describes how to run a VM. It lives in the project repo and is reviewed like code. The image (the bootable disk) is separate: it lives in a local store and the config only names it. Never put image contents, disk paths or build steps in the config.

## Which backend and guest

The `backend` field picks the driver per guest: `vz`, `hyperv`, `qemu`, `container`, `firecracker`, `wsl2`, `virtualbox`, `vmware`, `utm`, `proxmox` or `libvirt` (`virtualbox` and `vmware` are fallbacks for hosts without a native hypervisor and need a vdi, vmdk or vhd image for VirtualBox, or a single-file vmdk image for VMware; see [the backend docs](https://github.com/andrew-codes/backroom/tree/main/docs/backends)). Leave it out for the host default. `proxmox` and `libvirt` run the guest on a remote hypervisor: they need a bootable amd64 Linux or Windows image with a qcow2 or raw disk (`libvirt` also takes arm64 Linux and kernel-plus-initramfs bundles), and where the hypervisor is and how to log in come from `BACKROOM_PROXMOX_*` or `BACKROOM_LIBVIRT_*` environment variables, never from the file (see [the Proxmox](https://github.com/andrew-codes/backroom/blob/main/docs/backends/proxmox.md) and [libvirt](https://github.com/andrew-codes/backroom/blob/main/docs/backends/libvirt.md) backend docs).

| Host | Guest | Backend | Default |
| --- | --- | --- | --- |
| macOS (Apple silicon) | macOS, arm64 Linux | `vz` | yes |
| macOS (Apple silicon) | arm64 Linux, Windows 11 ARM64 | `qemu` | set `backend: qemu` |
| macOS (Apple silicon) | Linux whose disk boots under UEFI (no kernel in the bundle) | `utm` | set `backend: utm` |
| macOS 26 (Apple silicon) | Linux from an OCI image (`image.name` is a registry reference) | `container` | set `backend: container`. No screenshot or input, no `network: none`. Not run live for this guide |
| Linux | amd64 or arm64 Linux, Windows 11 amd64 | `qemu` | yes. A Windows guest needs OVMF and swtpm, and `mode: copy` mounts |
| Linux with KVM | Linux of the host's architecture, headless (no screenshot, input or share mounts) | `firecracker` | set `backend: firecracker` |
| Windows | Windows or Linux x86-64 (vhdx image) | `hyperv` | yes |
| Windows | Linux of the host architecture (rootfs image) | `wsl2` | set `backend: wsl2`; no display, no per-guest `resources`, no `network.mode: none` |

Verified live for this guide: the fields below against an arm64 Linux guest on `vz` on a Mac (validate, `doctor --config`, `up`, `exec` with env, workdir and secrets, copy mount, provision, `network: none`, ports, ready probe). On a macOS guest on `vz`: `doctor --config`, `up`, `exec`, copy and share mounts, provision, `display`, `network.mode: none` and `stop_timeout`. Windows guests and Hyper-V were not run. Their field limits come from the project docs and are marked.

## On a Windows guest

Verified on Windows 11 ARM64 (QEMU, Apple silicon Mac, hvf, Windows 10.0.26300.9457) on 2026-12-02, except the steps listed as not run below: `config validate`, `doctor --config`, the `exec --user` rejection, `exec --env` and `exec --dir` passed. Flags go before the VM name, since after it they belong to the guest command (`backroom exec --env K=V --dir C:\Windows\Temp <name> -- cmd /c ...`). Not run, so not verified: `provision` with `shell: cmd` or `powershell`, and the `mode`, `ports`, `display` and `ready` fields, which need a new VM definition. A Windows guest takes `mounts` with `mode: copy` only (no `share`, no `owner`), rejects `user`, and its `provision` and `ready` commands must exist there: use `shell: cmd` or `shell: powershell` (not `sh` or `bash`) and `ready.command: [cmd, /c, ver]`. `workdir` is a Windows path such as `C:\Windows\Temp`.

## Prerequisites

1. Know the image name and tag: `backroom image ls`. If it is not there, `backroom image import <file|url> <name>:<tag>` (add `--digest sha256:<hex>` to pin it). An image in an OCI registry is referenced by its host: `image: {name: ghcr.io/org/img, digest: sha256:<hex>}`; `up` pulls it when it is missing, or run `backroom image pull ghcr.io/org/img@sha256:<hex>`. Never push a Windows image to a public registry.
2. `backroom doctor` exits 0.

## Steps

1. Start from the smallest definition:

   ```yaml
   version: 1
   name: lx1
   image: {name: linux, tag: arm64}
   resources: {cpus: 2, memory: 1GiB, disk: 4GiB}
   ```

2. Validate the file. It rejects unknown fields, so typos fail loudly:

   ```sh
   backroom --output toon config validate backroom.yaml
   ```

   Valid: exit 0, `{"config": {...}, "file": "backroom.yaml", "valid": true}`. Invalid: exit 1 and `{"error": {"code": "invalid_config", "message": ..., "details": [...]}}` on stderr, for example `field bogus not found in type config.Config`.

3. Check that `up` would take it on this host (image found here or in its registry, backend can boot it and apply every field, tools installed):

   ```sh
   backroom doctor --config backroom.yaml
   ```

   Exit 0: `this definition can run on this host`. Exit 1 lists `FAIL` checks each with a `fix:`; for a missing image the fix is the exact `backroom image import` command, or `backroom image pull` when the registry cannot be read. An image that is only in a registry passes, and `up` pulls it. It cannot see a full disk or a guest that does not boot, and another program can still take a port before `up` runs.

4. Boot it only after both pass: `backroom --output toon up --wait`.

## Field reference

| Field | Meaning | Default |
| --- | --- | --- |
| `version` | schema version, `1` | required |
| `name` | VM name: lowercase letters, digits, dashes | required |
| `backend` | `vz`, `hyperv`, `qemu`, `container`, `firecracker`, `wsl2`, `virtualbox`, `vmware`, `utm`, `proxmox` or `libvirt` | host default |
| `image` | `name`, plus `tag` and/or `digest` (one is required; with both, the digest wins) | required |
| `resources` | `cpus` 1 to 256, `memory` (min `256MiB`), `disk` (min `1GiB`; on `qemu`, not less than the image's own disk) | 2, `2GiB`, `20GiB` (on `qemu`, the image's own size when that is bigger) |
| `mounts` | `source`, `target`, `mode`, `readonly`, `owner` | none |
| `ports` | `host`, `guest`, `protocol` (`tcp` or `udp`) | none |
| `network.mode` | `nat` or `none` | `nat` |
| `display` | `width` and `height` (set both, 640x480 to 7680x4320) and `scale` (`1` or `2`) | driver's own |
| `provision` | ordered steps: `name`, `run`, `shell`, `user`, `env`, `timeout` | none |
| `env` | variables `exec` sets in the guest | none |
| `workdir` | absolute guest directory `exec` runs in | agent's own |
| `user` | guest user `exec` runs as (Linux and macOS guests) | agent's own (root) |
| `secrets` | `name` plus `from_env` or `from_file` | none |
| `ready` | probe `up --wait` runs: `command` (argv), `interval`, `timeout`, `retries` | none |
| `stop_timeout` | how long `down` lets the guest shut down cleanly | driver's own |

### mounts

```yaml
mounts:
  - {source: ./seed, target: /seed, mode: copy}
  - {source: ., target: /work, readonly: true}      # mode: share is the default
```

- `mode: copy` copies the host directory into `target` once on first boot over the guest agent. It then diverges. Verified live on `vz` (`/seed/f.txt` was readable). `readonly` is not allowed with copy. A symlink in the tree fails `up`. `owner: <user>` hands the copy to a guest account (Linux guests, copy only). `vz` refuses `owner`: run `chown` in a `provision` step there.
- `mode: share` shows the host directory live. `qemu` mounts it at `target` over 9p (guest kernel needs `9p`, `9pnet_virtio`). Hyper-V needs a Linux guest, an elevated session and the `cifs` kernel module. On `vz` it is attached as virtio-fs tag `backroom` and not mounted for you: run `mount -t virtiofs backroom /mnt` in the guest. The `utm`, `virtualbox`, `vmware`, `proxmox`, `libvirt` and `firecracker` drivers refuse `mode: share` at `up` with `not_supported`, so use `mode: copy` there. Windows guests allow only `copy`. `utm` also refuses `network.mode: none`, and `vmware` refuses `ports`; both fail at `up` with `not_supported`.
- `source` may use `$VAR` or `${VAR}` from the host environment (`$$` is a literal `$`). An unset variable fails with its name. Never use a variable a `secrets` entry uses.
- A relative `source` resolves against the directory you run `backroom` from.

### ports

```yaml
ports:
  - {host: 8080, guest: 80}
  - {host: 9000-9009, guest: 9000-9009}   # range: same length, at most 1024
```

Forwards bind to `127.0.0.1`. Verified live on `vz`: host `18080` reached a listener in the guest. Hyper-V ports are TCP only and need an elevated session. `ports` together with `network.mode: none` is rejected: `ports: port forwards need a network`.

### network

`mode: none` gives the guest no network device. `exec`, `cp` and `screenshot` still work because the guest agent talks over serial or vsock, not the network. Verified live: a `none` guest saw only `lo`. The mode is fixed when the VM is created; change it with `down` then `up`.

### display

```yaml
display: {width: 1280, height: 720}
```

`width` and `height` set the guest screen in pixels, so `screenshot` and `input click` use them. Verified live: a Linux guest on `qemu` and one on `vz` each returned a 1024x600 screenshot for `{width: 1024, height: 600}`, against 1280x800 without it. A macOS guest returned 1280x720 for the example above, against 1920x1080 without it. Not run: Windows guests and Hyper-V.

A driver that cannot apply a field fails `up` before it creates anything: exit 1, code `not_supported`, for example `the qemu driver cannot apply display.scale 2, only up to 1`. `scale: 2` works only on `vz` with a macOS guest. `width` and `height` work on `qemu` with a Linux guest, on `vz` and on `hyperv`; every other driver and guest refuses them. The size is fixed when the VM is created; change it with `down` then `up`.

### provision

```yaml
provision:
  - {name: hello, run: "echo provisioned > /tmp/p"}
  - name: warm-cache
    shell: bash          # sh (default on Linux), bash, powershell, cmd (Windows only)
    user: builder        # Linux guests
    timeout: 10m
    run: |
      set -euo pipefail
      ./warm.sh
```

Steps run once, on the first boot after mounts, in order. A step that exits non-zero or times out fails `up`, stops the VM and reports the step name and output tail. The next `up` reruns every step, so write them to be repeatable. To leave a server running, start it in the background with its output redirected: `run: server > /tmp/server.log 2>&1 &`. Without the redirect, the step takes 3 seconds longer and the server's next write can end it. To have the step wait for background jobs instead, end the script with `wait`. An image built with an older agent waits until the server ends. `kill 0` ends only the step's own processes, but its shell is one of them and usually ends too, which fails the step. To clean up and still succeed, have the shell ignore the signal: `trap 'trap "" TERM; kill 0' EXIT`. In an image built with an older agent it can stop the guest. The top-level `env`, `workdir` and `user` do not apply to provision steps. Verified live.

### env, workdir, user, secrets

```yaml
env: {CI: "true"}
workdir: /tmp
secrets:
  - {name: API_TOKEN, from_env: HOST_API_TOKEN}
  - {name: DEPLOY_KEY, from_file: secrets/deploy-key}
```

A secret is a reference, never a value. `exec` and `run` read the host variable or file each time and pass it to the guest command as `API_TOKEN`. It is never written to the definition, VM files or logs. An unset variable or missing file fails `exec` and `run` and names it. The ready probe never receives secrets, so `up --wait` does not need them. A `secrets[].name` must not also be in `env`. A relative `from_file` is relative to the definition file. Precedence, lowest first: `env`, `secrets`, `exec --env KEY=VALUE`; `--dir` and `--user` override `workdir` and `user`. Verified live. Windows guests reject `user`.

### ready and stop_timeout

```yaml
ready:
  command: [systemctl, is-system-running, --wait]   # argv, no shell; use [sh, -c, "..."] for one
  interval: 2s
  timeout: 10s
  retries: 30
stop_timeout: 30s
```

`up --wait` runs the probe until it exits 0 and prints `ready` and `attempts`. After `retries` failures it exits 1 and leaves the VM running. `stop_timeout` is used by `down` only for the VM the definition names.

## Rules that save you a round trip

- Keep config and image apart. To use a newer image, change `image.tag` or `digest` and nothing else.
- Commit `backroom.yaml`. Commit no secret value; commit only the reference.
- The steps and mounts are stored when the VM is created, so a changed definition applies after `down` and `up`.
- Use `--output toon` for everything you parse.

## Common failures

| Symptom | Fix |
| --- | --- |
| `invalid_config ... field X not found` | a typo or unsupported field; fix the name |
| `doctor --config` says `image: image not found` | run the `fix:` line, `backroom image import ...` |
| `mounts` fails with `does not exist on this host` | create the source directory, or fix `source`; a relative one starts at the directory backroom runs in |
| `up-preflight` fails | read the detail. Settings: `up` looks for the VM on every backend with settings, so fix or unset the `BACKROOM_PROXMOX_*` or `BACKROOM_LIBVIRT_*` ones it names. A taken port: stop the program or change `ports[].host`. `vm already exists`: change `name` |
| `state-path` fails | set `BACKROOM_HOME` to a shorter directory or shorten `name` |
| `image-backend` fails | the backend cannot boot that image: `hyperv` needs `vhdx`, `qemu` refuses `vhdx` and `rootfs`, `wsl2` needs a `rootfs` archive of the host architecture, `vz` needs an arm64 Linux bundle with a raw disk or a macOS base image, `firecracker` needs a bundle with a kernel, a raw disk or none, and the host's architecture, `utm` needs a Linux bundle with a qcow2 or raw disk and no kernel |
| `ports ... need a network` | remove `ports` or set `network.mode: nat` |
| `not_supported ... display` | the driver cannot apply that `display` field; drop it or pick a driver that can (see `display` above) |
| `provision` shell not found | the guest lacks it; use `sh` |
| `up` fails after `provision` error | read the step name and tail in the error, fix the step, `down`, `up` |
