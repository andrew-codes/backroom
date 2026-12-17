#!/bin/sh
# Build a minimal arm64 Linux guest image for the macOS vz driver and the qemu
# driver: a Debian kernel plus an initramfs whose /init loads the virtio
# modules, configures the network and starts the backroom guest agent, with
# busybox for a shell and basic tools. The agent listens on vsock port 1024
# (vz), or on the virtio-serial port named org.backroom.agent.0 when the qemu
# driver says so with backroom.agent=virtio-serial on the kernel command line. The result is an image bundle archive for
# `backroom image import` (manifest: os linux, arch arm64, direct kernel boot).
#
# Usage: images/linux-arm64/build.sh <output.tar.gz>
#
# Needs: go, curl, ar, tar, xz, cpio, gzip and awk. Works on macOS and Linux.
# The kernel and busybox come from Debian packages, each checked against the
# SHA-256 in the archive's Packages index. Override with:
#   DEBIAN_MIRROR  default https://deb.debian.org/debian
#   DEBIAN_SUITE   default stable
#   AGENT          path to a static linux/arm64 backroom-agent (default: built here)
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

# Modules the guest loads, in order. Their dependencies come along.
modules="vsock vmw_vsock_virtio_transport_common vmw_vsock_virtio_transport virtio_blk virtio_net virtio-gpu xhci_pci usbhid hid_generic 9pnet_virtio 9p"

# Commands the guest gets as busybox applets.
applets="sh ash cat echo ls pwd env id uname sleep true false mkdir rm cp mv ln chmod chown date head tail wc tr sort uniq grep sed awk cut seq tee touch printf test [ ps kill mount umount df free dmesg hostname readlink basename dirname insmod lsmod ip ifconfig udhcpc route nslookup wget nc setsid cttyhack top stty tty poweroff reboot halt"

# 1. The Debian package index, then the two packages by name.
echo "fetching the Debian $suite package index" >&2
curl -fsSL "$mirror/dists/$suite/main/binary-arm64/Packages.xz" | xz -dc >"$work/Packages"

field() { # field <package> <field>: value from the Packages stanza
	awk -v pkg="$1" -v f="$2" 'BEGIN{RS="";FS="\n"} $1=="Package: " pkg {for(i=1;i<=NF;i++) if(index($i,f": ")==1) {print substr($i,length(f)+3); exit}}' "$work/Packages"
}

fetch_deb() { # fetch_deb <package> <dest dir>: download, verify and unpack
	file=$(field "$1" Filename)
	want=$(field "$1" SHA256)
	[ -n "$file" ] && [ -n "$want" ] || { echo "package $1 is not in Debian $suite" >&2; exit 1; }
	mkdir -p "$2/x"
	curl -fsSL -o "$2/pkg.deb" "$mirror/$file"
	[ "$(sha256 "$2/pkg.deb")" = "$want" ] || { echo "checksum mismatch for $1" >&2; exit 1; }
	(cd "$2" && ar x pkg.deb && tar -xf data.tar.* -C x)
}

kpkg=$(field linux-image-arm64 Depends | sed 's/ .*//')
[ -n "$kpkg" ] || { echo "cannot find the arm64 kernel package" >&2; exit 1; }
echo "fetching $kpkg and busybox-static" >&2
fetch_deb "$kpkg" "$work/k"
fetch_deb busybox-static "$work/bb"
KERNEL=$(ls "$work"/k/x/boot/vmlinuz-* | head -n 1)
# By path, because the package also ships an initramfs-tools setting, a text file
# named busybox. The guest's /init runs under this binary: without it the kernel panics.
BUSYBOX=$work/bb/x/usr/bin/busybox
case $(od -An -tx1 -N4 "$BUSYBOX" | tr -d ' \n') in
7f454c46) ;;
*) echo "busybox-static has no ELF binary at usr/bin/busybox" >&2; exit 1 ;;
esac
kdir=$(ls -d "$work"/k/x/usr/lib/modules/*)

# 2. The guest agent, statically linked.
if [ -z "${AGENT:-}" ]; then
	AGENT=$work/agent
	(cd "$repo" && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags '-s -w' -o "$AGENT" ./cmd/backroom-agent)
fi

# 3. The initramfs tree.
root=$work/root
mkdir -p "$root/bin" "$root/dev" "$root/proc" "$root/sys" "$root/tmp" "$root/etc" "$root/usr/share/udhcpc"
install -m 0755 "$AGENT" "$root/agent"
install -m 0755 "$BUSYBOX" "$root/bin/busybox"
for a in $applets; do ln -s busybox "$root/bin/$a"; done
# builder is an unprivileged account for the provision `user` e2e check.
printf 'root:x:0:0:root:/:/bin/sh\nbuilder:x:1000:1000:builder:/tmp:/bin/sh\n' >"$root/etc/passwd"
printf 'root:x:0:\nbuilder:x:1000:\n' >"$root/etc/group"

# The modules and everything they depend on, decompressed (busybox cannot read
# .ko.xz) and ordered dependencies first. The package ships no modules.dep, so
# the dependencies come from each module's own "depends=" entry.
norm() { printf %s "$1" | tr - _; }
find "$kdir" -name '*.ko.xz' | while read -r f; do
	b=$(basename "$f" .ko.xz)
	echo "$(norm "$b") $f"
done >"$work/index"
: >"$work/seen"
: >"$work/order"
visit() ( # visit <module name>: append its dependencies, then it, to order
	grep -qx "$1" "$work/seen" && exit 0
	echo "$1" >>"$work/seen"
	f=$(awk -v n="$1" '$1==n {print $2; exit}' "$work/index")
	[ -n "$f" ] || { echo "module $1 is not in the kernel package" >&2; exit 1; }
	for d in $(xz -dc "$f" | tr '\0' '\n' | grep -a '^depends=' | head -n 1 | cut -d= -f2 | tr , ' '); do
		visit "$(norm "$d")" || exit 1
	done
	echo "$f" >>"$work/order"
)
for m in $modules; do visit "$(norm "$m")"; done
mkdir -p "$root/m"
insmods=
while read -r f; do
	b=$(basename "$f" .xz)
	xz -dc "$f" >"$root/m/$b"
	insmods="$insmods
insmod /m/$b || echo \"init: cannot load $b\" >&2"
done <"$work/order"

cat >"$root/usr/share/udhcpc/default.script" <<'SCRIPT'
#!/bin/sh
case $1 in
bound|renew)
	ip addr flush dev "$interface" 2>/dev/null
	ip addr add "$ip/${mask:-24}" dev "$interface"
	[ -n "$router" ] && ip route add default via "${router%% *}" dev "$interface"
	: >/etc/resolv.conf
	for d in $dns; do echo "nameserver $d" >>/etc/resolv.conf; done
	;;
esac
SCRIPT
chmod 0755 "$root/usr/share/udhcpc/default.script"

cat >"$root/init" <<INIT
#!/bin/busybox sh
export PATH=/bin
mount -t proc proc /proc
mount -t sysfs sysfs /sys
mount -t devtmpfs devtmpfs /dev
$insmods
ip link set lo up
ip link set eth0 up 2>/dev/null && udhcpc -i eth0 -q -n -s /usr/share/udhcpc/default.script >/dev/null 2>&1 &
echo "backroom linux guest, kernel \$(uname -r)" | tee /dev/tty0
# A shell on the display, so keyboard input has somewhere to go.
(while :; do sh </dev/tty1 >/dev/tty1 2>&1; sleep 1; done) &
# The qemu driver puts the agent on a virtio-serial port and says so on the
# command line. virtio_console is built into the kernel, so the port shows up
# shortly after boot; find it by its name.
case \$(cat /proc/cmdline) in
*backroom.agent=virtio-serial*)
	n=0
	while [ \$n -lt 100 ]; do
		for f in /sys/class/virtio-ports/*/name; do
			[ -r "\$f" ] && [ "\$(cat \$f)" = org.backroom.agent.0 ] && exec /agent -dev "/dev/\$(basename \$(dirname \$f))"
		done
		n=\$((n+1))
		sleep 0.1
	done
	echo "init: no agent port" >&2
	;;
esac
exec /agent -vsock-port 1024
INIT
chmod 0755 "$root/init"
(cd "$root" && find . | LC_ALL=C sort | cpio -o -H newc --owner=0:0 --quiet | gzip -9n) >"$work/initrd.img"

# 4. The bundle: the kernel as an uncompressed arm64 Image, as Apple's boot loader needs.
bundle=$work/bundle
mkdir -p "$bundle"
case $(od -An -tx1 -N2 "$KERNEL" | tr -d ' \n') in
1f8b) gzip -dc "$KERNEL" >"$bundle/vmlinux" ;;
*) install -m 0644 "$KERNEL" "$bundle/vmlinux" ;;
esac
install -m 0644 "$work/initrd.img" "$bundle/initrd.img"
cat >"$bundle/manifest.json" <<'JSON'
{
  "schema": 1,
  "arch": "arm64",
  "os": "linux",
  "kernel": "vmlinux",
  "initrd": "initrd.img",
  "cmdline": "console=tty0 console=hvc0 rdinit=/init panic=-1 loglevel=4"
}
JSON
tar -C "$bundle" -czf "$out" manifest.json vmlinux initrd.img

echo "sha256:$(sha256 "$out")"
