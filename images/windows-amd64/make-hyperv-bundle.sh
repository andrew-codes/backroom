#!/bin/sh
# Wraps a ready-to-boot Windows 11 amd64 disk into a backroom image bundle for
# the hyperv backend: a dynamic VHDX and a manifest with disk_format vhdx.
#
#   make-hyperv-bundle.sh <disk.qcow2|disk.vhdx|disk.raw> <out.tar.gz>
#
# Prints the archive's sha256 digest. The disk is the one images/windows-amd64/
# build.sh produced (or a hand-prepared one, see docs/images/windows-amd64.md).
set -eu
here=$(cd "$(dirname "$0")" && pwd)
BACKROOM_BUNDLE_DISK_FORMAT=vhdx exec "$here/make-bundle.sh" "$@"
