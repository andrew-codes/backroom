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

Change rules and validation steps for agents are in the agent docs (`agent-docs/runners.md`). The runner security rules are in [docs/runners/security.md](../../docs/runners/security.md).
