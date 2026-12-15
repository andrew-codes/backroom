#!/bin/sh
# Wraps a ready-to-boot Windows 11 amd64 disk into a backroom image bundle for
# the qemu, proxmox, libvirt and hyperv backends.
#
#   make-bundle.sh <disk.qcow2|disk.vhdx|disk.raw> <out.tar.gz>
#
# Prints the archive's sha256 digest. The disk must already carry the backroom
# agent (images/windows-arm64/scripts/Install-Agent.ps1 -Channel com1); see
# docs/images/windows-amd64.md.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
BACKROOM_BUNDLE_ARCH=amd64 exec "$here/../windows-arm64/make-bundle.sh" "$@"
