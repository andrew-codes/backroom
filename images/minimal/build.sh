#!/bin/sh
# Build the minimal backroom guest image: a Linux kernel plus an initramfs whose
# /init is the backroom guest agent, with busybox for a shell and basic tools.
# The result is an image bundle archive for `backroom image import`.
#
# Usage: images/minimal/build.sh <output.tar.gz>
#
# Needs: go (or AGENT), cpio, gzip, tar, and on Debian or Ubuntu amd64 apt-get,
# apt-cache, dpkg-deb and zstd so the kernel, its modules and busybox can be
# fetched. Elsewhere, point these at your own files:
#   KERNEL   path to an x86-64 bzImage (a distro vmlinuz works)
#   KMODULES directory holding that kernel's modules (usr/lib/modules/<version>),
#            for the network and 9p drivers; without it the guest has neither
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
applets="sh ash cat echo ls pwd env id uname sleep true false mkdir rm cp mv ln chmod chown date head tail wc tr sort uniq grep sed awk cut seq tee touch printf test [ ps kill mount umount df free dmesg hostname readlink basename dirname insmod ip udhcpc nc"

# Kernel modules the guest loads, in order; their dependencies come along.
modules="virtio_net 9pnet_virtio 9p"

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
	# By path, because Debian's package also ships an initramfs-tools setting, a
	# text file named busybox. The guest's /init runs under this binary: without
	# it the kernel panics. Newer releases keep it in usr/bin, older ones in bin.
	for f in "$work/bb/x/usr/bin/busybox" "$work/bb/x/bin/busybox"; do
		if [ "$(od -An -tx1 -N4 "$f" 2>/dev/null | tr -d ' \n')" = 7f454c46 ]; then BUSYBOX=$f; break; fi
	done
	[ -n "${BUSYBOX:-}" ] || { echo "busybox-static has no ELF binary at usr/bin/busybox or bin/busybox" >&2; exit 1; }
fi

# 3. The kernel: the distro's generic kernel, which has the serial driver built
# in. linux-image-virtual is a metapackage; its dependency holds the bzImage.
if [ -z "${KERNEL:-}" ]; then
	[ "$(uname -m)" = x86_64 ] || { echo "set KERNEL to an x86-64 bzImage" >&2; exit 1; }
	pkg=$(apt-cache depends linux-image-virtual | sed -n 's/^ *Depends: \(linux-image-[0-9][^ ]*\)$/\1/p' | head -n 1)
	[ -n "$pkg" ] || { echo "cannot find the generic kernel package; set KERNEL" >&2; exit 1; }
	fetch_deb "$pkg" "$work/k"
	KERNEL=$(ls "$work"/k/x/boot/vmlinuz-* | head -n 1)
	# The modules live in linux-modules-<version>-generic, a dependency of the image.
	mpkg=$(apt-cache depends "$pkg" | sed -n 's/^ *Depends: \(linux-modules-[0-9][^ ]*\)$/\1/p' | head -n 1)
	if [ -n "$mpkg" ] && [ -z "${KMODULES:-}" ]; then
		fetch_deb "$mpkg" "$work/mod"
		KMODULES=$(ls -d "$work"/mod/x/usr/lib/modules/* "$work"/mod/x/lib/modules/* 2>/dev/null | head -n 1)
	fi
fi

# 4. The initramfs tree.
root=$work/root
mkdir -p "$root/bin" "$root/dev" "$root/proc" "$root/sys" "$root/tmp" "$root/etc"
install -m 0755 "$AGENT" "$root/init"
install -m 0755 "$BUSYBOX" "$root/bin/busybox"
for a in $applets; do ln -s busybox "$root/bin/$a"; done
# builder is an unprivileged account for the provision `user` e2e check.
printf 'root:x:0:0:root:/:/bin/sh\nbuilder:x:1000:1000:builder:/tmp:/bin/sh\n' >"$root/etc/passwd"
printf 'root:x:0:\nbuilder:x:1000:\n' >"$root/etc/group"
mkdir -p "$root/usr/share/udhcpc" "$root/m"
mv "$root/init" "$root/agent"

# The modules, decompressed (busybox cannot read .ko.zst or .ko.xz) and ordered
# dependencies first. The dependencies come from each module's "depends=" entry.
insmods=
if [ -n "${KMODULES:-}" ]; then
	norm() { printf %s "$1" | tr - _; }
	unpack() { case $1 in *.zst) zstd -dcq "$1" ;; *.xz) xz -dc "$1" ;; *) cat "$1" ;; esac; }
	find "$KMODULES" -name '*.ko*' | while read -r f; do
		b=$(basename "$f"); b=${b%%.ko*}
		echo "$(norm "$b") $f"
	done >"$work/index"
	: >"$work/seen"
	: >"$work/order"
	visit() ( # visit <module name>: append its dependencies, then it, to order
		grep -qx "$1" "$work/seen" && exit 0
		echo "$1" >>"$work/seen"
		f=$(awk -v n="$1" '$1==n {print $2; exit}' "$work/index")
		[ -n "$f" ] || exit 0 # built into the kernel
		for d in $(unpack "$f" | tr '\0' '\n' | grep -a '^depends=' | head -n 1 | cut -d= -f2 | tr , ' '); do
			visit "$(norm "$d")"
		done
		echo "$f" >>"$work/order"
	)
	for m in $modules; do visit "$(norm "$m")"; done
	while read -r f; do
		b=$(basename "$f"); b=${b%%.ko*}.ko
		unpack "$f" >"$root/m/$b"
		insmods="$insmods
insmod /m/$b || echo \"init: cannot load $b\" >&2"
	done <"$work/order"
else
	echo "warning: no KMODULES, so the guest gets no network and no 9p mounts" >&2
fi

cat >"$root/usr/share/udhcpc/default.script" <<'SCRIPT'
#!/bin/sh
case $1 in
bound|renew)
	ip addr flush dev "$interface" 2>/dev/null
	ip addr add "$ip/${mask:-24}" dev "$interface"
	[ -n "$router" ] && ip route add default via "${router%% *}" dev "$interface"
	;;
esac
SCRIPT
chmod 0755 "$root/usr/share/udhcpc/default.script"

# PID 1: load the drivers, bring the network up, then become the agent, which
# keeps PID 1 (it mounts /proc, /sys and /dev itself) and serves from a child.
cat >"$root/init" <<INIT
#!/bin/busybox sh
export PATH=/bin
mount -t proc proc /proc
mount -t sysfs sysfs /sys
mount -t devtmpfs devtmpfs /dev
$insmods
ip link set lo up
ip link set eth0 up 2>/dev/null && udhcpc -i eth0 -q -n -s /usr/share/udhcpc/default.script >/dev/null 2>&1 &
# The qemu driver puts the agent on a virtio-serial port and says so on the
# command line: the UART costs a port I/O exit per byte, and a loaded guest
# can spin in the kernel's 8250 interrupt handler. virtio_console is built into
# the kernel, so the port shows up shortly after boot; find it by its name.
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
exec /agent
INIT
chmod 0755 "$root/init"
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
  "cmdline": "console=tty0 rdinit=/init panic=-1 loglevel=4",
  "agent_channel": "virtio-serial"
}
JSON
tar -C "$bundle" -czf "$out" manifest.json vmlinuz initrd.img

if command -v sha256sum >/dev/null 2>&1; then sum=$(sha256sum "$out"); else sum=$(shasum -a 256 "$out"); fi
echo "sha256:${sum%% *}"
