---
title: Concepts
order: 2
---

# Concepts

- [Config versus image](config-versus-image.md): the definition lives in your repo, the image does not.
- [Snapshots and branches](snapshots-and-branches.md): save a disk state, return to it, or fan out from it.

## Ephemeral VMs

A backroom VM is meant to be thrown away. It is created from a base image using a copy-on-write disk, used for a test run, and deleted. [Snapshots and branches](snapshots-and-branches.md) let you return to, or fan out from, a prepared state cheaply.

## Not stealing focus

VMs run headless against the platform hypervisor. Screenshots and input go to the guest display, not the host's, so the host cursor, keyboard and focus are never taken over.

## Machine-readable by default for agents

Every command accepts `--output toon` (compact, for agents) and `--output json` (for programs). Errors are structured on stderr in the same format, with a stable `code`. See the [CLI reference](../cli/index.md).
