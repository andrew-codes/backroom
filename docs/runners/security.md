---
title: Runner security rules
order: 2
---

# Runner security rules

The Hyper-V test needs no self-hosted runner. It runs on GitHub-hosted `windows-2025`, so it may run on pull requests, with no secrets and `contents: read`. Its Linux job passes the Linux test image to the Windows job as a workflow artifact; that is the only artifact it may make. The rules below apply to any self-hosted runner, such as the Proxmox option in [windows.md](windows.md#self-hosted-option-hyper-v-in-a-proxmox-vm) or a future Mac runner.

Backroom is a public repository. GitHub says self-hosted runners should almost never be used on public repositories, because anyone who can fork the repo and open a pull request may be able to run code on the runner. We keep the repo public, so these rules are what make self-hosted runners safe enough.

## The rules

1. **Self-hosted jobs never run on fork pull requests.** A workflow that has a self-hosted job may use only these triggers:
   - `push` to protected branches (`main`, release branches)
   - `workflow_dispatch` started by a maintainer
   - `schedule`

   Any other trigger (`pull_request`, `pull_request_target`, `workflow_call`, `workflow_run`, `issue_comment`, `issues`, and so on) can be reached by fork activity. Maintainer-triggered runs use `workflow_dispatch`.

   Every fork pull request is handled by GitHub-hosted jobs only.
2. **Fork approval is required for all outside contributors.** Verify it any time with:

   ```sh
   gh api repos/andrew-codes/backroom/actions/permissions/fork-pr-contributor-approval
   ```

   The answer must be `{"approval_policy":"all_external_contributors"}`. To set it (repo admin only):

   ```sh
   gh api -X PUT repos/andrew-codes/backroom/actions/permissions/fork-pr-contributor-approval \
     -f approval_policy=all_external_contributors
   ```

   Approval alone does not make a self-hosted runner safe. It is a second layer behind rule 1.
3. **Never use `pull_request_target` with a self-hosted runner**, and never check out pull request code in a `pull_request_target` workflow that has secrets or write access.
4. **Ephemeral runners only.** Every job gets a fresh machine and a single-use JIT runner config. No machine is reused between jobs.
5. **No secrets on self-hosted runners.** Self-hosted jobs use no repository secrets. Workflows set `permissions: contents: read` by default. The credentials that create runners live only with whatever creates them (you, or the controller in a later phase).
6. **Isolated network.** Runner VMs sit on a dedicated bridge or VLAN with egress to GitHub and package sources only. No route to the LAN, network storage, home automation, the Kubernetes API or the Proxmox API.
7. **Pin Actions to commit SHAs** in every workflow, and keep the runner image minimal.

## Enforced by CI

The `runners` workflow runs `runners/tools/check_self_hosted_workflows.py` on every pull request that changes a workflow, `runners/` or `docs/runners/`. It fails when a workflow with any trigger other than `push`, `workflow_dispatch` or `schedule` has a job that:

- uses `self-hosted` or one of backroom's own runner labels in `runs-on`
- uses a runner group in `runs-on`
- uses a `${{ ... }}` expression in `runs-on`, because that cannot be proven to be a hosted runner. The exception is `${{ matrix.<key> }}` with literal values in the job's own matrix, such as the OS matrix in `ci.yml`. Each value is checked as if it were written directly.

If you add a new runner label, add it to `SELF_HOSTED_LABELS` in that script. Run the checks locally with:

```sh
python3 -m pip install pyyaml
make runners-policy
```

The lint catches a maintainer mistake, such as `runs-on: self-hosted` in a `pull_request` workflow. It does not replace review. Changes to `.github/workflows/` and `runners/` deserve a careful look from a maintainer, and a `CODEOWNERS` entry for those paths is a good follow-up.

## Images are never committed or distributed

Windows images are licensed software. This repo publishes the recipe only.

- Never commit an ISO, VHD/VHDX, WIM, qcow2, Proxmox backup, a rendered `autounattend.xml`, a product key, a password or a token. `runners/windows/.gitignore` blocks the common file types.
- Never upload a built Windows image or template anywhere, and never attach one to a release or a workflow artifact. The one exception is the Linux test image that `hyperv.yml` passes between its own jobs: it holds Debian and the backroom agent, no Windows software, and expires after a day.
- ISOs stay on your Proxmox storage. Keys and passwords reach Packer through environment variables at build time.
- Secrets that leak into git history are compromised. Rotate them rather than rewriting history.
