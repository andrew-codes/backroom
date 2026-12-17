#!/bin/sh
# Build a minimal Linux guest image for the firecracker driver: the kernel the
# Firecracker project builds for its own CI (everything the guest needs is
# built in: virtio-mmio, virtio-net, virtio-vsock, IP autoconfiguration) plus
# an initramfs whose /init starts the backroom guest agent on vsock port 1024,
# with busybox for a shell and basic tools. There is no disk, so the guest
# boots from RAM, which is what makes it fast. The result is an image bundle
# archive for `backroom image import`.
#
# Usage: images/firecracker/build.sh <output.tar.gz>
#
# Needs: go, curl, ar, tar, xz, cpio, gzip and awk. Works on macOS and Linux.
# The guest architecture is ARCH (amd64 or arm64), default the host's; a
# firecracker VM only runs on a host of the same architecture. The kernel is
# checked against a pinned SHA-256, and busybox against the SHA-256 in the
# Debian archive's Packages index. Override with:
#   ARCH           amd64 or arm64
#   KERNEL         path to your own uncompressed kernel (a vmlinux ELF on amd64,
#                  an Image on arm64) built with the options above
#   AGENT          path to a static linux backroom-agent for ARCH (default: built here)
#   DEBIAN_MIRROR  default https://deb.debian.org/debian
#   DEBIAN_SUITE   default stable
# Prints the bundle's sha256 digest on success.
set -eu
export LC_ALL=C

out=${1:?usage: build.sh <output.tar.gz>}
case $out in /*) ;; *) out=$PWD/$out ;; esac
repo=$(cd "$(dirname "$0")/../.." && pwd)
mirror=${DEBIAN_MIRROR:-https://deb.debian.org/debian}
suite=${DEBIAN_SUITE:-stable}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

sha256() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | awk '{print $1}'; }

case ${ARCH:-$(uname -m)} in
amd64 | x86_64) arch=amd64 fcarch=x86_64 kernel_sha=b36a4a1b10f33b9cfdcde3d1a787d9c090556a3edb211cd06d1f3f9a6c7e8724 ;;
arm64 | aarch64) arch=arm64 fcarch=aarch64 kernel_sha=69aa3308219ec1a070bc9a8e7f80c3b34056fed8ae05efb44e55f73b31adde44 ;;
*) echo "unsupported ARCH ${ARCH:-$(uname -m)}: use amd64 or arm64" >&2; exit 1 ;;
esac

# Commands the guest gets as busybox applets.
applets="sh ash cat echo ls pwd env id uname sleep true false mkdir rm cp mv ln chmod chown date head tail wc tr sort uniq grep sed awk cut seq tee touch printf test [ ps kill mount umount df free dmesg hostname readlink basename dirname ip ifconfig route nslookup wget nc setsid cttyhack top stty tty poweroff reboot halt"

# 1. The kernel.
if [ -z "${KERNEL:-}" ]; then
	KERNEL=$work/vmlinux
	echo "fetching the Firecracker CI kernel for $fcarch" >&2
	curl -fsSL -o "$KERNEL" "https://s3.amazonaws.com/spec.ccfc.min/firecracker-ci/v1.13/$fcarch/vmlinux-6.1.141"
	[ "$(sha256 "$KERNEL")" = "$kernel_sha" ] || { echo "checksum mismatch for the kernel" >&2; exit 1; }
fi

# 2. busybox, from the Debian package index.
echo "fetching the Debian $suite package index" >&2
curl -fsSL "$mirror/dists/$suite/main/binary-$arch/Packages.xz" | xz -dc >"$work/Packages"
field() { # field <package> <field>: value from the Packages stanza
	awk -v pkg="$1" -v f="$2" 'BEGIN{RS="";FS="\n"} $1=="Package: " pkg {for(i=1;i<=NF;i++) if(index($i,f": ")==1) {print substr($i,length(f)+3); exit}}' "$work/Packages"
}
file=$(field busybox-static Filename)
want=$(field busybox-static SHA256)
[ -n "$file" ] && [ -n "$want" ] || { echo "busybox-static is not in Debian $suite" >&2; exit 1; }
mkdir -p "$work/bb/x"
curl -fsSL -o "$work/bb/pkg.deb" "$mirror/$file"
[ "$(sha256 "$work/bb/pkg.deb")" = "$want" ] || { echo "checksum mismatch for busybox-static" >&2; exit 1; }
(cd "$work/bb" && ar x pkg.deb && tar -xf data.tar.* -C x)
# By path, because the package also ships an initramfs-tools setting, a text file
# named busybox. The guest's /init runs under this binary: without it the kernel
# panics. Debian 13 and later keep it in usr/bin, older suites in bin.
BUSYBOX=
for f in "$work/bb/x/usr/bin/busybox" "$work/bb/x/bin/busybox"; do
	if [ "$(od -An -tx1 -N4 "$f" 2>/dev/null | tr -d ' \n')" = 7f454c46 ]; then BUSYBOX=$f; break; fi
done
[ -n "$BUSYBOX" ] || { echo "busybox-static has no ELF binary at usr/bin/busybox or bin/busybox" >&2; exit 1; }

# 3. The guest agent, statically linked.
if [ -z "${AGENT:-}" ]; then
	AGENT=$work/agent
	(cd "$repo" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags '-s -w' -o "$AGENT" ./cmd/backroom-agent)
fi

# 4. The initramfs tree.
root=$work/root
mkdir -p "$root/bin" "$root/dev" "$root/proc" "$root/sys" "$root/tmp" "$root/etc"
install -m 0755 "$AGENT" "$root/agent"
install -m 0755 "$BUSYBOX" "$root/bin/busybox"
for a in $applets; do ln -s busybox "$root/bin/$a"; done
# builder is an unprivileged account for the provision `user` check.
printf 'root:x:0:0:root:/:/bin/sh\nbuilder:x:1000:1000:builder:/tmp:/bin/sh\n' >"$root/etc/passwd"
printf 'root:x:0:\nbuilder:x:1000:\n' >"$root/etc/group"

# PID 1: bring up what the agent needs and become it. The host passes the
# guest's address on the kernel command line (ip=...), which the kernel
# applies before init runs. If the kernel was built without IP autoconfiguration
# that option does nothing, so apply it here: ip=<client>::<gateway>:<mask>::<dev>:off.
cat >"$root/init" <<'INIT'
#!/bin/busybox sh
export PATH=/bin
mount -t proc proc /proc
mount -t sysfs sysfs /sys
mount -t devtmpfs devtmpfs /dev 2>/dev/null
ip link set lo up
for opt in $(cat /proc/cmdline); do
	case $opt in
	ip=*:*) ipopt=${opt#ip=} ;;
	esac
done
if [ -n "${ipopt:-}" ] && ! ip -4 addr show dev eth0 2>/dev/null | grep -q 'inet '; then
	oldifs=$IFS; IFS=:
	set -- $ipopt
	IFS=$oldifs
	client=$1 gw=$3 mask=$4
	if [ -n "$client" ] && [ -n "$mask" ]; then
		ifconfig eth0 "$client" netmask "$mask" up
		[ -n "$gw" ] && ip route add default via "$gw" dev eth0
	fi
fi
exec /agent -vsock-port 1024
INIT
chmod 0755 "$root/init"
(cd "$root" && find . | LC_ALL=C sort | cpio -o -H newc --owner=0:0 --quiet | gzip -9n) >"$work/initrd.img"

# 5. The bundle. There is no disk: the guest runs from RAM.
bundle=$work/bundle
mkdir -p "$bundle"
install -m 0644 "$KERNEL" "$bundle/vmlinux"
install -m 0644 "$work/initrd.img" "$bundle/initrd.img"
cat >"$bundle/manifest.json" <<JSON
{
  "schema": 1,
  "arch": "$arch",
  "os": "linux",
  "kernel": "vmlinux",
  "initrd": "initrd.img",
  "cmdline": "rdinit=/init loglevel=4"
}
JSON
tar -C "$bundle" -czf "$out" manifest.json vmlinux initrd.img

echo "sha256:$(sha256 "$out")"
