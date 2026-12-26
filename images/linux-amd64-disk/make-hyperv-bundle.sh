#!/bin/sh
# Turns the amd64 Linux disk bundle (make linux-amd64-disk-image) into a bundle
# the hyperv backend boots: the same Debian disk as a dynamic VHDX, with a
# manifest that says disk_format vhdx.
#
#   make-hyperv-bundle.sh <linux-amd64-disk-image.tar.gz> <out.tar.gz>
#
# The disk boots through UEFI (a generation 2 VM, Secure Boot off) from the
# standalone loader at \EFI\BOOT\BOOTX64.EFI, and the agent serves on ttyS0,
# which Hyper-V exposes to the host as the named pipe backroom reads. The
# initramfs carries every storage and network module, including hv_storvsc and
# hv_netvsc. Prints the archive's sha256 digest. Needs qemu-img.
set -eu

[ $# -eq 2 ] || { echo "usage: $0 <linux-amd64-disk-image.tar.gz> <out.tar.gz>" >&2; exit 2; }
src=$1
out=$2
[ -f "$src" ] || { echo "no such bundle: $src" >&2; exit 1; }
command -v qemu-img >/dev/null || { echo "qemu-img not found (brew install qemu)" >&2; exit 1; }
case "$out" in /*) ;; *) out=$PWD/$out ;; esac

# The work folder holds a copy of root.img (4 GiB), so it goes beside the output, not in TMPDIR:
# WSL mounts /tmp as a 4 GB tmpfs, and a full tmpfs made the extraction below fail.
work=$(mktemp -d "$(dirname "$out")/.hyperv-bundle.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir "$work/in" "$work/out"
tar -C "$work/in" -xf "$src" manifest.json root.img || { echo "could not extract manifest.json and root.img from $src (the archive needs both, and the folder beside the output needs room for root.img)" >&2; exit 1; }
if ! grep -q '"disk_format": *"raw"' "$work/in/manifest.json" || ! grep -q '"arch": *"amd64"' "$work/in/manifest.json"; then
  echo "$src is not an amd64 raw disk bundle" >&2
  exit 1
fi

# 1 MiB blocks, which Microsoft recommends for Linux guests; qemu-img's default is 32 MiB.
qemu-img convert -O vhdx -o subformat=dynamic,block_size=1048576 "$work/in/root.img" "$work/out/base.vhdx"
cat >"$work/out/manifest.json" <<'JSON'
{
  "schema": 1,
  "arch": "amd64",
  "os": "linux",
  "disk": "base.vhdx",
  "disk_format": "vhdx"
}
JSON
tar -C "$work/out" -cf - manifest.json base.vhdx | gzip -9n >"$out"

if command -v shasum >/dev/null; then
  digest=$(shasum -a 256 "$out" | cut -d' ' -f1)
else
  digest=$(sha256sum "$out" | cut -d' ' -f1)
fi
echo "sha256:$digest"
