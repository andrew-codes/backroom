#!/bin/sh
# Wraps a ready-to-boot Windows 11 disk into a backroom image bundle. The
# bundle is arm64 unless BACKROOM_BUNDLE_ARCH=amd64 (images/windows-amd64/
# make-bundle.sh sets it), which the proxmox, libvirt and hyperv backends run.
#
#   make-bundle.sh <disk.qcow2|disk.vhdx> <out.tar.gz>
#
# A VHDX is converted to qcow2 first (qemu-img convert). Prints the archive's
# sha256 digest, which `backroom image import --digest` verifies.
# Needs qemu-img. The disk must already be installed and carry the virtio-win
# drivers (or none, for a SATA and e1000e guest) and the backroom guest agent:
# this script does not build Windows.
set -eu

[ $# -eq 2 ] || { echo "usage: $0 <disk.qcow2|disk.vhdx> <out.tar.gz>" >&2; exit 2; }
src=$1
out=$2
arch=${BACKROOM_BUNDLE_ARCH:-arm64}
case "$arch" in arm64 | amd64) ;; *) echo "BACKROOM_BUNDLE_ARCH must be arm64 or amd64, got $arch" >&2; exit 2 ;; esac
[ -f "$src" ] || { echo "no such disk: $src" >&2; exit 1; }
command -v qemu-img >/dev/null || { echo "qemu-img not found (brew install qemu)" >&2; exit 1; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Read the top-level "file format:" line. The JSON output also nests child
# entries (format "file") that a plain sed over it would pick up first.
fmt=$(qemu-img info "$src" | sed -n 's/^file format: *\([a-z0-9]*\).*/\1/p' | head -n 1)
case "$fmt" in
qcow2) cp "$src" "$work/windows.qcow2" ;;
vhdx | raw | vpc | vmdk) qemu-img convert -p -O qcow2 "$src" "$work/windows.qcow2" ;;
*) echo "unsupported disk format: $fmt" >&2; exit 1 ;;
esac

cat > "$work/manifest.json" <<JSON
{
  "schema": 1,
  "arch": "$arch",
  "os": "windows",
  "disk": "windows.qcow2",
  "disk_format": "qcow2"
}
JSON

case "$out" in
*.tar.gz | *.tgz) tar -C "$work" -czf "$out" manifest.json windows.qcow2 ;;
*) tar -C "$work" -cf "$out" manifest.json windows.qcow2 ;;
esac

if command -v shasum >/dev/null; then
  digest=$(shasum -a 256 "$out" | cut -d' ' -f1)
else
  digest=$(sha256sum "$out" | cut -d' ' -f1)
fi
echo "sha256:$digest"
