#!/bin/sh
# Builds the Windows 11 amd64 disk from your own ISO with Packer and QEMU.
#
#   build.sh            check the host tools, then run packer init and build
#   build.sh --check    only check the host tools and the inputs
#   build.sh --debug    VM kept on failure, VNC on a fixed port, WinRM wait of 25m
#                       (PKR_VAR_winrm_timeout sets another one)
#
# Inputs are PKR_VAR_* environment variables, see docs/images/windows-amd64.md.
# The result is output/windows-amd64/windows-amd64.qcow2 under this directory's
# packer/ folder; wrap it with make-bundle.sh (Proxmox, libvirt) or
# make-hyperv-bundle.sh (Hyper-V).
#
# The accelerator is picked for you: kvm on Linux with /dev/kvm, hvf on an Intel
# Mac, otherwise tcg (software emulation, the only choice on Apple silicon; the
# install takes hours). Set PKR_VAR_accelerator to override it.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
mode=${1:-}
missing=0
need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "missing: $1" >&2
    echo "  $2" >&2
    missing=1
  fi
}

need qemu-system-x86_64 "brew install qemu (macOS) or apt install qemu-system-x86 (Debian, Ubuntu)"
need qemu-img "brew install qemu (macOS) or apt install qemu-utils (Debian, Ubuntu)"
need packer "brew tap hashicorp/tap && brew install hashicorp/tap/packer"
# Packer's answer disc (cd_content) needs one of these by name; it rejects genisoimage.
if ! command -v xorriso >/dev/null 2>&1 && ! command -v mkisofs >/dev/null 2>&1 &&
  ! command -v hdiutil >/dev/null 2>&1 && ! command -v oscdimg >/dev/null 2>&1; then
  echo "missing: an ISO tool for Packer's answer disc (xorriso, mkisofs, hdiutil or oscdimg)" >&2
  echo "  apt install xorriso (Debian, Ubuntu); macOS has hdiutil already" >&2
  missing=1
fi
[ "$missing" -eq 0 ] || exit 1

# Accelerator: only when the caller did not choose one.
if [ -z "${PKR_VAR_accelerator:-}" ]; then
  case "$(uname -s)/$(uname -m)" in
    Linux/x86_64) if [ -w /dev/kvm ]; then accel=kvm; else accel=tcg; fi ;;
    Darwin/x86_64) accel=hvf ;;
    *) accel=tcg ;;
  esac
  PKR_VAR_accelerator=$accel
  export PKR_VAR_accelerator
fi

# The UEFI firmware: Homebrew's QEMU keeps it under its share directory (QEMU's
# Windows installer in share beside the programs), Debian and Ubuntu ship OVMF in
# /usr/share. Only set the variables when the caller did not. QEMU 11.2 has the
# code image but no variable-store template for it, so the last choice is the copy
# of the template in this repository. internal/qemu/firmware.go uses the same order.
if [ -z "${PKR_VAR_efi_firmware_code:-}" ] || [ -z "${PKR_VAR_efi_firmware_vars:-}" ]; then
  found=0
  use_pair() { # code vars: takes the first pair that exists
    if [ "$found" -eq 0 ] && [ -f "$1" ] && [ -f "$2" ]; then
      : "${PKR_VAR_efi_firmware_code:=$1}"
      : "${PKR_VAR_efi_firmware_vars:=$2}"
      found=1
    fi
  }
  repo=$(cd "$here/../.." && pwd)
  bin=$(dirname "$(command -v qemu-system-x86_64)")
  prefix_share=$(dirname "$bin")/share/qemu
  for share in "$prefix_share" "$bin/share"; do
    use_pair "$share/edk2-x86_64-code.fd" "$share/edk2-x86_64-vars.fd"
    use_pair "$share/edk2-x86_64-code.fd" "$share/edk2-i386-vars.fd"
  done
  use_pair /usr/share/OVMF/OVMF_CODE_4M.fd /usr/share/OVMF/OVMF_VARS_4M.fd
  for share in "$prefix_share" "$bin/share"; do
    use_pair "$share/edk2-x86_64-code.fd" "$repo/internal/qemu/firmware/edk2-x86_64-vars.fd"
  done
fi
for v in PKR_VAR_efi_firmware_code PKR_VAR_efi_firmware_vars; do
  eval "path=\${$v:-}"
  if [ -z "$path" ] || [ ! -f "$path" ]; then
    echo "missing: UEFI firmware for x86_64 ($v${path:+ = $path})" >&2
    echo "  set PKR_VAR_efi_firmware_code and PKR_VAR_efi_firmware_vars to your OVMF code and variable-store files" >&2
    missing=1
  fi
done
[ "$missing" -eq 0 ] || exit 1
export PKR_VAR_efi_firmware_code PKR_VAR_efi_firmware_vars

# The inputs the build cannot guess.
for v in PKR_VAR_windows_iso_path PKR_VAR_windows_iso_checksum PKR_VAR_agent_binary PKR_VAR_windows_image_name PKR_VAR_build_password; do
  eval "val=\${$v:-}"
  if [ -z "$val" ]; then
    echo "missing: $v (see docs/images/windows-amd64.md)" >&2
    missing=1
  fi
done
[ "$missing" -eq 0 ] || exit 1
for v in PKR_VAR_windows_iso_path PKR_VAR_agent_binary; do
  eval "path=\${$v}"
  [ -f "$path" ] || { echo "$v: no such file: $path" >&2; missing=1; }
done
if [ -n "${PKR_VAR_virtio_iso_path:-}" ] && [ ! -f "$PKR_VAR_virtio_iso_path" ]; then
  echo "PKR_VAR_virtio_iso_path: no such file: $PKR_VAR_virtio_iso_path" >&2
  missing=1
fi
[ "$missing" -eq 0 ] || exit 1

if [ "$mode" = "--check" ]; then
  echo "UEFI code: $PKR_VAR_efi_firmware_code"
  echo "UEFI variable store template: $PKR_VAR_efi_firmware_vars"
  echo "host tools OK (accelerator: $PKR_VAR_accelerator)"
  exit 0
fi

cd "$here/packer"
packer init .
if [ "$mode" = "--debug" ]; then
  # Keep the VM running instead of deleting it when the build fails, so you can
  # look at the screen: open vnc://127.0.0.1:5999 (macOS: Finder, Go, Connect to
  # Server). Stop the VM with `pkill -f windows-amd64.qcow2`. The WinRM wait is
  # 25 minutes unless PKR_VAR_winrm_timeout is set; software emulation needs hours.
  # -force replaces the output directory (and so the UEFI variable store) left by
  # the previous run, which -on-error=abort keeps for inspection.
  echo "debug build: VNC at vnc://127.0.0.1:5999, VM kept if the build fails" >&2
  exec packer build -force -on-error=abort -var "winrm_timeout=${PKR_VAR_winrm_timeout:-25m}" -var vnc_port=5999 .
fi
exec packer build .
