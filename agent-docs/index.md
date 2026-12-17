# Agent docs index

Audience: coding agents. Humans read `docs/`. Do not duplicate between the two; link by file path from here only.

- [architecture.md](architecture.md) - package responsibilities and invariants
- [workflows.md](workflows.md) - exact steps for common changes
- [runners.md](runners.md) - custom CI runner definitions under `runners/`, invariants and validation
- [../installable_skills/](../installable_skills/README.md) - guides for agents that USE backroom; keep them in step with CLI changes (decision 0020)
- [local-checks.md](local-checks.md) - `make codeql`, the changed-files checks and `.no-mistakes.yaml`
- [decisions/](decisions/) - settled choices; do not reopen without the captain. Start with 0005 (Linux driver, guest channel), 0006 (image bundles), 0007 (Hyper-V driver), 0008 (per-guest backend, Windows on macOS), 0009 (macOS driver), 0010 (Linux guests on vz), 0011 (exec defaults and secrets), 0012 (qemu mounts, provision, cp, arm64 Linux), 0013 (streaming exec), 0014 (provision shell and user, port ranges, mount mode and `$VAR`), 0015 (ready probe, stop_timeout), 0016 (exec stdin and TTY), 0017 (snapshots, restore, branches), 0018 (input verb, no-host-focus check), 0019 (network mode), 0020 (installable skills folder), 0021 (Apple container driver, Linux guests on macOS), 0022 (doctor --config checks the definition), 0023 (smolvm driver evaluated, not shipped), 0024 (ConPTY terminals in Windows guests), 0025 (idempotent up, probe without secrets), 0026 (Firecracker driver), 0027 (VirtualBox and VMware drivers), 0028 (WSL 2 driver), 0029 (pause, resume and display), 0030 (UTM driver), 0031 (disk-backed arm64 Linux image), 0032 (registry images), 0033 (remote driver: Proxmox and libvirt), 0034 (Proxmox screenshot and input over the VNC websocket), 0035 (amd64 disk image, kernel-only boot on libvirt, why not Proxmox) 0036 (remote Windows 11 amd64 and arm64 guests) 0037 (remote ports through the agent channel, reap by vmid) 0038 (pause to disk) 0039 (Proxmox disk delivery as an OVA) 0040 (Proxmox serial relay banner, lagging names) 0041 (TOON output for agents, JSON for programs) 0042 (no TPM for Windows arm64 under hvf) 0043 (Windows agent opens its port overlapped) 0044 (`up` and `run` roll back a created VM whose start failed before boot) 0045 (down --keep) 0046 (Windows agent writes COM1 in 8 byte chunks) 0047 (qemu runs Windows amd64, supersedes the qemu part of 0036), 0048 (Hyper-V CI on GitHub-hosted Windows, supersedes the CI line of 0007), 0049 (Hyper-V cp over the guest agent), 0050 (wsl2 sets WSL's first-use flag so no welcome window opens), 0051 (Windows hosts forward piped stdin; Hyper-V opens the COM pipe overlapped and sends stdin one frame at a time), 0052 (the guest agent drops the staging file of a transfer that stops early) and 0053 (every driver applies or refuses `display` and a copy mount's `owner`)

## Rules

- Keep entries terse and imperative. State the command, not the theory.
- When a decision changes, add a new numbered record that supersedes the old one. Do not edit history.
- Update `docs/` for user-facing changes and this tree for agent-facing changes in the same commit.
