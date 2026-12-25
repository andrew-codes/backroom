# CI runners

Hyper-V tests run on GitHub-hosted `windows-2025` (decision 0048); the custom runner definitions in `runners/` are an unused option kept for the day hosted nested virtualization stops working. Custom runner definitions live in `runners/`. Human runbook: `docs/runners/windows.md`. Security rules: `docs/runners/security.md`. Read both before changing anything under `runners/` or any workflow that uses a self-hosted label.

## Layout

- `runners/windows/packer/` - Packer `proxmox-iso` template. `answer/autounattend.xml.pkrtpl` is a template rendered in memory; never commit a rendered answer file.
- `runners/windows/scripts/` - PowerShell copied into the image at `C:\backroom\`. `Test-NestedHyperV.ps1` is the nested virtualization probe.
- `runners/tools/` - `check_self_hosted_workflows.py` and its tests. Enforces the fork-PR rule.
- `.github/workflows/runners.yml` - hosted-only checks: policy lint, `packer fmt` and `validate` with dummy values, PSScriptAnalyzer.

## Invariants

- Never commit an ISO, image, product key, password, token, rendered answer file or JIT config. Secrets come from `PKR_VAR_*` or an untracked `*.auto.pkrvars.hcl`. Do not give them defaults.
- No runner registration, token or URL is baked into an image.
- A workflow with a self-hosted job may only use the triggers `push`, `workflow_dispatch` and `schedule`. `make runners-policy` fails otherwise. Add new runner labels to `SELF_HOSTED_LABELS` in the checker. Today no workflow has a self-hosted job.
- `hyperv.yml` has no self-hosted job and may run on `pull_request`. It holds no secrets, and the only artifact it makes is the Linux test image. Never upload a Windows image there.
- Keep PowerShell compatible with Windows PowerShell 5.1.
- Ephemeral controller and Linux runners are later phases. The Apple Virtualization tests run by hand on an Apple silicon Mac, not on a runner (`agent-docs/workflows.md`).

## Validate a runner change

Without a Proxmox host. Never run `packer build` or contact Proxmox from CI or an agent session.

1. `make runners-policy` (needs `pyyaml`)
2. `packer init runners/windows/packer && packer fmt -check -recursive runners/windows/packer`
3. `packer validate runners/windows/packer` with dummy `PKR_VAR_*` values; the full list is the `env` block of the `windows-image` job in `runners.yml`
4. `pwsh -NoProfile -Command "Invoke-ScriptAnalyzer -Path runners/windows -Recurse -Severity Warning,Error"` must print nothing
5. `make docs-lint`

## Not verified on real hardware

Nested Hyper-V stability on the Ryzen 9 9950X host with PVE 9.3, the UEFI `boot_command` key presses, VirtIO driver paths for the ISO in use, and `run.cmd --jitconfig` on the pinned runner version. Phase 0 exists to answer these.
