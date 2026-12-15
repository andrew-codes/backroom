# 0048 - Hyper-V CI on GitHub-hosted Windows

Status: accepted (captain intent, BACK-18 plan). Supersedes the CI line of 0007, which ran `hyperv.yml` on a self-hosted `backroom-windows-hyperv` runner for trusted triggers only. The rest of 0007 stands.

- `hyperv.yml` runs on GitHub-hosted machines. Job 1, on `ubuntu-latest`, runs `make linux-amd64-hyperv-image` and uploads the bundle as a workflow artifact. Job 2, on `windows-2025`, downloads it, sets `BACKROOM_E2E_HYPERV_IMAGE` and `BACKROOM_E2E_REQUIRE=1`, and runs the existing `E2EHyperV` test. With `BACKROOM_E2E_REQUIRE=1` a missing image or an unusable Hyper-V fails the job instead of skipping it, which the old job could not do: it skipped while the repo variable was unset and stayed green.
- Why: GitHub now lists Hyper-V in the `windows-2025` image, a runner is new for every job and costs nothing on a public repository, and Podman's Hyper-V job passed on a hosted Windows runner. A self-hosted Windows runner needs a Proxmox VM with nested virtualization, a separate network, a launcher that does not exist, and a Windows licence or an evaluation image rebuilt every 150 days.
- Because there is no self-hosted job, the workflow may use plain `pull_request` (path filtered to Hyper-V code), with `contents: read`, no secrets and actions pinned to commit SHAs. `make runners-policy` stays green.
- Only the Linux test image becomes an artifact, with one day of retention. A Windows image is never uploaded (`docs/runners/security.md`). Windows guests are not covered by this job; they run by hand on a Windows machine.
- Risk: GitHub lists Hyper-V in the image but does not promise nested guests. If the test cannot start a guest there, the answer is to diagnose and ask, not to fall back silently to a self-hosted machine.
- The Proxmox recipe under `runners/windows/` stays as an unused option. Its label stays in `SELF_HOSTED_LABELS`, so a future workflow that uses it is still held to the fork rule.
- `vz-integration.yml` starts by `workflow_dispatch` only until a Mac runner exists, so a push no longer queues a run that nobody picks up.
