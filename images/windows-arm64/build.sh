#!/bin/sh
# Builds the Windows 11 ARM64 disk from your own ISO with Packer.
#
#   build.sh            check the host tools, then run packer init and build
#   build.sh --check    only check the host tools
#
# Inputs are PKR_VAR_* environment variables, see docs/images/windows-arm64.md.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
missing=0
need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "missing: $1" >&2
    echo "  $2" >&2
    missing=1
  fi
}

need qemu-system-aarch64 "brew install qemu swtpm"
need qemu-img "brew install qemu swtpm"
need swtpm "brew install qemu swtpm"
need packer "brew tap hashicorp/tap && brew install hashicorp/tap/packer"
[ "$missing" -eq 0 ] || exit 1

[ "${1:-}" = "--check" ] && { echo "host tools OK"; exit 0; }

cd "$here/packer"
packer init .
exec packer build .
