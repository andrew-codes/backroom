#!/bin/sh
# Check pause to disk end to end on this host, against the real backroom binary.
#
#   scripts/verify-save-state.sh [-c backroom.yaml] [-b backroom] [-g linux|windows] [-t FILE] [-s SECONDS]
#
# It boots the VM the definition names, puts a marker and a running process in
# the guest's MEMORY (a tmpfs file on Linux, the command line of a background
# PowerShell on Windows: never the disk), runs `pause --save`, and then checks
# that
#
#   1. the VM is `saved` and nothing is running for it any more,
#   2. exec on it is refused with the `saved` error,
#   3. snapshot is refused with the `saved` error,
#   4. `resume` brings the guest back with the marker, the process and a
#      continuing uptime,
#   4b. the guest clock after `resume` is within -s seconds (default 5) of the
#      host's. The VM stays saved for longer than that first, so this only holds
#      when backroom stepped the clock (a guest that was merely resumed is behind),
#   5. `down --keep` stops a running VM the same way and keeps it: the VM stays
#      in `ls` as `saved`, nothing runs for it, a second `down --keep` changes
#      nothing, a branch of it is refused with `saved`, and `resume`
#      brings the same guest memory back,
#   6. a state whose disk or boot file changed is refused with `saved_stale`, is
#      kept, and `up --fresh` then boots the VM from its disk without the marker.
#
# The VM is deleted at the end (and at the start, if a previous run left one).
# Exit 0 means every check passed; a failed check prints FAIL and exits 1.
#
# A Linux guest needs a shell, `sleep`, `cat` and /tmp in memory (any image the
# agent runs in does). A Windows guest needs PowerShell (every Windows image
# has it). -g says which one the guest is; the default asks the guest (`cmd /c
# ver` works only on Windows). -t names the file to touch for the stale check;
# it defaults to a file of the VM under the state directory.
set -u

cfg=backroom.yaml
bin=${BACKROOM:-backroom}
touchfile=
guest=
tol=5
while getopts c:b:g:t:s: opt; do
	case $opt in
	c) cfg=$OPTARG ;;
	b) bin=$OPTARG ;;
	g) guest=$OPTARG ;;
	t) touchfile=$OPTARG ;;
	s) tol=$OPTARG ;;
	*) echo "usage: $0 [-c backroom.yaml] [-b backroom] [-g linux|windows] [-t FILE] [-s SECONDS]" >&2; exit 2 ;;
	esac
done

case $guest in
'' | linux | windows) ;;
*) echo "-g wants linux or windows, got '$guest'" >&2; exit 2 ;;
esac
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

# What differs between a Linux and a Windows guest. Windows has no memory-only
# file, so its marker is the command line of a background PowerShell, which the
# power cut of `up --fresh` takes away and a flushed disk cannot bring back.
# Windows output carries \r, which is stripped. A script has single quotes only,
# so it survives the quoting of a command line.
ps() { bk exec "$name" -- powershell -NoProfile -NonInteractive -Command "$1" 2>/dev/null | tr -d '\r'; }
holder='Get-CimInstance Win32_Process | Where-Object { $_.Name -eq '"'powershell.exe'"' -and $_.ProcessId -ne $PID -and $_.CommandLine -like '"'*MARK*'"' }'
g_plant() { # g_plant MARKER: keep MARKER and a process in guest memory
	if [ "$guest" = windows ]; then
		ps "Start-Process powershell -WindowStyle Hidden -ArgumentList '-NoProfile','-Command','Start-Sleep -Seconds 100000 #$1'" >/dev/null
		[ "$(g_marker "$1")" = "$1" ]
	else
		bk exec "$name" -- sh -c "echo $1 > /tmp/bk-marker; nohup sleep 100000 >/dev/null 2>&1 & echo \$! > /tmp/bk-sleeper" >/dev/null
	fi
}
g_marker() { # g_marker MARKER: print MARKER if the guest still holds it
	if [ "$guest" = windows ]; then
		ps "if (@($(printf '%s' "$holder" | sed "s/MARK/$1/")).Count -gt 0) { '$1' }"
	else
		bk exec "$name" -- cat /tmp/bk-marker 2>/dev/null
	fi
}
g_alive() { # g_alive MARKER: print alive if the planted process still runs
	if [ "$guest" = windows ]; then
		[ "$(g_marker "$1")" = "$1" ] && echo alive
	else
		bk exec "$name" -- sh -c 'kill -0 "$(cat /tmp/bk-sleeper)" && echo alive' 2>/dev/null
	fi
}
g_uptime() { # whole seconds since the guest booted
	if [ "$guest" = windows ]; then
		ps '[int]((Get-Date) - (Get-CimInstance Win32_OperatingSystem).LastBootUpTime).TotalSeconds'
	else
		bk exec "$name" -- sh -c "cut -d. -f1 /proc/uptime"
	fi
}
g_sync() { # flush the guest's disk
	if [ "$guest" = windows ]; then
		ps 'Write-VolumeCache -DriveLetter C' >/dev/null
	else
		bk exec "$name" -- sync >/dev/null 2>&1
	fi
}

guest_epoch() { # the guest's clock in unix seconds, empty when it cannot be read
	if [ "$guest" = windows ]; then
		ps '[DateTimeOffset]::UtcNow.ToUnixTimeSeconds()' | tr -d ' '
	else
		bk exec "$name" -- date +%s 2>/dev/null | tr -d '\r\n '
	fi
}
check_clock() { # the guest clock must be within $tol seconds of the host's
	g=$(guest_epoch); h=$(date +%s)
	case $g in
	'' | *[!0-9]*) fail "guest clock is within ${tol}s of the host (could not read it: '$g')"; return ;;
	esac
	d=$((h - g)); [ "$d" -lt 0 ] && d=$((-d))
	if [ "$d" -le "$tol" ]; then pass "guest clock is within ${tol}s of the host (off by ${d}s)"; else fail "guest clock is within ${tol}s of the host (off by ${d}s: it was not stepped after the restore)"; fi
}

cleanup() { bk down "$name" >/dev/null 2>&1; }
trap cleanup EXIT INT TERM
cleanup

echo "== boot $name"
bk up || { echo "FAIL up"; exit 1; }
if [ -z "$guest" ]; then
	if bk exec "$name" -- cmd /c ver >/dev/null 2>&1; then guest=windows; else guest=linux; fi
fi
echo "   guest: $guest"
marker="saved-$$-$(date +%s)"
g_plant "$marker" || { echo "FAIL could not write the marker in the guest"; exit 1; }
up1=$(g_uptime)

echo "== pause --save"
# --fresh below boots from the disk as it is, like a VM that lost power: let the
# guest write out what it holds first, as a real user would.
g_sync
need "pause --save" bk pause --save "$name"
[ "$(state)" = saved ] && pass "status is saved" || fail "status is saved (got '$(state)')"
bk -o json ls | grep -q '"state": *"saved"' && pass "ls shows saved" || fail "ls shows saved"
[ "$(errcode bk -o json exec "$name" -- hostname)" = saved ] && pass "exec is refused with code saved" || fail "exec is refused with code saved"
[ "$(errcode bk -o json snapshot create verify-snap "$name")" = saved ] && pass "snapshot is refused with code saved" || fail "snapshot is refused with code saved"

echo "== no hypervisor process is left for the VM"
if pgrep -f "(vms/$name( |\$)|-name $name( |\$))" >/dev/null 2>&1; then
	fail "a process for $name still runs (the memory is meant to be on disk, not in a process)"
else
	pass "nothing runs for $name"
fi

echo "== resume from disk"
# Stay saved for longer than the clock tolerance, so a guest whose clock was not
# stepped would be visibly behind.
sleep $((tol + 3))
need "resume" bk resume "$name"
[ "$(state)" = running ] && pass "status is running" || fail "status is running (got '$(state)')"
check_clock
got=$(g_marker "$marker")
[ "$got" = "$marker" ] && pass "the marker in guest memory survived" || fail "the marker survived (got '$got', want '$marker')"
pidline=$(g_alive "$marker")
[ "$pidline" = alive ] && pass "the background process survived" || fail "the background process survived"
up2=$(g_uptime)
[ "${up2:-0}" -ge "${up1:-0}" ] && pass "uptime continued ($up1 -> $up2)" || fail "uptime continued ($up1 -> $up2)"

echo "== down --keep stops the VM and keeps it"
bk exec "$name" -- sync >/dev/null 2>&1
need "down --keep" bk down --keep "$name"
[ "$(state)" = saved ] && pass "the kept VM is saved" || fail "the kept VM is saved (got '$(state)')"
bk -o json ls | grep -q "\"name\": *\"$name\"" && pass "ls still lists the kept VM" || fail "ls still lists the kept VM"
if pgrep -f "(vms/$name( |\$)|-name $name( |\$))" >/dev/null 2>&1; then fail "a process for the kept $name still runs"; else pass "nothing runs for the kept $name"; fi
need "down --keep again leaves it alone" bk down --keep "$name"
[ "$(state)" = saved ] && pass "still saved after the second down --keep" || fail "still saved after the second down --keep (got '$(state)')"
[ "$(errcode bk -o json exec "$name" -- true)" = saved ] && pass "exec on the kept VM is refused with code saved" || fail "exec on the kept VM is refused with code saved"
[ "$(errcode bk -o json branch verify-branch "$name")" = saved ] && pass "a branch of the kept VM is refused with code saved" || fail "a branch of the kept VM is refused with code saved"
need "resume the kept VM" bk resume "$name"
[ "$(state)" = running ] && pass "the kept VM is running again" || fail "the kept VM is running again (got '$(state)')"
got=$(bk exec "$name" -- cat /tmp/bk-marker 2>/dev/null)
[ "$got" = "$marker" ] && pass "the marker survived down --keep and resume" || fail "the marker survived down --keep and resume (got '$got', want '$marker')"
pidline=$(bk exec "$name" -- sh -c 'kill -0 "$(cat /tmp/bk-sleeper)" && echo alive' 2>/dev/null)
[ "$pidline" = alive ] && pass "the background process survived down --keep" || fail "the background process survived down --keep"

echo "== a stale state is refused"
g_sync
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
	got=$(g_marker "$marker")
	[ -z "$got" ] && pass "the old memory is gone after --fresh" || fail "the old memory is gone after --fresh (got '$got')"
fi

echo
if [ "$fails" -eq 0 ]; then echo "all checks passed"; else echo "$fails check(s) failed"; exit 1; fi
