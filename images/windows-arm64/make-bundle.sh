#!/bin/sh
# Wraps a ready-to-boot Windows 11 ARM64 disk into a backroom image bundle.
#
#   make-bundle.sh <disk.qcow2|disk.vhdx> <out.tar.gz>
#
# A VHDX is converted to qcow2 first (qemu-img convert). Prints the archive's
# sha256 digest, which `backroom image import --digest` verifies.
# Needs qemu-img. The disk must already be installed and carry the virtio-win
# drivers and the backroom guest agent: this script does not build Windows.
set -eu

[ $# -eq 2 ] || { echo "usage: $0 <disk.qcow2|disk.vhdx> <out.tar.gz>" >&2; exit 2; }
src=$1
out=$2
[ -f "$src" ] || { echo "no such disk: $src" >&2; exit 1; }
command -v qemu-img >/dev/null || { echo "qemu-img not found (brew install qemu)" >&2; exit 1; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fmt=$(qemu-img info --output=json "$src" | sed -n 's/.*"format": *"\([a-z0-9]*\)".*/\1/p' | head -n 1)
case "$fmt" in
qcow2) cp "$src" "$work/windows.qcow2" ;;
vhdx | raw | vpc | vmdk) qemu-img convert -p -O qcow2 "$src" "$work/windows.qcow2" ;;
*) echo "unsupported disk format: $fmt" >&2; exit 1 ;;
esac

cat > "$work/manifest.json" <<JSON
{
  "schema": 1,
  "arch": "arm64",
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
