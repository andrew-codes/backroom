# Installable agent guides for backroom

These guides teach a coding agent how to use backroom, the CLI that defines and controls ephemeral local VMs. They are for agents that run backroom, not for people changing backroom itself. Contributors read `agent-docs/`. Humans read `docs/`.

## Start here

| I want to... | Guide | Skill file |
| --- | --- | --- |
| Run and drive a desktop app in a throwaway guest without taking my focus | `test-desktop-app` | [SKILL.md](test-desktop-app/SKILL.md) |
| Run several guests at once and keep them from colliding | `parallel-guests` | [SKILL.md](parallel-guests/SKILL.md) |
| Delete every guest and snapshot, and stop leaks | `teardown` | [SKILL.md](teardown/SKILL.md) |
| Write or fix a `backroom.yaml` | `author-config` | [SKILL.md](author-config/SKILL.md) |

An index for language models is in [`llms.txt`](../llms.txt).

## Install

Each folder is one self-contained skill: only that folder is copied when you install it, so a `SKILL.md` never points at a file outside its own folder. Install them with the [`skills`](https://github.com/vercel-labs/skills) package:

```sh
npx skills add andrew-codes/backroom --skill backroom-test-desktop-app
```

Run `npx skills add andrew-codes/backroom --list` to see all four (`backroom-test-desktop-app`, `backroom-parallel-guests`, `backroom-teardown`, `backroom-author-config`). Or copy a folder by hand:

```sh
cp -R installable_skills/test-desktop-app ~/.claude/skills/backroom-test-desktop-app
```

Each `SKILL.md` has `name` and `description` front matter, so any agent that reads that format can load it. The Verified on table below is the repo-level record of verification for these guides. Which hosts, guests and backends work, the known limits and what differs on a Windows guest are in [What works today](../docs/status/index.md).

## Verified on

Each row is one guide on one host and guest. Only a pasted run of `scripts/verify-guides-windows.sh` (or a live run) moves a row off `not yet verified`. No Windows row is fully verified: each lists the steps the script skips, with the reason (`verified except:` when every other check passed, `partial:` with counts otherwise).

| Guide | Host | Guest | Backend | Result | Date | backroom version |
| --- | --- | --- | --- | --- | --- | --- |
| test-desktop-app | macOS, Apple silicon | Windows 11 ARM64 (10.0.26300.9457, `images/windows-arm64`) | `qemu` | verified except: `input type` and `click` (not verified, they change the guest app) and `xcalc`, `runuser`, `mount -t virtiofs` (Unix-only); every other check passed, including `input key shift+home` | 2026-12-02 | - |
| parallel-guests | macOS, Apple silicon | Windows 11 ARM64 (10.0.26300.9457, `images/windows-arm64`) | `qemu` | partial: 4 passed, 0 failed, 1 skipped, not verified (`snapshot create`, `branch`, `restore` stop the guest) | 2026-12-01 | - |
| teardown | macOS, Apple silicon | Windows 11 ARM64 (10.0.26300.9457, `images/windows-arm64`) | `qemu` | partial: 3 passed, 0 failed, 1 skipped, not verified (`down <name>`, `snapshot rm`, `reap` delete the guest or its snapshots) | 2026-12-01 | - |
| author-config | macOS, Apple silicon | Windows 11 ARM64 (10.0.26300.9457, `images/windows-arm64`) | `qemu` | verified except: `provision` with `shell: cmd` or `powershell`, and `mount` mode, `ports`, `display`, `ready` (not verified, they need a new VM definition); every other check passed, including `exec --env` and `exec --dir` | 2026-12-02 | - |

The `backroom version` was not recorded in the pasted output. The test-desktop-app and author-config rows are from a rerun of `scripts/verify-guides-windows.sh -c backroom.yaml win-test` on the Apple silicon Mac (QEMU, hvf) against Windows 10.0.26300.9457, dated 2026-12-02 (UTC; the run was the evening of 2026-12-01 EST). The captain reported that all checks passed; the earlier `input key`, `exec --env` and `exec --dir` failures now pass. The parallel-guests and teardown rows are from the 2026-12-01 run.

To record a run, replace `not yet verified` with `pass`, or `fail: <step>` with the failing step, and fill the date and `backroom version`. Add a row per new host, guest and backend (macOS guests and Hyper-V are still unrun). A `SKIP` in the script output is not a pass: write the skipped steps in the Result cell.

### Check a Windows guest

Run this on the host, after `backroom up` has booted the guest (here `win-test`):

```sh
scripts/verify-guides-windows.sh -b bin/backroom -c backroom.yaml win-test
```

It runs the Windows-applicable commands of every guide and prints `PASS`, `FAIL` or `SKIP` per step and per guide. It never stops or deletes the guest, and it removes its scratch directory. Leave `-c` out to skip the host-side `config validate`, `doctor --config` and the `run` check (which boots a second guest).

## Every guide starts the same way

Run `backroom doctor` first. It changes nothing and exits 0 when at least one backend is ready. Use `--output toon` for anything you parse, and read `exit_code` from `exec` and `run` results.
