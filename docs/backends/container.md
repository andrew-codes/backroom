---
title: Linux guests with Apple's container tool
order: 3
---

# Linux guests with Apple's container tool

The `container` backend runs a Linux guest as a container of [Apple's `container` tool](https://github.com/apple/container). The tool is built on Apple's Containerization framework: every container is its own lightweight virtual machine with its own kernel, started in well under a second, from an ordinary OCI image such as `docker.io/library/ubuntu:24.04`. It is a lighter option than a full [`vz` Linux guest](linux-on-macos.md): there is no disk image to import and nothing to boot or build.

Pick it per guest with `backend: container`:

```yaml
version: 1
name: dev
backend: container
image:
  name: docker.io/library/ubuntu
  tag: "24.04"
resources:
  cpus: 2
  memory: 2GiB
```

## Requirements

- An Apple silicon Mac on macOS 26 or newer.
- Apple's `container` tool on `PATH`. Download the signed installer from the [releases page](https://github.com/apple/container/releases), run it, then start its services once with `container system start`. backroom never installs it for you. Set `BACKROOM_CONTAINER` to the path of the tool to use one that is not on `PATH`.
- Check it with `backroom doctor` (the `container` entry) or `backroom doctor --config backroom.yaml`, which also says why this definition cannot run.

## The image is an OCI reference

`image.name` and `image.tag` (or `digest`) are a reference the container tool pulls on first use, so there is nothing to `backroom image import`. The reference keeps the definition free of image contents like every other backend. The guest is arm64 Linux. `backroom image pull` is not used by this backend.

The image's own command is not run. backroom starts the container with a small idle process (`tail -f /dev/null` under an init that forwards signals), because most base images' default command is a shell that would exit at once and stop the VM. Start services with `provision` steps or `exec`.

## What works

| Command | Behavior |
| --- | --- |
| `up` | creates the container on first use, starts it, then copies copy mounts and runs `provision` steps once (a failure stops the container and the next `up` repeats that part) |
| `down` | stops the container, then removes it, its snapshot images and its record. With `stop_timeout` the guest gets that long (whole seconds, at least one) to exit after `SIGTERM`; without it the container is killed at once, with no `SIGTERM` and no grace |
| `status`, `ls` | state. With `--output json` or `toon` it also gives the guest's IPv4 address (`addr`) while running. `created` means never started. A container the tool lost outside backroom reads as `unknown` and can still be removed with `down` |
| `exec` | streams output as the guest produces it, with `-i` stdin, `-t` terminal (resize follows your window), `--env`, `--dir`, `--user`, `env`, `secrets`, `workdir` and `user` from the definition, and the command's exit code. Values go to the tool in a private temporary file, never on its command line |
| `cp` | files and directories, both ways, through the tool's own copy. The destination rules are those of `cp -r` described in the [CLI reference](../cli/index.md#cp). The VM must be running |
| `snapshot`, `restore`, `branch` | filesystem images made with `container commit`. The VM must be stopped. See below |
| `mounts` | `mode: share` is a bind mount (`virtiofs`) of the host directory, `readonly` honoured. `mode: copy` copies once on first start, merged into `target`, with `owner` applied by `chown -R` |
| `ports` | `127.0.0.1:<host>` published to the guest port, TCP and UDP, ranges one forward per port |
| `provision`, `ready`, `env`, `workdir`, `user`, `secrets` | as on the other backends. Provision steps are `sh`, `bash` or `powershell` (run with `pwsh`) and run as root unless the step names a `user` |
| `resources` | `cpus` and `memory`. `disk` is not applied: the tool sizes the container's filesystem itself |

Snapshots hold the filesystem only, never memory or processes, like every backend. `snapshot create` commits the stopped container to an image named `backroom.local/<vm>:snap-<name>`; `restore` removes the container and builds it again from that image with the same resources, mounts and ports, so every write since is gone and the snapshot stays. A snapshot taken before the first start restores to a VM whose copy mounts and provision steps run again on the next `up`. `branch` commits the stopped source to `backroom.local/<new>:base` and creates the new VM from it, already provisioned. A branch does not get the source's `ports`. Deleting a VM deletes the images it made.

## What is not supported

These fail with a typed error, never a silent no-op. The first group fails with `not_supported` (in `--output toon` or `--output json`, exit code 1):

- `screenshot` and `input`. A container has no display, keyboard or pointer, only processes. Use `exec` to inspect the guest. There is nothing that could take host focus, so the no-host-focus check does not apply.
- `network.mode: none`. The tool always attaches a network; `up` refuses the definition and `doctor --config` reports it. Use `nat`, or the `vz` or `qemu` backend.
- `pause`, `resume`, `pause --save`, `down --keep` and a `display` size or scale of 2 (see [Pause, resume and display](pause-display.md)).

The second group is refused when the definition is read, with the error code `error`, and `up` reports it:

- A Windows or macOS guest, a Windows path as a mount target, a `provision` shell other than `sh`, `bash` and `powershell`, and environment values with a line break in them (the tool's env file cannot hold one).

An amd64 image is not refused in advance: backroom does not check the architecture, so `up` starts the container and the tool reports its own error.

Because a container shares a lightweight VM with the tool's runtime, not a full machine, things that need a real boot do not apply: no systemd, no `reboot`, no kernel modules of your own.

## How it works

backroom runs the tool as a subprocess (`container create`, `start`, `stop`, `exec`, `copy`, `commit`, `inspect`, `list`). It does not link the Containerization framework and ships no helper binary, so the tool is the only thing to install and upgrading it needs no new backroom build. Each backroom VM is one container named like the VM, labelled `backroom.vm`. What the tool does not hold (exec defaults, provision steps, copy mounts, snapshots) is a record at `<state dir>/container/<name>/spec.json`. A container the tool has that backroom did not create is never listed or touched, and a `name` that collides with one is refused. The state directory is `$BACKROOM_HOME`, else `~/Library/Application Support/backroom`.

## Verify it on your Mac

Everything above was exercised end to end against a stand-in for the tool, because the project's author had no installed `container` tool to hand when this was written. These commands run the real thing; each should behave as described:

```sh
backroom doctor                      # the container entry is ready
backroom doctor --config backroom.yaml
backroom up                          # first run pulls the image
backroom exec dev -- uname -a        # a Linux kernel, aarch64
echo hi | backroom exec dev -- cat   # hi
backroom exec -t dev -- sh           # a prompt; resize the window, run `stty size`
backroom cp ./README.md dev:/tmp/    # then: backroom cp dev:/tmp/README.md ./copy.md
backroom snapshot create base dev --stop
backroom up && backroom exec dev -- touch /tmp/x
backroom restore base dev --stop && backroom up && backroom exec dev -- ls /tmp/x   # no such file
backroom branch twin dev --stop && backroom up twin
backroom screenshot dev              # not_supported, exit 1
backroom down twin && backroom down dev
```

The details that depend on the tool's output (`container inspect` JSON, exit codes and `container copy` into an existing directory) are the ones to watch. Report anything different as an issue.
