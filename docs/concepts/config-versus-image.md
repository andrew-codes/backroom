---
title: Config versus image
order: 1
---

# Config versus image

backroom keeps two things apart on purpose.

| | Config (`backroom.yaml`) | Image |
| --- | --- | --- |
| What it is | A small text file describing how to run a VM | A bootable disk image |
| Where it lives | In your project repository | In a local image store on each machine |
| Versioned with | Your code, in git | Its own tag and digest |
| Distributed by | `git clone` | `backroom image import`, an OCI registry (`image push` and `image pull`), or a separate build |

## Why

You can change CPU count, mounts, ports and provisioning steps in a normal pull request, review it, and roll it back, without rebuilding or re-uploading a multi-gigabyte image. Two branches can use different configs against the same image. The same config can be pointed at a newer image by changing one line.

This idea comes from [hobo](https://hobo.gsquared.app/getting-started/), which does it for macOS only.

## How the config points at an image

```yaml
image:
  name: ubuntu-24.04
  tag: "1.2.0"
  digest: sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
```

- `name` is the image name in the local store.
- `tag` is a human-friendly version label.
- `digest` pins the exact content. When both are set, the digest wins and the tag is a label.
- At least one of `tag` or `digest` is required.

The config never contains image data, and this repository distributes no images.

## What the config can customize

| Field | Meaning | Default |
| --- | --- | --- |
| `version` | Schema version, currently `1` | required |
| `name` | VM name, lowercase letters, digits and dashes | required |
| `backend` | Driver for this guest: `vz`, `hyperv`, `qemu`, `container`, `firecracker`, `wsl2`, `virtualbox`, `vmware`, `utm`, `proxmox` or `libvirt` | the platform default |
| `image` | Base image reference | required |
| `resources.cpus` | Virtual CPUs, 1 to 256 | `2` |
| `resources.memory` | Memory, such as `4GiB` (min `256MiB`) | `2GiB` |
| `resources.disk` | Disk size, such as `20GiB` (min `1GiB`) | `20GiB`; on `qemu`, the size of the [image's disk](../backends/index.md#linux-qemukvm) when that is bigger |
| `mounts` | Host directories shared into or copied into the guest (`source` with `$VAR`, `target`, `mode`, `readonly`, `owner`) | none |
| `ports` | Host to guest forwards (`host`, `guest`, `protocol` of `tcp` or `udp`) | none |
| `network.mode` | `nat` (the guest reaches the outside world, the host reaches it through `ports`) or `none` (no network device at all) | `nat` |
| `display` | The guest screen: `width` and `height` in pixels (set both, 640x480 to 7680x4320) and `scale` (`1` or `2`) | the driver's own |
| `provision` | Ordered steps run after first boot (`name`, `run`, `shell`, `user`, `env`, `timeout`) | none |
| `env` | Environment variables `exec` sets in the guest | none |
| `workdir` | Absolute guest directory `exec` runs in | the agent's own |
| `user` | Guest user `exec` runs as (Linux and macOS guests) | the agent's own |
| `secrets` | Named values `exec` reads from the host: `name` plus one of `from_env` or `from_file` | none |
| `ready` | Probe `up --wait` runs in the guest until it passes: `command` (argv), `interval`, `timeout`, `retries` | none |
| `stop_timeout` | How long `down` lets the guest shut down cleanly before forcing it off, such as `30s` | each driver's own |

### Ready probe

`up` returns once the guest agent answers, which is earlier than the guest is usable. `ready` says what usable means:

```yaml
ready:
  command: [systemctl, is-system-running, --wait]
  interval: 2s   # pause between attempts, default 2s
  timeout: 10s   # limit for one attempt, default 10s; a hung command counts as a failed attempt
  retries: 30    # failed attempts allowed before giving up, default 30
```

`command` is an argv run directly in the guest with the agent's own user and environment, not through a shell; write `[sh, -c, "..."]` to use one. `backroom up --wait` runs it until it exits 0. The probe never receives `secrets`, so an unset host variable or missing secret file does not affect it; `exec` and `run` still resolve them. After `retries` failed attempts it fails and prints the last exit code or error. Without `--wait`, `ready` is not run. Without a `ready` block, `--wait` returns once the guest agent answers.

### Secrets

A secret is a reference, never a value. `from_env` names a host environment variable and `from_file` a host file (a relative path is relative to the definition file; one trailing newline is dropped). `backroom exec` reads the value each time it runs and hands it to the guest command as the environment variable `name`. It is not written to the definition, to any file backroom keeps for the VM, to a log or to a command line. A missing variable or file fails `exec` and names it. `secrets[].name` must not also appear in `env`.

Precedence for one `exec`, lowest first: `env`, `secrets`, then `--env`. `--dir` and `--user` replace `workdir` and `user`.

Unknown fields are rejected so typos fail loudly. Run [`backroom config validate`](../cli/index.md) to check a file.

### Network

`network.mode` sets what network the guest gets.

```yaml
network:
  mode: none
```

- `nat` is the default and the behavior before the field existed: the guest reaches the outside world through NAT and the host reaches it only through `ports`.
- `none` gives the guest no network device, so it cannot reach anything, including the host. `exec`, `cp` and `screenshot` still work because the guest agent talks over a serial port or vsock, not the network. `ports` with `none` is a validation error.

Every driver except `container`, `utm` and `wsl2` enforces both modes; those three refuse `network.mode: none`: `qemu` leaves out the NIC, `vz` attaches no network device, and `hyperv` removes the VM's network adapter. On `hyperv`, `nat` means the host's `Default Switch` (a NAT switch) unless `BACKROOM_HYPERV_SWITCH` names another switch; that switch's own rules then apply. `wsl2` cannot enforce `none`: every WSL 2 distro shares one network, so `network.mode: none` is refused there with the `not_supported` error. Per-host allow-lists are not part of this field yet.

### Display

`display` sets the guest's virtual screen. Every field is optional.

```yaml
display:
  width: 1920
  height: 1080
  scale: 2
```

`width` and `height` are pixels and are set together. `scale` is the pixel density: `1` for a standard screen, `2` for a HiDPI one. Left out, each driver keeps its own default (1280x800 for Linux guests on `qemu` and `vz`, 1920x1080 at scale 2 for macOS guests).

A driver that cannot apply a setting rejects the definition when the VM is created, with the `not_supported` error, and `backroom doctor --config` reports it before that. It never ignores one it knows it cannot apply; whether the guest reads the size is covered below. `screenshot` and the `input` pointer coordinates use the screen's pixels, so they follow `width` and `height`.

| Driver and guest | `width` and `height` | `scale` |
| --- | --- | --- |
| `qemu`, Linux guest (amd64 or arm64) | yes | `1` only |
| `qemu`, Windows 11 ARM64 guest | not supported (the firmware picks the size of its fixed framebuffer) | `1` only |
| `vz`, macOS guest | yes | `1` or `2` |
| `vz`, Linux guest | yes | `1` only |
| `container`, `firecracker`, `wsl2` | not supported (no display) | `1` only |
| `hyperv` | yes (fixed video resolution) | `1` only |
| `virtualbox`, `vmware`, `utm`, `proxmox`, `libvirt` | not supported (the guest picks the size) | `1` only |

`scale: 1` is the natural density on every driver, so it is accepted everywhere. The size is fixed at `up`: changing `display` for an existing VM needs `down` and `up`. A guest still needs a display driver that reads the size: the Linux kernel's virtio-gpu driver does, and a guest without one keeps its own mode. A branch keeps the size of its source on `hyperv`.
