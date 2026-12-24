---
title: Getting started
order: 1
---

# Getting started

Getting a first guest running takes five stages. Only the last one repeats: once backroom is installed, the image is imported and the guest is defined, you come back to run it.

| Stage | What you do | How often |
| --- | --- | --- |
| 1. Install | Install backroom | Once per computer, then only to upgrade |
| 2. Check the host | Check that the hypervisor is ready, for example with `backroom doctor` | Once per computer |
| 3. Build or import an image | Build a base image, or import one you have | Once per image |
| 4. Define a guest | Write a `backroom.yaml` that names the image | Once per project, then when its needs change |
| 5. Run it | Start the guest, work in it and delete it | Every time |

Deleting a guest keeps its image, so the next run starts again from stage 5.

## Pick your host

Each guide shows the commands for one host OS.

- [macOS](macos.md), on Apple silicon
- [Windows](windows.md), x64
- [Linux](linux.md), x86-64 with KVM
