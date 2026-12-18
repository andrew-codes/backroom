---
title: CI runners
order: 7
---

# Custom CI runners

Backroom's backend tests drive real virtual machines. The Hyper-V test runs on a GitHub-hosted Windows runner. Tests that cannot run on a hosted runner need a custom one; this folder documents the custom runner definitions, which are built from this repo.

| Runner | Needed for | Status | Docs |
|---|---|---|---|
| GitHub-hosted `windows-2025` | Hyper-V backend tests (Linux guests) | In use: [`hyperv.yml`](../../.github/workflows/hyperv.yml) | [windows.md](windows.md) |
| Windows (Hyper-V in a Proxmox VM) | Hyper-V backend tests, Windows guests | Unused option: image definition and nested virtualization probe | [windows.md](windows.md#self-hosted-option-hyper-v-in-a-proxmox-vm) |
| Linux (QEMU/KVM) | QEMU/KVM backend tests | Runs on hosted `ubuntu-latest` in the CI workflow, with a step that opens `/dev/kvm`; no self-hosted runner is needed | - |
| macOS (Apple Virtualization) | Apple Virtualization backend tests | Not started. `vz-integration` runs by hand only until a runner exists | - |

Everything that applies to every runner, above all how this public repo keeps fork code off self-hosted machines, lives in [security.md](security.md). Read it before you add or change any workflow that uses a self-hosted runner.

## What lives where

- Image and runner definitions live in this repo under `runners/`.
- Windows, macOS and Linux images are **never committed or distributed**. Only the recipe is public. See [security.md](security.md#images-are-never-committed-or-distributed).
- Deployment manifests for the Kubernetes runners and cluster secrets live in a separate infrastructure repository, not here.
