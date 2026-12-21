#!/bin/sh
# Boot an image bundle on a remote hypervisor through the real backroom CLI and
# check what the remote drivers promise: doctor --config accepts it, `up`
# boots it and the guest agent answers over the guest's first serial port,
# exec, stdin and cp work, and (for a disk image) snapshot, restore and branch
# keep guest state. Everything it creates is deleted again, on success or not.
#
# Usage: images/linux-amd64-disk/verify-remote.sh <proxmox|libvirt> <bundle.tar.gz> [disk|kernel]
#
#   disk    (default) a bundle from images/linux-amd64-disk/build.sh: also checks the
#           root device, that the kernel console is off the agent's port, the
#           growth of the root to resources.disk and state across snapshot,
#           restore and branch
#   kernel  a kernel-only bundle such as images/minimal (libvirt only): boots it
#           from the kernel and initramfs the host uploaded
#
# Settings come from the environment as for any remote driver (see
# docs/backends/proxmox.md and docs/backends/libvirt.md). Other variables:
#   BACKROOM        the backroom binary, default bin/backroom
#   BACKROOM_REMOTE_OWNER  set one (default: this script's own, ver-<pid>) so a leak is easy to find
#   VERIFY_DISK     resources.disk, default 6GiB; VERIFY_MEMORY default 1GiB
#   BACKROOM_BOOT_TIMEOUT  how long to wait for the agent, default 10m here
set -eu

kind=${1:?usage: verify-remote.sh <proxmox|libvirt> <bundle.tar.gz> [disk|kernel]}
bundle=${2:?usage: verify-remote.sh <proxmox|libvirt> <bundle.tar.gz> [disk|kernel]}
mode=${3:-disk}
case $kind in proxmox | libvirt) ;; *) echo "kind must be proxmox or libvirt, got $kind" >&2; exit 2 ;; esac
case $mode in disk | kernel) ;; *) echo "mode must be disk or kernel, got $mode" >&2; exit 2 ;; esac
[ -f "$bundle" ] || { echo "no such bundle: $bundle" >&2; exit 2; }
bk=${BACKROOM:-bin/backroom}
command -v "$bk" >/dev/null 2>&1 || [ -x "$bk" ] || { echo "backroom binary $bk not found; run make build" >&2; exit 2; }

BACKROOM_HOME=$(mktemp -d)
export BACKROOM_HOME
export BACKROOM_REMOTE_OWNER=${BACKROOM_REMOTE_OWNER:-ver-$$}
export BACKROOM_BOOT_TIMEOUT=${BACKROOM_BOOT_TIMEOUT:-10m}
name=verify-$$
cfg=$BACKROOM_HOME/backroom.yaml
cat >"$cfg" <<YAML
version: 1
name: $name
backend: $kind
image: {name: verify-image, tag: test}
resources: {cpus: 2, memory: ${VERIFY_MEMORY:-1GiB}, disk: ${VERIFY_DISK:-6GiB}}
YAML

b() { "$bk" -c "$cfg" "$@"; }
pass() { printf 'PASS %s\n' "$1"; }
fail() { printf 'FAIL %s\n' "$1" >&2; exit 1; }
guest() { b exec "$1" -- sh -c "$2"; }

cleanup() {
	status=$?
	for n in "$name-branch" "$name"; do b down "$n" >/dev/null 2>&1 || true; done
	rm -rf "$BACKROOM_HOME"
	[ "$status" -eq 0 ] && echo "all checks passed" || echo "FAILED (exit $status); owner $BACKROOM_REMOTE_OWNER: backroom reap --dry-run --owner $BACKROOM_REMOTE_OWNER --all lists anything left; the same command without --dry-run removes it" >&2
}
trap cleanup EXIT

b image import "$bundle" verify-image:test >/dev/null
pass "image import"

b doctor >/dev/null || { b doctor || true; fail "doctor --config"; }
pass "doctor --config accepts the image on $kind"

b up --wait >/dev/null || fail "up --wait (the guest agent did not answer on the first serial port)"
pass "up: the guest booted and the agent answers over the serial relay"

[ "$(guest "$name" 'uname -m')" = x86_64 ] || fail "uname -m is not x86_64"
pass "exec"

out=$(printf 'from stdin\n' | b exec "$name" -- cat) && [ "$out" = "from stdin" ] || fail "exec stdin: got '$out'"
pass "exec reads stdin"

src=$(mktemp)
printf 'copied\n' >"$src"
b cp "$src" "$name:/tmp/verify.txt" >/dev/null || fail "cp to the guest"
[ "$(guest "$name" 'cat /tmp/verify.txt')" = copied ] || fail "cp: the file differs in the guest"
rm -f "$src"
pass "cp"

if [ "$mode" = disk ]; then
	cmdline=$(guest "$name" 'cat /proc/cmdline')
	case $cmdline in *ttyS*) fail "the kernel console is on a serial port, which the agent owns: $cmdline" ;; esac
	pass "the kernel console is off the agent's serial port"

	root=$(guest "$name" 'findmnt -n -o SOURCE /')
	case $root in /dev/sda3 | /dev/vda3) pass "root is $root" ;; *) fail "root is $root, want the third partition of the boot disk" ;; esac

	kb=$(guest "$name" 'df -k --output=size / | tail -n 1 | tr -d " "')
	[ "$kb" -ge 5242880 ] || fail "root filesystem is $kb KiB; it should have grown past 5 GiB"
	pass "root grew to the VM's disk ($kb KiB)"

	guest "$name" 'echo before > /root/state.txt; sync' || fail "write the state before the snapshot"
	b snapshot create --stop s1 "$name" >/dev/null || fail "snapshot"
	b up >/dev/null || fail "up after snapshot"
	guest "$name" 'echo changed > /root/state.txt; echo late > /root/late.txt; sync' || fail "change the state after the snapshot"
	b restore --stop s1 "$name" >/dev/null || fail "restore"
	b up >/dev/null || fail "up after restore"
	[ "$(guest "$name" 'cat /root/state.txt; test -e /root/late.txt && echo LATE || true')" = before ] || fail "restore did not bring back the snapshot"
	pass "snapshot and restore"

	b branch --stop "$name-branch" "$name" >/dev/null || fail "branch"
	b up "$name-branch" >/dev/null || fail "up branch"
	[ "$(guest "$name-branch" 'cat /root/state.txt')" = before ] || fail "the branch lacks the snapshot's file"
	pass "branch"
	b down "$name-branch" >/dev/null || fail "down the branch"
else
	[ "$kind" = libvirt ] || fail "a kernel-only bundle runs on libvirt only"
	[ "$(guest "$name" 'cat /proc/cmdline')" != "" ] || fail "empty kernel command line"
	pass "the guest booted from the kernel and initramfs the host uploaded"
fi

b down >/dev/null || fail "down"
pass "down"
left=$(b ls --output text 2>/dev/null | grep -c "$name" || true)
[ "$left" -eq 0 ] || fail "$left guest(s) left after down"
pass "nothing left behind"
