#!/bin/sh
# Check pause to disk end to end on this host, against the real backroom binary.
#
#   scripts/verify-save-state.sh [-c backroom.yaml] [-b backroom] [-t FILE]
#
# It boots the VM the definition names, puts a marker file and a running process in
# the guest's MEMORY (a tmpfs path, not the disk), runs `pause --save`, and then checks
# that
#
#   1. the VM is `saved` and nothing is running for it any more,
#   2. exec on it is refused with the `saved` error,
#   3. snapshot is refused with the `saved` error,
#   4. `resume` brings the guest back with the marker, the process and a
#      continuing uptime,
#   5. a state whose disk or boot file changed is refused with `saved_stale`, is
#      kept, and `up --fresh` then boots the VM from its disk without the marker.
#
# The VM is deleted at the end (and at the start, if a previous run left one).
# Exit 0 means every check passed; a failed check prints FAIL and exits 1.
#
# The guest needs a shell, `sleep`, `cat` and /tmp in memory (any image the agent
# runs in does). -t names the file to touch for the stale check; it defaults to
# a file of the VM under the state directory.
set -u

cfg=backroom.yaml
bin=${BACKROOM:-backroom}
touchfile=
while getopts c:b:t: opt; do
	case $opt in
	c) cfg=$OPTARG ;;
	b) bin=$OPTARG ;;
	t) touchfile=$OPTARG ;;
	*) echo "usage: $0 [-c backroom.yaml] [-b backroom] [-t FILE]" >&2; exit 2 ;;
	esac
done

[ -f "$cfg" ] || { echo "no definition at $cfg (use -c)" >&2; exit 2; }
name=$(awk '/^name:/ { gsub(/["'"'"']/, "", $2); print $2; exit }' "$cfg")
[ -n "$name" ] || { echo "no name: in $cfg" >&2; exit 2; }

fails=0
pass() { printf 'PASS %s\n' "$1"; }
fail() { printf 'FAIL %s\n' "$1"; fails=$((fails + 1)); }
bk() { "$bin" --config "$cfg" "$@"; }
need() { # need DESC CMD...: the command must succeed
	desc=$1; shift
	if "$@" >/dev/null 2>&1; then pass "$desc"; else fail "$desc"; fi
}
state() { bk -o json status "$name" 2>/dev/null | sed -n 's/.*"state": *"\([a-z]*\)".*/\1/p'; }
errcode() { # errcode CMD...: the JSON error code of a failing backroom command
	"$@" 2>&1 >/dev/null | sed -n 's/.*"code": *"\([a-z_]*\)".*/\1/p'
}

cleanup() { bk down "$name" >/dev/null 2>&1; }
trap cleanup EXIT INT TERM
cleanup

echo "== boot $name"
bk up || { echo "FAIL up"; exit 1; }
marker="saved-$$-$(date +%s)"
bk exec "$name" -- sh -c "echo $marker > /tmp/bk-marker; nohup sleep 100000 >/dev/null 2>&1 & echo \$! > /tmp/bk-sleeper; cat /proc/uptime" >/dev/null ||
	{ echo "FAIL could not write the marker in the guest"; exit 1; }
up1=$(bk exec "$name" -- sh -c "cut -d. -f1 /proc/uptime")

echo "== pause --save"
# --fresh below boots from the disk as it is, like a VM that lost power: let the
# guest write out what it holds first, as a real user would.
bk exec "$name" -- sync >/dev/null 2>&1
need "pause --save" bk pause --save "$name"
[ "$(state)" = saved ] && pass "status is saved" || fail "status is saved (got '$(state)')"
bk -o json ls | grep -q '"state": *"saved"' && pass "ls shows saved" || fail "ls shows saved"
[ "$(errcode bk -o json exec "$name" -- true)" = saved ] && pass "exec is refused with code saved" || fail "exec is refused with code saved"
[ "$(errcode bk -o json snapshot create verify-snap "$name")" = saved ] && pass "snapshot is refused with code saved" || fail "snapshot is refused with code saved"

echo "== no hypervisor process is left for the VM"
if pgrep -f "(vms/$name( |\$)|-name $name( |\$))" >/dev/null 2>&1; then
	fail "a process for $name still runs (the memory is meant to be on disk, not in a process)"
else
	pass "nothing runs for $name"
fi

echo "== resume from disk"
need "resume" bk resume "$name"
[ "$(state)" = running ] && pass "status is running" || fail "status is running (got '$(state)')"
got=$(bk exec "$name" -- cat /tmp/bk-marker 2>/dev/null)
[ "$got" = "$marker" ] && pass "the marker in guest memory survived" || fail "the marker survived (got '$got', want '$marker')"
pidline=$(bk exec "$name" -- sh -c 'kill -0 "$(cat /tmp/bk-sleeper)" && echo alive' 2>/dev/null)
[ "$pidline" = alive ] && pass "the background process survived" || fail "the background process survived"
up2=$(bk exec "$name" -- sh -c "cut -d. -f1 /proc/uptime")
[ "${up2:-0}" -ge "${up1:-0}" ] && pass "uptime continued ($up1 -> $up2)" || fail "uptime continued ($up1 -> $up2)"

echo "== a stale state is refused"
bk exec "$name" -- sync >/dev/null 2>&1
need "pause --save again" bk pause --save "$name"
if [ -z "$touchfile" ]; then
	for home in "${BACKROOM_HOME:-}" "$HOME/Library/Application Support/backroom" "${XDG_DATA_HOME:-$HOME/.local/share}/backroom"; do
		[ -n "$home" ] || continue
		for f in "$home/vz/vms/$name/kernel" "$home/vz/vms/$name/disk.img" "$home/vms/$name/disk.qcow2"; do
			[ -f "$f" ] && { touchfile=$f; break 2; }
		done
	done
fi
if [ -z "$touchfile" ] || [ ! -f "$touchfile" ]; then
	fail "no file to touch for the stale check; pass -t FILE (a disk or boot file of the VM)"
else
	echo "   touching $touchfile"
	touch "$touchfile"
	[ "$(errcode bk -o json resume "$name")" = saved_stale ] && pass "resume is refused with code saved_stale" || fail "resume is refused with code saved_stale"
	[ "$(state)" = saved ] && pass "the refused state is kept" || fail "the refused state is kept (got '$(state)')"
	need "up --fresh" bk up --fresh
	[ "$(state)" = running ] && pass "up --fresh boots the VM" || fail "up --fresh boots the VM (got '$(state)')"
	got=$(bk exec "$name" -- cat /tmp/bk-marker 2>/dev/null)
	[ -z "$got" ] && pass "the old memory is gone after --fresh" || fail "the old memory is gone after --fresh (got '$got')"
fi

echo
if [ "$fails" -eq 0 ]; then echo "all checks passed"; else echo "$fails check(s) failed"; exit 1; fi
