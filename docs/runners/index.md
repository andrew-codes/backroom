---
title: CI runners
order: 6
---

# Custom CI runners

Backroom's backend tests drive real virtual machines, so some of them cannot run on GitHub-hosted runners. This folder documents the custom runners, which are defined and built from this repo.

| Runner | Needed for | Status | Docs |
|---|---|---|---|
| Windows (Hyper-V in a Proxmox VM) | Hyper-V backend tests | Phase 0: image definition and nested virtualization probe | [windows.md](windows.md) |
| Linux (QEMU/KVM) | QEMU/KVM backend tests | Not started. Try hosted `ubuntu-latest` first | - |
| macOS (Apple Virtualization) | Apple Virtualization backend tests | Not started | - |

Everything that applies to every runner, above all how this public repo keeps fork code off self-hosted machines, lives in [security.md](security.md). Read it before you add or change any workflow that uses a self-hosted runner.

## What lives where

- Image and runner definitions live in this repo under `runners/`.
- Windows, macOS and Linux images are **never committed or distributed**. Only the recipe is public. See [security.md](security.md#images-are-never-committed-or-distributed).
- Deployment manifests for the Kubernetes runners and cluster secrets live in the home-ops repo, not here.
