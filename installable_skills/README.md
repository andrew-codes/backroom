# Installable agent guides for backroom

These guides teach a coding agent how to use backroom, the CLI that defines and controls ephemeral local VMs. They are for agents that run backroom, not for people changing backroom itself. Contributors read `agent-docs/`. Humans read `docs/`.

## Start here

| I want to... | Guide | Runnable skill |
| --- | --- | --- |
| Run and drive a desktop app in a throwaway guest without taking my focus | [test-desktop-app](test-desktop-app/README.md) | [SKILL.md](test-desktop-app/SKILL.md) |
| Run several guests at once and keep them from colliding | [parallel-guests](parallel-guests/README.md) | [SKILL.md](parallel-guests/SKILL.md) |
| Delete every guest and snapshot, and stop leaks | [teardown](teardown/README.md) | [SKILL.md](teardown/SKILL.md) |
| Write or fix a `backroom.yaml` | [author-config](author-config/README.md) | [SKILL.md](author-config/SKILL.md) |

An index for language models is in [`llms.txt`](../llms.txt).

## Install

Each folder is self-contained. Copy the ones you want into your agent's skills directory, for example:

```sh
cp -R installable_skills/test-desktop-app ~/.claude/skills/backroom-test-desktop-app
```

Each `SKILL.md` has `name` and `description` front matter, so any agent that reads that format can load it.

## What works today

| Host | Guests | Backend |
| --- | --- | --- |
| macOS, Apple silicon | macOS, arm64 Linux | Apple Virtualization (`vz`, the default) |
| macOS, Apple silicon | arm64 Linux, Windows 11 ARM64 | QEMU (`backend: qemu`) |
| macOS, Apple silicon | Linux that boots its disk under UEFI | UTM (`backend: utm`, not yet run against a real UTM) |
| Linux | amd64 and arm64 Linux | QEMU |
| Windows | Windows and Linux, x86-64 | Hyper-V |
| Windows | Linux, host architecture | WSL 2 (`backend: wsl2`), headless with no display: no `screenshot` or `input` |

Known limits: backroom ships no images (you build or import them); `cp` works only on the `qemu` backend; at most two macOS guests run at once; Hyper-V input, snapshots and share mounts have not been run against a real Windows host. The guides were run live on an Apple silicon Mac against the image from `make linux-arm64-disk-image`: on `vz`, an X11 desktop session and the three parallel-guests patterns; on `qemu`, a screenshot of the X session and state across snapshot, restore and branch. The repeatable check is the Go tests `TestVZLinuxDiskIntegration` and `TestE2EArm64DiskImageStateOnQEMU`, which skip without their image variable. The rest comes from `docs/`.

## Every guide starts the same way

Run `backroom doctor` first. It changes nothing and exits 0 when at least one backend is ready. Use `--output json` for anything you parse, and read `exit_code` from `exec` and `run` results.
