---
name: backroom-parallel-guests
description: Use when you need several backroom VMs at once - parallel test runs, fan-out over one prepared disk, or many throwaway one-shot commands - without name collisions, port clashes or leaked guests.
---

# Run several guests in parallel

Three patterns, from simplest to most flexible. The repo's disk-backed image (`make linux-arm64-disk-image`) keeps guest state across snapshot, restore and branch.

## Which backend and guest

| Host | Guest | Backend | Parallel notes |
| --- | --- | --- | --- |
| macOS (Apple silicon) | arm64 Linux | `vz` (default) | no guest limit besides RAM and CPU. Three at once verified |
| macOS (Apple silicon) | macOS | `vz` | at most two macOS guests at once (Apple's limit) |
| macOS (Apple silicon) | arm64 Linux, Windows 11 ARM64 | `qemu` | each VM is its own process |
| macOS 26 (Apple silicon) | Linux from an OCI image | `container` | one lightweight VM per container. Not run live for this guide |
| Linux | amd64, arm64 Linux | `qemu` | KVM when `/dev/kvm` is readable, else slow software emulation |
| Linux with KVM | Linux of the host's architecture | `firecracker` | one microVM process per guest and a tap and /30 subnet each, so guests run side by side; headless. Project docs only, not run live here |
| Windows | Windows, Linux x86-64 | `hyperv` | needs an elevated session. Not run live for this guide |
| Windows | Linux | `wsl2` | guests share one VM and kernel; a snapshot or branch is a full copy. Not run live for this guide |

The image from `make linux-arm64-disk-image` is checked by the Go tests `TestVZLinuxDiskIntegration` and `TestE2EArm64DiskImageStateOnQEMU`, which assert that a file written before a snapshot survives restore and branch and that later writes do not. They skip without their image variable. The three patterns themselves were not re-run on that image. Others come from the project docs.

## On a Windows guest

Verified live on a Windows guest on 2026-12-01 for these steps (see Verified on at the end of this guide): `up <name>` on a running guest, `ls`, and `run` with its exit code and its guest deleted afterwards. Not verified: `snapshot create`, `branch` and `restore`, because they stop the guest. Replace the shell in the examples with `cmd /c ...` or `powershell -NoProfile -Command ...` (for example `backroom run -- cmd /c exit 7`). `run`, `snapshot`, `branch` and `restore` are not Unix-specific. `sync`, `make` and `./script` steps are. `branch` on a Windows image shares the machine SID and computer name with its source.

## Prerequisites

1. `backroom doctor --config backroom.yaml` exits 0.
2. The image is imported (`backroom image ls`).
3. Every host environment variable named by `secrets[].from_env` is exported, in every process that runs `exec` or `run`. `run` resolves secrets before it runs the command; with the variable unset `run` fails with `resolve secrets: secret NAME: host environment variable X is not set`. `up --wait` does not need them.

## Pattern 1: many one-shot commands with `run`

`run` creates a VM named `<name>-run-<6 hex>`, runs one command, deletes the VM, and exits with the command's code. Names never collide, so start them concurrently:

```sh
for i in 1 2 3; do
  ( backroom --output toon run -- sh -c "make test SHARD=$i" > "out$i.toon" ) &
done
wait
```

Each `out$i.toon` is a TOON document with the same keys as `{"name": "...-run-ab12cd", "exit_code": N, "stdout": ..., "stderr": ...}`. Read `exit_code`; the shell status of the subshell is the same number. Verified: three parallel runs returned exit 1, 2 and 3 with their own output, and `backroom ls` showed no guests afterwards.

- The VM is deleted whether the command passes, fails or you press Ctrl-C (exit 130).
- `--keep` skips the delete and prints `kept <vm>; remove it with: backroom down <vm>` on stderr. Only use it to inspect a failure, then `down` it.
- Cap the fan-out. Each guest takes its own memory and CPUs from the definition's `resources`.

## Pattern 2: one prepared disk, many guests (snapshot and branch)

Do the slow setup once, then copy-on-write copies are instant and cost disk only for what each writes.

```sh
backroom up --wait
backroom exec base -- ./install-deps.sh
backroom snapshot create ready --stop       # stops (powers off) and saves the disk
backroom branch w1 base --stop              # new VM "w1" from base's disk, stopped
backroom branch w2 base --stop
backroom up w1 & backroom up w2 & wait      # `up <name>` starts an existing VM, never creates
backroom exec w1 -- ./run-shard 1 &
backroom exec w2 -- ./run-shard 2 &
wait
```

Rules:

- The source VM must be stopped. A running VM fails with code `running` unless you pass `--stop`, which powers it off like pulling the plug (no flush). Run `sync` in the guest first if that matters.
- `branch <new> [source]`: the source defaults to the definition's VM. A branch keeps the source's resources, mounts and exec defaults, and gets none of its snapshots and none of its `ports` forwards, so branches never fight over host ports. Verified.
- `restore <snapshot> [vm]` puts the disk back and leaves the VM stopped; run `up <vm>` after. A snapshot belongs to the VM it was taken on, so `restore base lx1-b` fails with `snapshot not found` when `base` was made on another VM.
- Snapshots hold the disk only, never memory or processes. A branch boots fresh.
- Branches share hostname, machine id and SSH host keys with the source. Regenerate what must be unique before running them on one network.
- A disk-less image (such as the repo's minimal arm64 Linux image, which runs from an initramfs) keeps nothing across snapshot and restore. Use an image with a real disk when you need state to persist, such as the repo's `make linux-arm64-disk-image`. The Go tests on that image assert that a file written before `snapshot create` is in the branch and that `restore` drops later writes.

## Pattern 3: separate definitions

Give each guest its own file and `name`, and pass it with `-c`:

```sh
backroom -c a.yaml up --wait
backroom -c b.yaml up --wait
backroom exec a -- ...
backroom exec b -- ...
```

Rules: names are unique across the state directory, host `ports` must not overlap for the same protocol, and `up` on an already running VM is a no-op that exits 0, so it is safe to repeat.

## Watch the whole fleet

```sh
backroom --output toon ls
```

prints `{"vms": [{"vm": {"id", "name"}, "state": "created|running|stopped"}]}`. `ls` finds the VMs of every backend.

## Always clean up

Run `down` for every guest you started, in a trap so a failure cannot skip it (see the `teardown` guide):

```sh
trap 'for v in w1 w2; do backroom down "$v" >/dev/null 2>&1; done' EXIT INT TERM
```

## Common failures

| Symptom | Fix |
| --- | --- |
| `branch` fails with code `running` | add `--stop`, or `down`/stop the source first |
| `snapshot create` fails `exists` | pick another name or `snapshot rm` it first |
| host port already in use | change `ports[].host` for one definition (branches drop forwards) |
| a macOS guest will not start | two macOS guests already run (Apple's limit) |
| runs fail `host environment variable ... is not set` | export it before launching |

## Verified on

This is the verification status of this guide. Only a pasted run of the check script (or a live run) moves a row off `not yet verified`; a skipped step is not a pass.

| Host | Guest | Backend | Result | Date | backroom version |
| --- | --- | --- | --- | --- | --- |
| macOS, Apple silicon | Windows 11 ARM64 (10.0.26300.9457, `images/windows-arm64`) | `qemu` | partial: 4 passed, 0 failed, 1 skipped, not verified (`snapshot create`, `branch`, `restore` stop the guest) | 2026-12-01 | - |
