# 0086 - The Proxmox OVA uses GNU tar headers

Status: accepted. Supersedes the "ustar" point of 0039; the rest of 0039 stands.

## Problem

A USTAR header cannot hold a member of 8 GiB or more, so `up` on Proxmox could not upload a disk of that size, such as a Windows 11 one. The failure also panicked: `archive/tar`'s header error is a slice type, it reached `net/http` as the request body's read error, and `net/http` compares that with `==`.

## Decision

- Write both OVA members with `tar.FormatGNU`. It holds the size in the same 512-byte header, so the archive length stays computable up front. PAX would add extended records that `tarSize` would have to count. PVE reads the archive with GNU tar.
- Wrap any error from the archive writer with `fmt.Errorf` before it closes the body pipe, so `net/http` only ever sees a comparable error.

## Verified

Proxmox VE 9.3 in a container without KVM: a 9 GiB qcow2 uploaded, listed by `tar`, imported by `qm create` with `import-from`, with the member's sha256 equal to the local disk's. No guest was started there.
