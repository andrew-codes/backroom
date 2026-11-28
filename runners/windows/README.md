# runners/windows

Definition of the custom Windows GitHub Actions runner used for Hyper-V backend tests. It builds a Windows Server template on Proxmox with Packer. The human runbook is [docs/runners/windows.md](../../docs/runners/windows.md). Read it before changing anything here.

## Layout

| Path | Purpose |
|---|---|
| `packer/windows-runner.pkr.hcl` | `proxmox-iso` build: q35, OVMF, CPU `host`, VirtIO, WinRM for provisioning |
| `packer/variables.pkr.hcl` | Every input. No secret or site value has a default. |
| `packer/answer/autounattend.xml.pkrtpl` | Answer file **template**. Packer renders it in memory at build time. |
| `packer/answer/bootstrap.ps1` | First-logon step: VirtIO drivers, guest agent, build-only WinRM |
| `scripts/Install-Tools.ps1` | Git and Go, each checksum-verified |
| `scripts/Install-Runner.ps1` | Non-admin `runner` account and the unregistered Actions runner |
| `scripts/Install-HyperV.ps1` | Hyper-V role and Hyper-V Administrators membership |
| `scripts/Test-ImageContents.ps1` | Fails the build if the image is incomplete |
| `scripts/Complete-Template.ps1`, `Lock-Clone.ps1` | Arm and run the first-boot lockdown of clones |
| `scripts/Start-BackroomRunner.ps1` | Runs one job from a JIT config |
| `scripts/Test-NestedHyperV.ps1` | The probe: does Hyper-V really work nested, with PASS/FAIL evidence |

Everything in `scripts/` is copied into the image at `C:\backroom\`.

## Rules for changes

- Never commit an ISO, image, product key, password, token, rendered answer file or JIT config. `.gitignore` here blocks the usual file types, but it is not a substitute for care.
- Secrets and site values come from `PKR_VAR_*` environment variables or an untracked `*.auto.pkrvars.hcl`. Do not add defaults for them.
- Keep scripts compatible with Windows PowerShell 5.1, the version on a fresh Windows Server.
- No runner registration, token or URL is baked into the image.
- A workflow that uses a self-hosted label may only be triggered by `push`, `workflow_dispatch` or `schedule`. See [docs/runners/security.md](../../docs/runners/security.md).
- The ephemeral controller and the Linux and macOS runners are later phases, out of scope here.

## Validate without a Proxmox host

Run from the repo root. None of this contacts Proxmox.

```sh
packer init runners/windows/packer
packer fmt -check -recursive runners/windows/packer
PKR_VAR_proxmox_url=https://pve.invalid:8006/api2/json PKR_VAR_proxmox_username='ci@pve!x' \
PKR_VAR_proxmox_token=x PKR_VAR_proxmox_node=n PKR_VAR_vm_storage_pool=p PKR_VAR_iso_storage_pool=i \
PKR_VAR_network_bridge=vmbr0 PKR_VAR_windows_iso_file=i:iso/w.iso PKR_VAR_virtio_iso_file=i:iso/v.iso \
PKR_VAR_windows_image_name=x PKR_VAR_build_password=x PKR_VAR_runner_password=x \
PKR_VAR_runner_version=0.0.0 PKR_VAR_go_version=0.0.0 PKR_VAR_git_version=0.0.0.windows.1 \
  packer validate runners/windows/packer
pwsh -NoProfile -Command "Invoke-ScriptAnalyzer -Path runners/windows -Recurse -Severity Warning,Error"
python3 -m unittest discover -s runners/tools
npx --yes markdownlint-cli2@0.24.2 --config runners/.markdownlint.jsonc "runners/**/*.md" "docs/runners/**/*.md"
```

The same checks run in `.github/workflows/runners.yml`.

## Not verified yet

Phase 0 exists to answer these on real hardware. The repo has not been built against a Proxmox host.

- Whether nested Hyper-V is stable on the AMD EPYC host with PVE 8.3.
- The `boot_command` key presses for the UEFI "press any key" prompt, and the VirtIO driver paths for your ISO.
- `run.cmd --jitconfig` against the pinned runner version.
