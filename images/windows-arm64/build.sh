#!/bin/sh
# Builds the Windows 11 ARM64 disk from your own ISO with Packer.
#
#   build.sh            check the host tools, then run packer init and build
#   build.sh --check    only check the host tools
#   build.sh --debug    short WinRM wait, VM kept on failure, VNC on a fixed port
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
if [ "${1:-}" = "--debug" ]; then
  # Fail after 25 minutes and keep the VM running instead of deleting it, so you
  # can look at the screen: open vnc://127.0.0.1:5999 (macOS: Finder, Go,
  # Connect to Server). Stop the VM with `pkill -f windows-arm64.qcow2`.
  # -force replaces the output directory (and so the UEFI variable store) left by
  # the previous run, which -on-error=abort keeps for inspection.
  echo "debug build: VNC at vnc://127.0.0.1:5999, VM kept if the build fails" >&2
  echo "after a failure: sh $here/uefi-evidence.sh  (UEFI console log and boot entries)" >&2
  exec packer build -force -on-error=abort -var winrm_timeout=25m -var vnc_port=5999 .
fi
exec packer build .
