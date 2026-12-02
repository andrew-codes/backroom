#!/bin/sh
# Check the utm backend end to end against a real UTM, with the real backroom binary.
#
#   scripts/verify-utm.sh [-b backroom] [-i BUNDLE] [-n NAME] [-k] [-f FOCUS_SCRIPT]
#
#   -b  the backroom binary (default: backroom on PATH, or $BACKROOM)
#   -i  an image bundle to import first, as uefi:1 (skip when `backroom image ls`
#       already has uefi:1, or use -I to name another image)
#   -I  image reference to use, default uefi:1
#   -n  VM name, default utmv<pid>: unique per run, so a VM an earlier run left in UTM (even a
#       ghost entry UTM cannot delete) never collides. <name>2 is the branch, <name>p and
#       <name>pb the VM of the port forward step and its branch; only these are removed.
#   -k  keep the VMs and the log directory at the end (default: delete the VMs)
#   -f  the no-host-focus script, default scripts/verify-no-host-focus.sh next to this one
#
# It needs an Apple silicon Mac with UTM 5+ and a bundle that boots under UEFI and runs
# backroom-agent on its first serial port (docs/backends/utm.md, "The image"). The first
# osascript call asks for the Automation permission for UTM: accept it. Do not touch the
# mouse or switch windows during the focus step.
#
# It runs the steps of docs/backends/utm.md ("Verify on a Mac") and then the ones the
# driver's riskiest scripts need (drive growth, the serial port edit of a branch, port
# forwards, restore). Every step prints PASS or FAIL. After a FAIL the raw output of the
# step is printed, and the raw osascript view of the VM is dumped, so one run gives
# everything needed to fix the driver. Exit 0 means every step passed.
#
# Paste the whole output (and the path of the log directory it prints first) in issue 103.
set -u

bin=${BACKROOM:-backroom}
bundle=
ref=uefi:1
name=utmv$$
keep=0
here=$(cd "$(dirname "$0")" && pwd)
focus=$here/verify-no-host-focus.sh
while getopts b:i:I:n:kf: opt; do
	case $opt in
	b) bin=$OPTARG ;;
	i) bundle=$OPTARG ;;
	I) ref=$OPTARG ;;
	n) name=$OPTARG ;;
	k) keep=1 ;;
	f) focus=$OPTARG ;;
	*) sed -n '2,24p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
	esac
done

[ "$(uname -s)" = Darwin ] || { echo "the utm backend runs on macOS only" >&2; exit 2; }
command -v "$bin" >/dev/null 2>&1 || [ -x "$bin" ] || { echo "no backroom binary at $bin (use -b)" >&2; exit 2; }
command -v osascript >/dev/null 2>&1 || { echo "osascript not found" >&2; exit 2; }
case $bin in */*) bin=$(cd "$(dirname "$bin")" && pwd)/$(basename "$bin") ;; esac

work=$(mktemp -d "${TMPDIR:-/tmp}/verify-utm.XXXXXX") || exit 2
cfg=$work/utm.yaml
branch=${name}2
ports=${name}p
img_name=${ref%%:*}
img_tag=${ref#*:}
[ "$img_tag" = "$ref" ] && img_tag=latest

# image_disk_format prints the disk_format of the image $ref: from the bundle given
# with -i, else from the image store. Empty when it cannot be found.
image_disk_format() {
	m=
	if [ -n "$bundle" ]; then
		m=$(tar -xzOf "$bundle" manifest.json 2>/dev/null || tar -xzOf "$bundle" ./manifest.json 2>/dev/null)
	fi
	if [ -z "$m" ]; then
		hex=$("$bin" -o json image ls 2>/dev/null | awk -v n="$img_name" -v t="$img_tag" '
			/"name":/ { gsub(/[",]/, "", $2); cn = $2 }
			/"tag":/ { gsub(/[",]/, "", $2); ct = $2 }
			/"digest":/ { gsub(/[",]/, "", $2); if (cn == n && ct == t) { sub(/^sha256:/, "", $2); print $2; exit } }')
		home=${BACKROOM_HOME:-$HOME/Library/Application Support/backroom}
		[ -n "$hex" ] && m=$(cat "$home/images/blobs/$hex/manifest.json" 2>/dev/null)
	fi
	printf '%s' "$m" | sed -n 's/.*"disk_format"[[:space:]]*:[[:space:]]*"\([a-z0-9]*\)".*/\1/p' | head -n 1
}

fails=0
n=0
pass() { printf 'PASS %s\n' "$1"; }
info() { printf 'INFO %s\n' "$1"; }
skip() { printf 'SKIP %s\n' "$1"; }
fail() { # fail DESC [LOGFILE]
	printf 'FAIL %s\n' "$1"
	fails=$((fails + 1))
	if [ -n "${2:-}" ] && [ -s "$2" ]; then
		echo "---- raw output ($2) ----"
		sed 's/^/  | /' "$2"
		echo "----"
	fi
}
# step DESC CMD...: the command must succeed; its output is kept in $work/NN.log.
step() {
	desc=$1; shift
	n=$((n + 1))
	log=$work/$(printf '%02d' "$n").log
	{ printf '$'; printf ' %s' "$@"; echo; } >"$log"
	printf '.... %s (limit %ss)\n' "$desc" "${to:-$STEP_TIMEOUT}"
	"$@" >>"$log" 2>&1
	rc=$?
	if [ "$rc" = 0 ]; then pass "$desc"; else timed_out "$rc" "$log"; fail "$desc" "$log"; hang_dump "$rc" "$log"; return 1; fi
}
# capture DESC CMD...: like step, and the output is left in $out.
capture() {
	desc=$1; shift
	n=$((n + 1))
	log=$work/$(printf '%02d' "$n").log
	{ printf '$'; printf ' %s' "$@"; echo; } >"$log"
	printf '.... %s (limit %ss)\n' "$desc" "${to:-$STEP_TIMEOUT}"
	"$@" >"$work/out" 2>>"$log"
	rc=$?
	if [ "$rc" = 0 ]; then
		out=$(cat "$work/out")
		cat "$work/out" >>"$log"
		pass "$desc"
	else
		cat "$work/out" >>"$log"
		out=
		timed_out "$rc" "$log"
		fail "$desc" "$log"
		hang_dump "$rc" "$log"
		return 1
	fi
}
# Nothing may wait forever: every backroom and osascript call runs under an alarm
# (perl, which macOS ships). A call killed by it exits 142 (SIGALRM). STEP_TIMEOUT
# seconds is the default, $to overrides it for one call.
STEP_TIMEOUT=${STEP_TIMEOUT:-120}
timeout_run() { # timeout_run SECONDS CMD...
	secs=$1; shift
	perl -e 'alarm shift; exec @ARGV or die "exec $ARGV[0]: $!\n"' "$secs" "$@"
}
timed_out() { # timed_out RC LOG: note a killed call in the log
	[ "$1" = 142 ] && echo "TIMED OUT: the command did not finish within ${to:-$STEP_TIMEOUT}s and was killed (STEP_TIMEOUT changes the limit)" >>"$2"
	return 0
}
# hang_dump RC: after a call killed by its time limit, show what could tell why: UTM's
# view of every backroom VM, the emulator processes, and a screenshot of each running
# guest (a wedged guest often shows a kernel message on its console).
hang_dump() {
	# $1 is the exit code, $2 the step's log: a kill by the time limit, or a guest agent
	# that did not answer, both want the picture of what the guest is doing.
	[ "$1" = 142 ] || grep -q 'does not answer\|stopped answering' "${2:-/dev/null}" 2>/dev/null || return 0
	echo "---- the guest does not answer: state of the VMs ----"
	ps -ax -o pid,etime,command | grep -i '[q]emu.*backroom-' | cut -c1-400 | sed 's/^/  ps: /'
	for v in "${ports}b" "$ports" "$branch" "$name"; do
		if utm_has "$v"; then
			dump_utm "$v"
			grep -i 'serial_port\|"state"' "${BACKROOM_HOME:-$HOME/Library/Application Support/backroom}/utm/$v/vm.json" 2>/dev/null | sed "s/^/  backroom's record of $v: /"
			png=$work/hang-$v-$n.png
			if to=30 bk screenshot "$v" --file "$png" >/dev/null 2>&1; then echo "  screenshot of $v: $png (look for a kernel message)"; fi
		fi
	done
	echo "----"
}
bk() { timeout_run "${to:-$STEP_TIMEOUT}" "$bin" -c "$cfg" "$@"; }

# osa SCRIPT: one AppleScript against UTM, raw output on stdout, errors on stderr.
osa() { timeout_run 60 osascript -e "tell application \"UTM\"
$1
end tell"; }

# dump_utm VM: what UTM itself reports for the VM, raw, for the log of a failure.
dump_utm() {
	f=$work/dump-$1.log
	{
		echo "== UTM view of backroom-$1 (raw osascript output)"
		osa "set v to virtual machine named \"backroom-$1\"
return (status of v) as text" 2>&1 | sed 's/^/status: /'
		osa "set v to virtual machine named \"backroom-$1\"
return configuration of v" 2>&1 | sed 's/^/configuration: /'
		osa "set v to virtual machine named \"backroom-$1\"
set o to \"\"
repeat with s in serial ports of v
set o to o & (interface of s as text) & \" \" & (address of s) & \":\" & (port of s) & linefeed
end repeat
return o" 2>&1 | sed 's/^/serial ports: /'
		osa "return name of virtual machines" 2>&1 | sed 's/^/vms: /'
		sd=${BACKROOM_HOME:-$HOME/Library/Application Support/backroom}
		echo "== backroom state under $sd/utm"
		ls -la "$sd/utm" 2>&1 | sed 's/^/state: /'
		ls -la "$sd/utm/$1" 2>&1 | sed 's/^/state of the VM: /'
		echo "== UTM library"
		ls -la "$HOME/Library/Containers/com.utmapp.UTM/Data/Documents" 2>&1 | sed 's/^/library: /'
	} >"$f"
	echo "---- UTM view of backroom-$1 ($f) ----"
	sed 's/^/  | /' "$f"
	echo "----"
}

# utm_names prints the names of UTM's virtual machines, one per line; it fails when UTM
# does not answer. utm_has NAME tests for exactly that name (backroom-utmbox is not
# backroom-utmbox2).
utm_names() { osa 'set o to ""
repeat with v in virtual machines
set o to o & (name of v) & linefeed
end repeat
return o'; }
utm_has() { names=$(utm_names 2>/dev/null) && printf '%s\n' "$names" | grep -Fxq "backroom-$1"; }

# clean_vm NAME: remove what backroom and UTM hold for the VM NAME and say what was
# removed: backroom's record (down), the VM in UTM (stopped, then deleted, and checked
# to be gone), and a bundle UTM keeps on disk but no longer lists (left by an
# interrupted create). Only the names this script itself uses are passed to it. The
# bundle is at
#   ~/Library/Containers/com.utmapp.UTM/Data/Documents/backroom-NAME.utm
# Sets clean_failed=1 when a VM could not be removed.
clean_failed=0
clean_vm() {
	if [ -f "$cfg" ]; then "$bin" -c "$cfg" down "$1" >/dev/null 2>&1; else "$bin" down "$1" >/dev/null 2>&1; fi
	if utm_has "$1"; then
		echo "  cleanup: UTM still has backroom-$1 ($(osa "return (status of virtual machine named \"backroom-$1\") as text" 2>&1)): stopping and deleting it"
		osa "stop virtual machine named \"backroom-$1\" by kill" >/dev/null 2>&1
		for _ in 1 2 3 4 5 6 7 8 9 10; do
			osa "if exists virtual machine named \"backroom-$1\" then delete virtual machine named \"backroom-$1\"" >/dev/null 2>&1
			utm_has "$1" || break
			sleep 1
		done
		if utm_has "$1"; then
			echo "  cleanup: FAILED to delete backroom-$1 from UTM; delete it by hand (see docs/backends/utm.md)"
			clean_failed=1
		else
			echo "  cleanup: removed backroom-$1 from UTM"
		fi
	fi
	# backroom's state directory of the VM, which an interrupted run can leave without a record
	sd="${BACKROOM_HOME:-$HOME/Library/Application Support/backroom}/utm/$1"
	if [ -e "$sd" ]; then rm -rf "$sd"; echo "  cleanup: removed backroom's state $sd"; fi
	# only when UTM answered and does not list the VM: never remove the bundle of a listed one
	bd="$HOME/Library/Containers/com.utmapp.UTM/Data/Documents/backroom-$1.utm"
	if utm_names >/dev/null 2>&1 && ! utm_has "$1" && [ -e "$bd" ]; then rm -rf "$bd"; echo "  cleanup: removed the orphaned bundle $bd"; fi
}
# clean_all removes every VM the script can create: the VM, its branch, and the VM of
# the port forward step with its branch.
clean_all() { for v in "${ports}b" "$ports" "$branch" "$name"; do clean_vm "$v"; done; }

cleanup() {
	if [ "$keep" = 1 ]; then
		echo "kept: VMs $name, $branch, $ports and logs in $work"
		return
	fi
	clean_all
	echo "logs: $work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

echo "== log directory: $work"
echo "== host"
{
	sw_vers 2>&1
	uname -m
	"$bin" version 2>&1
} | sed 's/^/  /'
if ! osascript -e 'id of application "UTM"' >/dev/null 2>&1; then
	echo "FAIL UTM is not installed (brew install --cask utm), or macOS cannot find it" >&2
	exit 2
fi

echo "== preflight"
n=$((n + 1)); log=$work/preflight.log
if osa 'return (UTM version) & " " & (count of virtual machines) & " vms"' >"$log" 2>&1; then
	pass "osascript can drive UTM ($(cat "$log"))"
else
	fail "osascript can drive UTM (accept the Automation prompt, start UTM once with: open -a UTM)" "$log"
	exit 1
fi
[ "$(uname -m)" = arm64 ] && pass "Apple silicon" || info "not Apple silicon: x86-64 host"
step "doctor" "$bin" doctor
"$bin" doctor 2>&1 | grep -i utm | sed 's/^/  /'

echo "== image"
if [ -n "$bundle" ]; then
	step "image import $bundle $ref" "$bin" image import "$bundle" "$ref" || exit 1
fi

# UTM grows qcow2 drives only, and refuses a larger resources.disk for a raw image
# (the image of `make linux-arm64-disk-image` is raw). Ask for growth only when the
# image's disk_format is qcow2.
fmt=$(image_disk_format)
case $fmt in
qcow2) disk=", disk: 8GiB"; info "image disk_format is qcow2: the definition asks for resources.disk 8GiB" ;;
*) disk=""; info "image disk_format is ${fmt:-unknown} (not qcow2): no resources.disk growth; see docs/backends/utm.md to repack it as qcow2" ;;
esac
cat >"$cfg" <<YAML
version: 1
name: $name
backend: utm
image: {name: $img_name, tag: "$img_tag"}
resources: {cpus: 2, memory: 2GiB$disk}
YAML
cat >"$work/ports.yaml" <<YAML
version: 1
name: $ports
backend: utm
image: {name: $img_name, tag: "$img_tag"}
resources: {cpus: 2, memory: 2GiB}
ports:
  - host: 18080
    guest: 80
YAML
# Never leave a VM of an earlier run behind (the definitions exist by now, so down finds them).
clean_all
n=$((n + 1)); log=$work/leftovers.log
{ echo "UTM lists:"; utm_names 2>&1; echo "backroom lists:"; "$bin" -o json ls 2>&1; } >"$log"
left=0
for v in "${ports}b" "$ports" "$branch" "$name"; do
	if utm_has "$v"; then left=1; fi
	if "$bin" -o json ls 2>/dev/null | grep -q "\"$v\""; then left=1; fi
done
if [ "$left" = 0 ] && [ "$clean_failed" = 0 ]; then pass "no VM of an earlier run is left in UTM or in backroom"; else fail "a VM of an earlier run is still there after cleanup" "$log"; echo "stopping: delete it by hand first (docs/backends/utm.md, Clean up by hand)"; exit 1; fi
step "doctor --config" "$bin" doctor --config "$cfg" || { echo "stopping: the definition is not usable"; exit 1; }

echo "== up $name"
to=300
if ! step "up" bk up; then
	to=
	dump_utm "$name"
	echo "stopping: nothing else can run without a started guest"
	exit 1
fi
to=
step "status is running" sh -c "'$bin' -c '$cfg' -o json status $name | grep -q '\"state\": *\"running\"'"
capture "exec (uname -a)" bk exec "$name" -- uname -a && info "guest: $out"
if capture "exec returns a multi-line result" bk exec "$name" -- sh -c 'echo one; echo two'; then
	[ "$(printf '%s' "$out" | wc -l | tr -d ' ')" -ge 1 ] || fail "exec output has both lines (got '$out')"
fi

echo "== drive growth (resources.disk 8GiB, update configuration)"
if [ "$fmt" = qcow2 ]; then
	capture "guest sees its disk" bk exec "$name" -- sh -c 'cat /sys/block/*/size' || true
	big=0
	for s in $out; do [ "$s" -ge 15000000 ] 2>/dev/null && big=1; done
	[ "$big" = 1 ] && pass "a block device has 8GiB (or close): sectors $(echo $out | tr '\n' ' ')" || { fail "a block device of about 8GiB (the image disk is smaller: growth through update configuration did not take)"; echo "  | sizes in 512-byte sectors: $out"; dump_utm "$name"; }
else
	skip "drive growth: the image disk is ${fmt:-of unknown format}, UTM grows qcow2 drives only (repack the image as qcow2 to run this step)"
fi

echo "== serial port as UTM sees it"
n=$((n + 1)); log=$work/serial.log
osa "set v to virtual machine named \"backroom-$name\"
set o to \"\"
repeat with s in serial ports of v
set o to o & (interface of s as text) & \" \" & (port of s) & linefeed
end repeat
return o" >"$log" 2>&1
if grep -q '[0-9]' "$log"; then pass "UTM lists the serial port: $(tr '\n' ' ' <"$log")"; else fail "UTM lists the serial port" "$log"; fi

echo "== screenshot (capture screen)"
shot=$work/shot.png
if step "screenshot --file" bk screenshot "$name" --file "$shot"; then
	[ -s "$shot" ] && pass "screenshot file is not empty ($(wc -c <"$shot" | tr -d ' ') bytes)" || fail "screenshot file is not empty"
	[ "$(head -c 4 "$shot" | od -An -tx1 | tr -d ' \n')" = 89504e47 ] && pass "screenshot is a PNG" || fail "screenshot is a PNG"
else
	info "capture screen failed: if the message mentions permission or sandbox, UTM could not write the path (see docs: sandbox)"
	dump_utm "$name"
fi
sum1=$(shasum "$shot" 2>/dev/null | cut -d' ' -f1)

echo "== input (scan codes, no host focus)"
step "input type" bk input type "$name" "echo hi"
step "input key enter" bk input key "$name" enter
step "input click" bk input click "$name" 10 10
sleep 2
if bk screenshot "$name" --file "$work/shot2.png" >"$work/shot2.log" 2>&1; then
	sum2=$(shasum "$work/shot2.png" | cut -d' ' -f1)
	[ "$sum1" != "$sum2" ] && pass "the screen changed after typing" || info "the screen did not change after typing (no console on the display?): look at $shot and $work/shot2.png"
fi
if [ -x "$focus" ] || [ -f "$focus" ]; then
	n=$((n + 1)); log=$work/focus.log
	timeout_run 300 bash "$focus" -b "$bin" -c "$cfg" "$name" >"$log" 2>&1
	rc=$?
	case $rc in
	142) fail "host focus check timed out after 300s" "$log" ;;
	0) pass "host focus and pointer unchanged (verify-no-host-focus.sh)" ;;
	2) fail "host focus check gave no verdict (exit 2)" "$log" ;;
	*) fail "host focus or pointer changed (verify-no-host-focus.sh exit $rc)" "$log" ;;
	esac
else
	info "no focus script at $focus: skipped"
fi

echo "== snapshot, branch and restore"
marker=before-$$
snap_ok=0
step "write a marker before the snapshot" bk exec "$name" -- sh -c "echo $marker > /var/tmp/bk-marker && sync"
if step "snapshot create before --stop" bk snapshot create before "$name" --stop; then
	capture "snapshot ls shows it" bk snapshot ls "$name" && {
		if printf '%s' "$out" | grep -q before; then pass "snapshot 'before' is listed"; snap_ok=1; else fail "snapshot 'before' is listed (got: $out)"; fi
	}
else
	dump_utm "$name"
fi
step "branch $branch" bk branch "$branch" "$name" || dump_utm "$branch"
to=300
if step "up $branch (own agent port: the serial port edit)" bk up "$branch"; then
	to=
	capture "exec in the branch" bk exec "$branch" -- uname -a
	if capture "branch has the source's marker" bk exec "$branch" -- cat /var/tmp/bk-marker; then
		[ "$out" = "$marker" ] && pass "marker is the source's" || fail "marker is the source's (got '$out')"
	fi
else
	to=
	dump_utm "$branch"
	dump_utm "$name"
fi
step "down $branch" bk down "$branch"
if [ "$snap_ok" = 1 ]; then
	to=300
	if step "up $name again" bk up "$name"; then
		to=
		step "write a marker after the snapshot" bk exec "$name" -- sh -c 'echo after > /var/tmp/bk-after'
		step "sync the guest disk" bk exec "$name" -- sync
	else
		to=
		dump_utm "$name"
	fi
	step "restore before --stop" bk restore before "$name" --stop || dump_utm "$name"
	to=300
	if step "up $name after restore" bk up "$name"; then
		to=
		if capture "the marker from before is back" bk exec "$name" -- cat /var/tmp/bk-marker; then
			[ "$out" = "$marker" ] && pass "marker survived the restore" || fail "marker survived the restore (got '$out')"
		fi
		n=$((n + 1)); log=$work/after.log
		if bk exec "$name" -- test -e /var/tmp/bk-after >"$log" 2>&1; then fail "the write after the snapshot is gone"; else pass "the write after the snapshot is gone"; fi
	else
		to=
		dump_utm "$name"
	fi
else
	skip "restore and the markers around it: the snapshot was not created or not listed"
fi

echo "== stop"
step "down $name" bk down "$name"
n=$((n + 1)); log=$work/gone.log
utm_names >"$log" 2>&1
if utm_has "$name"; then fail "the VM is deleted from UTM" "$log"; else pass "the VM is deleted from UTM"; fi

echo "== port forwards (emulated network) and branch without them"
cp "$cfg" "$work/main.yaml"
cfg=$work/ports.yaml
to=300
if step "up with ports" bk up; then
	to=
	capture "exec with an emulated NIC" bk exec "$ports" -- uname -a
	dump_utm "$ports" >/dev/null 2>&1
	grep -q 18080 "$work/dump-$ports.log" && pass "UTM has the 18080 forward" || fail "UTM has the 18080 forward" "$work/dump-$ports.log"
	step "branch of a guest with forwards" bk branch "${ports}b" "$ports" --stop
	to=300
	if step "up the branch (forwards cleared, serial port moved)" bk up "${ports}b"; then
		to=
		capture "exec in the branch" bk exec "${ports}b" -- uname -a
	else
		to=
		dump_utm "${ports}b"
	fi
	step "down ${ports}b" bk down "${ports}b"
else
	to=
	dump_utm "$ports"
fi
step "down $ports" bk down "$ports"
osa "if exists virtual machine named \"backroom-${ports}b\" then delete virtual machine named \"backroom-${ports}b\"" >/dev/null 2>&1

echo
if [ "$fails" -eq 0 ]; then
	echo "ALL PASSED (logs: $work)"
	exit 0
fi
echo "$fails step(s) FAILED. Paste this whole output into issue 103 (logs: $work)."
exit 1
