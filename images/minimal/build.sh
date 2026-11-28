#!/bin/sh
# Build the minimal backroom guest image: a Linux kernel plus an initramfs whose
# /init is the backroom guest agent, with busybox for a shell and basic tools.
# The result is an image bundle archive for `backroom image import`.
#
# Usage: images/minimal/build.sh <output.tar.gz>
#
# Needs: go (or AGENT), cpio, gzip, tar, and on Debian or Ubuntu amd64 apt-get,
# apt-cache and dpkg-deb so the kernel and busybox can be fetched. Elsewhere, point these
# at your own files:
#   KERNEL   path to an x86-64 bzImage (a distro vmlinuz works)
#   BUSYBOX  path to a static x86-64 busybox binary
#   AGENT    path to a static linux/amd64 backroom-agent (default: built here)
# Prints the bundle's sha256 digest on success.
set -eu

out=${1:?usage: build.sh <output.tar.gz>}
case $out in /*) ;; *) out=$PWD/$out ;; esac
repo=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Commands the guest gets as busybox applets. Extend as tests need them.
applets="sh ash cat echo ls pwd env id uname sleep true false mkdir rm cp mv ln chmod date head tail wc tr sort uniq grep sed awk cut seq tee touch printf test [ ps kill mount umount df free dmesg hostname readlink basename dirname"

fetch_deb() { # <package> <dest dir>
	mkdir -p "$2/dl" "$2/x"
	(cd "$2/dl" && apt-get download "$1" >/dev/null)
	dpkg-deb -x "$2"/dl/*.deb "$2/x"
}

# 1. The guest agent, statically linked.
if [ -z "${AGENT:-}" ]; then
	AGENT=$work/agent
	(cd "$repo" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags '-s -w' -o "$AGENT" ./cmd/backroom-agent)
fi

# 2. busybox.
if [ -z "${BUSYBOX:-}" ]; then
	[ "$(uname -m)" = x86_64 ] || { echo "set BUSYBOX to a static x86-64 busybox" >&2; exit 1; }
	fetch_deb busybox-static "$work/bb"
	BUSYBOX=$(find "$work/bb/x" -name busybox -type f | head -n 1)
fi

# 3. The kernel: the distro's generic kernel, which has the serial driver built
# in. linux-image-virtual is a metapackage; its dependency holds the bzImage.
if [ -z "${KERNEL:-}" ]; then
	[ "$(uname -m)" = x86_64 ] || { echo "set KERNEL to an x86-64 bzImage" >&2; exit 1; }
	pkg=$(apt-cache depends linux-image-virtual | sed -n 's/^ *Depends: \(linux-image-[0-9][^ ]*\)$/\1/p' | head -n 1)
	[ -n "$pkg" ] || { echo "cannot find the generic kernel package; set KERNEL" >&2; exit 1; }
	fetch_deb "$pkg" "$work/k"
	KERNEL=$(ls "$work"/k/x/boot/vmlinuz-* | head -n 1)
fi

# 4. The initramfs tree.
root=$work/root
mkdir -p "$root/bin" "$root/dev" "$root/proc" "$root/sys" "$root/tmp" "$root/etc"
install -m 0755 "$AGENT" "$root/init"
install -m 0755 "$BUSYBOX" "$root/bin/busybox"
for a in $applets; do ln -s busybox "$root/bin/$a"; done
printf 'root:x:0:0:root:/:/bin/sh\n' >"$root/etc/passwd"
(cd "$root" && find . | LC_ALL=C sort | cpio -o -H newc --owner=0:0 --quiet | gzip -9n) >"$work/initrd.img"

# 5. The bundle.
bundle=$work/bundle
mkdir -p "$bundle"
install -m 0644 "$KERNEL" "$bundle/vmlinuz"
install -m 0644 "$work/initrd.img" "$bundle/initrd.img"
cat >"$bundle/manifest.json" <<'JSON'
{
  "schema": 1,
  "arch": "amd64",
  "kernel": "vmlinuz",
  "initrd": "initrd.img",
  "cmdline": "console=tty0 rdinit=/init panic=-1 loglevel=4"
}
JSON
tar -C "$bundle" -czf "$out" manifest.json vmlinuz initrd.img

if command -v sha256sum >/dev/null 2>&1; then sum=$(sha256sum "$out"); else sum=$(shasum -a 256 "$out"); fi
echo "sha256:${sum%% *}"
