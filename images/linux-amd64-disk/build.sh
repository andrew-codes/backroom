#!/bin/sh
# Build a bootable amd64 Linux disk image for the remote drivers (Proxmox and
# libvirt) and the local qemu driver: a Debian GPT raw disk that boots through
# either BIOS (SeaBIOS, libvirt's default) or UEFI (OVMF), runs systemd and
# starts the backroom guest agent on the first serial port (ttyS0). The kernel
# console is on the display (tty0), never on ttyS0, so nothing else writes to
# the agent's port. The result is an image bundle archive for
# `backroom image import` (manifest: os linux, arch amd64, disk root.img,
# disk_format raw, no kernel).
#
# Usage: images/linux-amd64-disk/build.sh <output.tar.gz>
#
# Needs: go and a Docker daemon that runs linux/amd64 containers (any amd64
# Linux host, or Docker Desktop on a Mac, where the build runs emulated and
# takes a few minutes longer). The disk is assembled inside a Debian container
# (debootstrap, mke2fs -d, mtools, grub-bios-setup), so the host needs no loop
# devices, root or e2fsprogs. Override with:
#   DEBIAN_MIRROR  default a pinned snapshot.debian.org date, so the package set is the same on every build
#   DEBIAN_SUITE   default trixie
#   DISK_SIZE      default 4G, the raw disk size (sparse; the guest grows its root on first boot if the VM disk is larger)
#   AGENT          path to a static linux/amd64 backroom-agent (default: built here)
#   BASE_IMAGE     default debian:trixie, the container the build runs in
# Prints the bundle's sha256 digest on success.
set -eu
export LC_ALL=C

out=${1:?usage: build.sh <output.tar.gz>}
case $out in /*) ;; *) out=$PWD/$out ;; esac
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

command -v docker >/dev/null 2>&1 || { echo "docker is required: the disk is built inside a linux/amd64 Debian container" >&2; exit 1; }

sha256() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | awk '{print $1}'; }

if [ -z "${AGENT:-}" ]; then
	AGENT=$work/backroom-agent
	(cd "$repo" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags '-s -w' -o "$AGENT" ./cmd/backroom-agent)
fi
[ -f "$AGENT" ] || { echo "AGENT $AGENT does not exist" >&2; exit 1; }

mkdir -p "$work/in" "$work/out"
cp "$AGENT" "$work/in/backroom-agent"
cp -R "$here/files" "$work/in/files"
cp "$here/inside.sh" "$work/in/inside.sh"

echo "building the disk in a ${BASE_IMAGE:-debian:trixie} container (linux/amd64)" >&2
docker run --rm --platform linux/amd64 --privileged \
	-e DEBIAN_MIRROR="${DEBIAN_MIRROR:-http://snapshot.debian.org/archive/debian/20261101T000000Z}" \
	-e DEBIAN_SUITE="${DEBIAN_SUITE:-trixie}" \
	-e DISK_SIZE="${DISK_SIZE:-4G}" \
	-v "$work/in:/in:ro" -v "$work/out:/out" \
	"${BASE_IMAGE:-debian:trixie}" sh /in/inside.sh

[ -f "$work/out/bundle.tar.gz" ] || { echo "the container did not produce a bundle" >&2; exit 1; }
mv "$work/out/bundle.tar.gz" "$out"
echo "sha256:$(sha256 "$out")"
