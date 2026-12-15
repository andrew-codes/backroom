---
title: Windows runner
order: 1
---

# Windows runner

The Hyper-V backend tests run on a GitHub-hosted Windows runner. The Proxmox recipe further down is an unused option, kept in case hosted nested virtualization stops working.

## Hosted: `windows-2025` (in use)

[`.github/workflows/hyperv.yml`](../../.github/workflows/hyperv.yml) has two jobs:

1. On `ubuntu-latest`, `make linux-amd64-hyperv-image` builds a Linux test image as a VHDX bundle and uploads it as a workflow artifact.
2. On `windows-2025`, the job downloads the bundle, sets `BACKROOM_E2E_HYPERV_IMAGE` and `BACKROOM_E2E_REQUIRE=1`, and runs `TestE2EHyperVGuestLifecycle`: it boots a Linux guest in Hyper-V and checks exec, screenshot and down. With `BACKROOM_E2E_REQUIRE=1` a missing image fails the job instead of skipping it.

It runs on pull requests that touch Hyper-V code, on push to main and by hand. It has no secrets and a read-only token, and the only artifact is the Linux test image, never a Windows image. A hosted Windows runner has 4 CPUs, 16 GB of memory and 14 GB of disk, and is new for every job. GitHub lists Hyper-V in the image but does not promise that nested guests start. If the test stops booting a guest there, read the job's "Show the Hyper-V state" step first.

This covers Linux guests only. Windows guests are tested by hand on a Windows machine with Hyper-V. Decision: `agent-docs/decisions/0048-hyperv-ci-on-hosted-windows.md`.

## Self-hosted option: Hyper-V in a Proxmox VM

Nothing here is needed while the hosted job works. A self-hosted job must follow [security.md](security.md), so it may not run on pull requests.

This option is **Phase 0**. It answers one question before anything else is built: **does Hyper-V actually work nested inside a Proxmox VM on an AMD Ryzen 9 9950X host?** There is no verified recipe for that CPU with PVE 9.3 and Windows Hyper-V, and Microsoft does not support Hyper-V on non-Microsoft hypervisors. So the plan is:

1. Build a Windows Server template with Packer (this repo defines it).
2. Run the probe inside one long-lived VM cloned from it, including a long soak.
3. Only if that is stable, move on to ephemeral clone-per-job runners (a later phase, not covered here).

Read [security.md](security.md) first. Windows images are never committed or distributed.

## What you get

The Packer template in `runners/windows/packer/` builds a Proxmox template with:

- Windows Server on q35 and UEFI (OVMF), CPU type `host`, VirtIO disk and network
- VirtIO drivers and the QEMU guest agent from the virtio-win ISO
- The Hyper-V role
- Git for Windows and the Go toolchain, each verified against an official checksum
- The GitHub Actions runner, unpacked and **not registered**
- A non-admin local `runner` account in the Hyper-V Administrators group
- `C:\backroom\` with the scripts, including the probe `Test-NestedHyperV.ps1`

## Prerequisites on Proxmox

These are things you check or change yourself. Nothing here is applied by the repo, and the build never touches your Proxmox host settings.

### On the host

Run these on the Proxmox host:

| Check | Command | Expected |
|---|---|---|
| CPU has AMD-V | `grep -c svm /proc/cpuinfo` | A number above 0. If 0, enable SVM in the BIOS. |
| Nested virtualization is on | `cat /sys/module/kvm_amd/parameters/nested` | `1` (AMD shows `1`, not `Y`) |
| Proxmox version | `pveversion` | 9.3.x is what the host runs today |

If nested is off, the standard change from the [Proxmox wiki](https://pve.proxmox.com/wiki/Nested_Virtualization) is `/etc/modprobe.d/kvm-amd.conf` containing `options kvm-amd nested=1`, then reload the module with all VMs stopped, or reboot. Newer kernels may already default it on, so check first.

If Windows 10 or newer guests blue screen at boot, the same wiki says to add `options kvm ignore_msrs=1`.

Your home-ops notes say host changes go through the `apps/pve` Ansible playbook, not by hand. Make this change there if it turns out to be needed.

Be aware that nested virtualization blocks live migration for the VM, and the wiki calls it unsuitable for production. That is fine for a single-host CI lab.

### API token

Packer needs a Proxmox API token, ideally for a dedicated user limited to a pool. The permissions the plugin needs are listed in the [Packer Proxmox plugin docs](https://developer.hashicorp.com/packer/integrations/hashicorp/proxmox/latest/components/builder/iso). Keep the token out of the repo, see [Build the template](#build-the-template).

### Storage and network

- Both ISOs (Windows Server and the [virtio-win ISO](https://pve.proxmox.com/wiki/Windows_VirtIO_Drivers)) must already be on Proxmox storage. Packer references them by volume ID such as `nas-iso:iso/virtio-win.iso`.
- `iso_storage_pool` must allow ISO content. Packer uploads a small answer-file ISO there. It contains the temporary build password, so after each build check that the storage no longer holds a `BKANSWER` ISO and delete it if it does.
- The VM bridge needs DHCP and outbound internet. The build downloads Git, Go and the runner from GitHub and go.dev.
- The machine running Packer must reach the VM on TCP 5985 (WinRM). Packer finds the VM's IP through the QEMU guest agent.
- The machine running Packer needs `xorriso`, `mkisofs` or `oscdimg` on its path to build the answer-file ISO. On macOS, `brew install xorriso`.

### The VM

The template already sets the starting-point values from the design report. Check them with `qm config <vmid>` on a clone.

| Setting | Value | Why |
|---|---|---|
| `cpu` | `host` | Passes AMD-V (SVM) through to the guest. Required for nested virtualization. |
| `machine` | `q35` | Modern chipset |
| `bios` | `ovmf` with an EFI disk | UEFI |
| `ostype` | `win11` | The Proxmox OS type for Windows 11, Server 2022 and Server 2025 |
| `scsihw` | `virtio-scsi-single` | VirtIO storage with an IO thread |
| `net0` | `virtio` | VirtIO network |
| `agent` | `1` | QEMU guest agent, how Packer and the controller reach the guest |
| `balloon` | `0` | Set this on the clone if you see freezes. Hyper-V does not coexist well with memory ballooning. This is a suggestion from general practice, not from a source we verified. |
| cores and memory | 4 cores, 16 GiB or more | The nested test VMs need headroom |

Leave VBS and Memory Integrity off. Only the Hyper-V role is installed.

#### If the guest freezes or fails the probe

Forum reports from AMD hosts describe VMs that freeze after minutes to hours with Hyper-V enabled. If the probe or the soak fails, try these on a clone, one at a time, and re-run the probe after each:

1. `cpu: host` (the default, already tried)
2. A named AMD model that matches the host generation (the Ryzen 9 9950X is Zen 5, so pick the newest model your node lists). List what your node supports with `pvesh get /nodes/<node>/capabilities/qemu/cpu`.
3. `qm set <vmid> --args '-cpu host,+svm,hv_passthrough'` or similar.

Do not use `hv-evmcs`, it is Intel only. If freezes continue, check the host BIOS C-state settings. Record which setting you used with the probe's JSON output so the result is reproducible.

## Build the template

All values reach Packer from the environment or an untracked variables file. Nothing below is committed.

### Variables

Set these as `PKR_VAR_<name>` environment variables, or in `runners/windows/packer/local.auto.pkrvars.hcl` (git-ignored). Secrets work best from a password manager, for example `op run --env-file=... -- packer build ...`.

| Variable | Notes |
|---|---|
| `proxmox_url`, `proxmox_username`, `proxmox_token`, `proxmox_node` | Proxmox API access. `proxmox_username` is the token ID such as `packer@pve!backroom`. |
| `proxmox_insecure_tls` | `true` only for a self-signed homelab certificate |
| `vm_storage_pool`, `iso_storage_pool`, `network_bridge` | Where the VM, the answer ISO and the NIC go |
| `windows_iso_file`, `virtio_iso_file` | Volume IDs of the ISOs already on Proxmox |
| `windows_iso_checksum`, `virtio_iso_checksum` | `sha256:<hex>`, recommended |
| `windows_image_name` | Image name inside `install.wim`. List it with `DISM /Get-WimInfo /WimFile:D:\sources\install.wim` against the mounted ISO. |
| `virtio_driver_dir` | `2k25` by default. Match your OS: `2k22`, `2k25`. |
| `windows_product_key` | Optional. Leave empty for an evaluation image. |
| `build_password` | **Random per build.** Temporary Administrator password. Use letters and digits, for example `openssl rand -hex 24`. |
| `runner_password` | Random password for the non-admin `runner` account, same advice |
| `runner_version`, `go_version`, `git_version` | Pinned versions, for example `2.338.2`, `1.25.4`, `2.52.0.windows.1`. Check the latest releases before you build. |
| `keep_administrator` | `true` only for the long-lived probe VM. The default locks the built-in Administrator on first boot of every clone. |
| `enable_hyperv` | `true` by default. Set `false` if the role cannot install yet, see [troubleshooting](#hyper-v-role-will-not-install). |

The remaining variables (`template_name`, `vm_id`, `vm_cores`, `vm_memory_mb`, `vm_disk_gb`, `vm_cpu_type`, locale and time zone) have defaults documented in `variables.pkr.hcl`.

### Validate and build

```sh
packer init runners/windows/packer
packer fmt -check -recursive runners/windows/packer
packer validate runners/windows/packer
packer build runners/windows/packer
```

`packer fmt` and `packer validate` need no Proxmox access. CI runs them with dummy values. `packer build` creates VMs on your Proxmox host, so run it only from your own machine with real values.

A build installs Windows, installs the VirtIO drivers and guest agent, runs the provisioning scripts, restarts once for Hyper-V, checks the image contents, and converts the VM to a template. Expect it to take 30 to 60 minutes.

### Windows licensing

An evaluation image is the no-cost way to start. The Server 2025 evaluation lasts 180 days and must be activated online within 10 days. A clone inherits the template's remaining days, so rebuild the template at least every 150 days. Check that Microsoft's evaluation terms allow CI use before relying on it. If you own a license, pass `windows_product_key` at build time. It is never baked into a file in the repo.

## Run the probe on one long-lived VM

This is the de-risking step. Do it before any controller work.

1. Build the template with `keep_administrator=true` and `template_name=backroom-windows-probe` so you can log in as Administrator with your `build_password`.
2. Full-clone it to one VM, start it, and open the Proxmox console. If you already have a Windows Server VM, you can skip the template: copy `runners/windows/scripts/Test-NestedHyperV.ps1` into it and install the Hyper-V role by hand. The probe has no other dependencies.
3. In an elevated PowerShell in the guest, run:

   ```powershell
   C:\backroom\Test-NestedHyperV.ps1
   ```

4. Read the output. Each check prints `[PASS]`, `[FAIL]` or `[WARN]` with its evidence, then a single `RESULT:` line. The exit code is 0 only when nothing failed.

   | Check | What it proves |
   |---|---|
   | hypervisor visible to guest | A hypervisor is visible to the guest. This is also true on a plain KVM guest, so it is not proof Hyper-V runs; vmms, Get-VMHost and the test VM are the real proof |
   | Hyper-V feature state | The role is installed |
   | hypervisorlaunchtype | The hypervisor starts at boot |
   | vmms service | The Hyper-V management service is running |
   | Get-VMHost | Hyper-V answers management calls |
   | test VM cycle | A tiny VM was created and started, stayed `Running`, and was removed |

   With `-SkipVmTest` the test VM cycle is skipped and the result reads "host checks passed, VM test skipped, nested Hyper-V not proven". Only a run with the test VM cycle proves nested Hyper-V.

   On failure the output includes recent Hyper-V error events, which usually name the cause.
5. Run the soak. The soak is what finds the intermittent freezes. Eight hours is the target, and each cycle takes about 40 seconds with a 30 second hold:

   ```powershell
   C:\backroom\Test-NestedHyperV.ps1 -Cycles 720 -HoldSeconds 30 -JsonPath C:\backroom\probe-soak.json
   ```

6. Keep the JSON output and the output of `qm config <vmid>` (it contains no secrets) as the record of what you tested. If the VM freezes or the probe fails, work down the list in [If the guest freezes or fails the probe](#if-the-guest-freezes-or-fails-the-probe).

The probe cleans up the test VM it creates, even when a check fails. If a cleanup warning appears, remove the VM it names with `Remove-VM -Force`.

### Hyper-V role will not install

If `Install-HyperV.ps1` fails during the build, Windows is telling you the guest does not see virtualization extensions. That points at nested virtualization on the host or the VM CPU type, so go back to [Prerequisites on Proxmox](#prerequisites-on-proxmox). To still get a template, build with `enable_hyperv=false`, then try `Install-WindowsFeature Hyper-V -IncludeManagementTools` inside a clone and read the message.

## Register the runner with a JIT config

The image holds an unregistered runner. A JIT (just-in-time) config is a single-use blob that registers the runner for exactly one job and removes it afterwards, so no long-lived registration token ever sits on the VM.

1. Generate a config right before you need it. You need admin access to the repo through `gh`:

   ```sh
   gh api -X POST repos/andrew-codes/backroom/actions/runners/generate-jitconfig \
     -f name=bk-windows-probe-1 \
     -F runner_group_id=1 \
     -f 'labels[]=self-hosted' \
     -f 'labels[]=windows' \
     -f 'labels[]=backroom-windows-hyperv' \
     -f work_folder='C:\runner-work' \
     --jq .encoded_jit_config > jitconfig.txt
   ```

   Treat `jitconfig.txt` as a secret and delete it after use. It is single-use and short-lived, but never commit it or paste it into an issue.
2. In the VM, sign in as the `runner` user. Put the config in a file and start the runner:

   ```powershell
   C:\backroom\Start-BackroomRunner.ps1 -JitConfigFile C:\Users\runner\jitconfig.txt
   ```

   The runner registers, takes one job, runs it and exits. Delete the file afterwards.
3. Queue a job that targets it. Only trusted triggers may use this label, see [security.md](security.md):

   ```yaml
   on:
     push:
       branches: [main]
     workflow_dispatch:

   jobs:
     hyperv:
       runs-on: [self-hosted, windows, backroom-windows-hyperv]
       permissions:
         contents: read
       steps:
         - uses: actions/checkout@<pinned sha>
         - run: go test ./...
   ```

   Never put this job in a workflow with a trigger other than `push`, `workflow_dispatch` or `schedule`. CI fails if you do.

Because a JIT runner takes one job, the long-lived probe VM needs a fresh config for each job, and its state accumulates between jobs. That is acceptable for the Phase 0 probe only. The clone-per-job controller is a later phase.

## Security rules

The full rules are in [security.md](security.md). The short version for this runner:

- Self-hosted jobs run only on `push` to protected branches, `workflow_dispatch` and `schedule`, never on fork pull requests.
- The runner account is not an administrator and holds no secrets.
- The VM sits on an isolated network with no route to the LAN or the Proxmox API.
- Images, ISOs, keys, passwords and tokens are never committed or distributed.
