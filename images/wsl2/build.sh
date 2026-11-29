#!/bin/sh
# Build a WSL2 image bundle for the wsl2 driver: the root file system of a
# container image, as a tar.gz, and a manifest that names it. Nothing else goes
# in: a WSL 2 distro boots on the host's kernel and needs no backroom agent.
#
# Usage: images/wsl2/build.sh <output.tar.gz>
#
# Needs: docker (any OCI runtime that has `docker create` and `docker export`),
# tar and gzip. Works on macOS, Linux and Windows (Git Bash). Override with:
#   BASE_IMAGE  the container image whose file system is used. It needs
#               /bin/sh, tar, mount and mkdir, and util-linux `script` for
#               `exec -t`. Default debian:stable-slim.
#   ARCH        amd64 or arm64, the architecture of the Windows host that will
#               run it (a WSL 2 distro cannot be emulated). Default: this machine's.
# Prints the bundle's sha256 digest on success.
set -eu
export LC_ALL=C

out=${1:?usage: build.sh <output.tar.gz>}
case $out in /*) ;; *) out=$PWD/$out ;; esac
base=${BASE_IMAGE:-debian:stable-slim}
if [ -z "${ARCH:-}" ]; then
	case $(uname -m) in
	x86_64 | amd64 | AMD64) ARCH=amd64 ;;
	aarch64 | arm64 | ARM64) ARCH=arm64 ;;
	*) echo "unknown machine $(uname -m); set ARCH=amd64 or ARCH=arm64" >&2; exit 1 ;;
	esac
fi
case $ARCH in amd64 | arm64) ;; *) echo "ARCH must be amd64 or arm64, got $ARCH" >&2; exit 1 ;; esac

sha256() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | awk '{print $1}'; }

work=$(mktemp -d)
cid=
cleanup() {
	[ -z "$cid" ] || docker rm -f "$cid" >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap cleanup EXIT

echo "exporting the file system of $base for linux/$ARCH" >&2
docker pull --quiet --platform "linux/$ARCH" "$base" >/dev/null
cid=$(docker create --platform "linux/$ARCH" "$base" /bin/true)
docker export -o "$work/rootfs.tar" "$cid"
gzip -n "$work/rootfs.tar"

cat >"$work/manifest.json" <<MANIFEST
{"schema":1,"arch":"$ARCH","os":"linux","disk":"rootfs.tar.gz","disk_format":"rootfs"}
MANIFEST

tar -czf "$out" -C "$work" manifest.json rootfs.tar.gz
echo "sha256:$(sha256 "$out")"
