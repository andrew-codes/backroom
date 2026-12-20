#!/bin/sh
# Check the proxmox backend end to end against a real Proxmox VE host, through
# the real backroom CLI. Nothing here fakes the hypervisor.
#
#   scripts/verify-proxmox.sh [-b backroom] [-B bundle.tar.gz | -i name:tag] [-m 1GiB] [-d 6GiB] [-p cpus] [-t boot-timeout] [-S] [-k] [-l logdir]
#
# -b  the backroom binary, default $BACKROOM or bin/backroom
# -B  a disk image bundle to import first (make linux-amd64-disk-image builds one)
# -i  an image already imported with `backroom image import`, as name:tag
#     (one of -B and -i is required)
# -m, -d, -p  guest memory, disk and CPUs (default 1GiB, 6GiB, 2)
# -t  how long `up` may wait for the agent, default 10m (BACKROOM_BOOT_TIMEOUT)
# -S  skip snapshot, branch and restore (a storage that cannot snapshot)
# -k  keep the guest after a failure, running, so you can open its console in the
#     Proxmox UI. The exact guest name and a one-line cleanup command are printed.
#     A guest that booted but whose agent never answers is left running; any other
#     guest is left as it is when a step fails.
# -l  directory for the logs and the console screenshot a failed boot saves
#     (default ./verify-proxmox-logs-<pid>); it is kept, and its path printed
#
# The host comes from the same settings the driver always reads: the
# BACKROOM_PROXMOX_* variables, or BACKROOM_REMOTE_CREDENTIALS (see
# docs/backends/proxmox.md). The script only checks that they are set. It never
# prints the token secret, and backroom never writes it to an error message.
#
# Steps, each PASS or FAIL: doctor, up, ls, exec (output, exit code, stdin), cp
# both ways, snapshot create, snapshot ls, branch, up and exec on the branch,
# restore, pause and pause --save and resume (the remote drivers refuse them;
# the step passes when they are refused with the not_supported error and leave
# the guest running), down. A failed step prints the command's own output, the
# raw API error text, indented. A failed `up` stops the run, as nothing after
# it can work.
#
# Everything it creates is deleted at the end, and when it is interrupted or a
# step fails. The guests carry the owner label ver-<pid>, so
# `backroom reap --dry-run --owner ver-<pid> --all` lists anything a killed run left.
# With -B it imports the bundle into a throwaway BACKROOM_HOME, so your own images
# are not touched. With -i it uses your own image store, where the image must
# already be; it still deletes only the guests and files this run made. Exit 0:
# every step passed. Exit 1: a step failed. Exit 2: bad usage or a missing setting.
# shellcheck disable=SC2329
set -u

bk=${BACKROOM:-bin/backroom}
bundle=
img=
mem=1GiB
disk=6GiB
cpus=2
timeout=10m
skip_snap=0
keep=0
logdir=
usage() { sed -n '2,40p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }
while getopts "b:B:i:m:d:p:t:Skl:h" o; do
	case $o in
	b) bk=$OPTARG ;;
	B) bundle=$OPTARG ;;
	i) img=$OPTARG ;;
	m) mem=$OPTARG ;;
	d) disk=$OPTARG ;;
	p) cpus=$OPTARG ;;
	t) timeout=$OPTARG ;;
	S) skip_snap=1 ;;
	k) keep=1 ;;
	l) logdir=$OPTARG ;;
	*) usage ;;
	esac
done

[ -n "$bundle" ] || [ -n "$img" ] || { echo "give -B <bundle.tar.gz> or -i <name:tag>" >&2; usage; }
[ -z "$bundle" ] || [ -f "$bundle" ] || { echo "no such bundle: $bundle" >&2; exit 2; }
case $img in "" | *:*) ;; *) echo "-i must be <name>:<tag>" >&2; exit 2 ;; esac
[ -x "$bk" ] || command -v "$bk" >/dev/null 2>&1 || { echo "no backroom binary at $bk (run make build, or pass -b)" >&2; exit 2; }
command -v cmp >/dev/null 2>&1 || { echo "cmp is required" >&2; exit 2; }

# Check the settings by name only: their values may be secrets.
if [ -z "${BACKROOM_REMOTE_CREDENTIALS:-}" ]; then
	missing=
	for v in BACKROOM_PROXMOX_URL BACKROOM_PROXMOX_TOKEN_ID BACKROOM_PROXMOX_NODE BACKROOM_PROXMOX_STORAGE; do
		eval "[ -n \"\${$v:-}\" ]" || missing="$missing $v"
	done
	[ -n "${BACKROOM_PROXMOX_TOKEN_SECRET:-}" ] || [ -n "${BACKROOM_PROXMOX_TOKEN_SECRET_FILE:-}" ] ||
		missing="$missing BACKROOM_PROXMOX_TOKEN_SECRET(_FILE)"
	[ -z "$missing" ] || { echo "not set:$missing (see docs/backends/proxmox.md)" >&2; exit 2; }
fi

scratch=$(mktemp -d)
if [ -n "$bundle" ]; then
	BACKROOM_HOME=$(mktemp -d)
	export BACKROOM_HOME
fi
export BACKROOM_REMOTE_OWNER="${BACKROOM_REMOTE_OWNER:-ver-$$}"
export BACKROOM_BOOT_TIMEOUT="$timeout"
name=bkv-$$
branch=$name-b
cfg=$scratch/backroom.yaml
[ -n "$img" ] || img=verify-image:test
cat >"$cfg" <<EOF
version: 1
name: $name
backend: proxmox
image:
  name: ${img%%:*}
  tag: "${img#*:}"
resources:
  cpus: $cpus
  memory: $mem
  disk: $disk
EOF

b() { "$bk" -c "$cfg" "$@"; }
fails=0
out=

[ -n "$logdir" ] || logdir=./verify-proxmox-logs-$$
mkdir -p "$logdir" || { echo "cannot create $logdir" >&2; exit 2; }
export BACKROOM_DIAG_DIR="$logdir"
[ "$keep" = 0 ] || export BACKROOM_KEEP_FAILED=1

cleanup() {
	if [ "$keep" = 1 ] && [ "$fails" -gt 0 ]; then
		echo
		echo "kept for inspection: guest $name (and $branch if it was made) of owner $BACKROOM_REMOTE_OWNER; open its console in the Proxmox UI"
		echo "logs and console screenshots: $logdir"
		echo "remove it when done: $bk reap --owner $BACKROOM_REMOTE_OWNER --all"
	else
		b down "$branch" >/dev/null 2>&1
		b down "$name" >/dev/null 2>&1
		rmdir "$logdir" 2>/dev/null
	fi
	rm -rf "$scratch"
	[ -z "$bundle" ] || rm -rf "$BACKROOM_HOME"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

fail() { # fail TITLE: print the captured output of the failed step
	printf 'FAIL  %s\n' "$1"
	printf '%s\n' "$out" | sed 's/^/      /' | tail -n 80
	printf 'FAIL %s\n%s\n' "$1" "$out" >"$logdir/step-$((fails + 1)).log"
	fails=$((fails + 1))
	return 1
}
step() { # step TITLE CMD...: PASS when the command exits 0
	title=$1
	shift
	if out=$("$@" 2>&1); then printf 'PASS  %s\n' "$title"; else fail "$title"; fi
}
expect() { # expect TITLE WANT CMD...: exit 0 and the output contains WANT
	title=$1
	want=$2
	shift 2
	if out=$("$@" 2>&1) && printf '%s' "$out" | grep -q -- "$want"; then
		printf 'PASS  %s\n' "$title"
	else
		fail "$title (wanted output containing: $want)"
	fi
}
refused() { # refused TITLE CMD...: fails with the not_supported error
	title=$1
	shift
	if out=$("$@" 2>&1); then
		fail "$title (it succeeded; wanted a not_supported refusal)"
	elif printf '%s' "$out" | grep -q 'not_supported'; then
		printf 'PASS  %s (refused with not_supported)\n' "$title"
	else
		fail "$title (wanted a not_supported refusal)"
	fi
}
gexec() { b exec "$1" -- sh -c "$2"; }

echo "owner $BACKROOM_REMOTE_OWNER, guest $name, image $img"

if [ -n "$bundle" ]; then
	step "image import" b image import "$bundle" "$img" || exit 1
fi

step "doctor --config accepts the definition and the host" b doctor || {
	echo "stopping: doctor says this host cannot run the definition"
	exit 1
}

start=$(date +%s)
step "up boots the guest and the agent answers" b up --wait || {
	echo "stopping: no guest to test. Open the VM's console in the Proxmox UI; see docs/backends/proxmox.md"
	exit 1
}
echo "      booted in $(($(date +%s) - start))s"
expect "ls lists the guest" "$name" b ls

expect "exec: output" Linux gexec "$name" 'uname -a'
b exec "$name" -- sh -c 'exit 7' >/dev/null 2>&1
code=$?
if [ "$code" = 7 ]; then echo "PASS  exec: exit code 7 is propagated"; else out="exit $code"; fail "exec: exit code 7 is propagated"; fi
stdin_test() { printf 'hello-from-stdin' | b exec "$name" -- cat; }
expect "exec: stdin reaches the command" hello-from-stdin stdin_test

head -c 200000 /dev/urandom >"$scratch/blob" 2>/dev/null
step "cp: host to guest" b cp "$scratch/blob" "$name:/tmp/bkverify.bin"
cp_back() { b cp "$name:/tmp/bkverify.bin" "$scratch/back" && cmp "$scratch/blob" "$scratch/back"; }
step "cp: guest to host, bytes identical" cp_back

if [ "$skip_snap" = 0 ]; then
	step "write a marker for the snapshot" gexec "$name" 'echo before > /root/bk-state; sync'
	step "snapshot create (stops the guest)" b snapshot create --stop clean "$name"
	expect "snapshot ls shows it" clean b snapshot ls "$name"
	step "branch (full clone, stopped)" b branch "$branch" "$name"
	step "up the branch" b up "$branch"
	expect "the branch has the snapshot's file" before gexec "$branch" 'cat /root/bk-state'
	step "down the branch" b down "$branch"
	step "up after snapshot" b up "$name"
	step "change the guest after the snapshot" gexec "$name" 'echo changed > /root/bk-state; sync'
	step "restore (stops the guest)" b restore --stop clean "$name"
	step "up after restore" b up "$name"
	expect "restore brought back the snapshot" before gexec "$name" 'cat /root/bk-state'
fi

# The remote drivers do not freeze a shared lab guest (see docs/backends/proxmox.md).
# Check they say so and leave the guest alone.
refused "pause" b -o json pause "$name"
refused "pause --save" b -o json pause --save "$name"
refused "resume" b -o json resume "$name"
expect "the guest still answers after the refused pause" Linux gexec "$name" 'uname -s'

step "down removes the guest" b down "$name"
if b ls 2>/dev/null | grep -q "$name"; then out="$(b ls 2>&1)"; fail "ls no longer lists it"; else echo "PASS  ls no longer lists it"; fi
left=$(b reap --dry-run --owner "$BACKROOM_REMOTE_OWNER" --all 2>&1)
if printf '%s' "$left" | grep -q "$name"; then out=$left; fail "nothing left on the host for owner $BACKROOM_REMOTE_OWNER"; else echo "PASS  nothing left on the host for owner $BACKROOM_REMOTE_OWNER"; fi

echo
if [ "$fails" -eq 0 ]; then
	echo "all checks passed"
	exit 0
fi
echo "$fails check(s) failed; logs in $logdir; anything left: $bk reap --dry-run --owner $BACKROOM_REMOTE_OWNER --all"
exit 1
