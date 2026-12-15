#!/usr/bin/env bash
# Boot a Windows or Linux guest on a real Proxmox or libvirt host, or with the
# local qemu driver (-k qemu), and run what the driver promises: doctor, up, exec (output, exit code, stdin), cp in
# both directions, snapshot, restore, branch and down. Nothing here fakes a
# hypervisor: the result is the proof that a guest booted and answered `exec`.
#
#   scripts/verify-remote-guest.sh -k proxmox|libvirt|qemu -i <image>:<tag> [-g windows|linux] [-b bin/backroom]
#                                  [-m 8GiB] [-d 64GiB] [-p cpus] [-t boot-timeout] [-s]
#
# -k  the backend to test (a remote kind's BACKROOM_* settings must already be exported; qemu runs on this host)
# -i  the image, already imported with `backroom image import`
# -g  guest OS of the image; default windows
# -m, -d, -p  guest memory, disk and CPUs (default 8GiB, 64GiB, 4; a Windows 11 guest wants 4GiB or more)
# -t  how long `up` may wait for the agent, default 15m (BACKROOM_BOOT_TIMEOUT)
# -s  skip snapshot, restore and branch (a storage that cannot snapshot a TPM)
#
# Exit 0: every step passed. Exit 1: a step failed (the guest is still removed).
# Exit 2: bad usage or a missing tool. Each step prints PASS or FAIL.
# Needs the guest to run the backroom agent: see docs/images/windows-amd64.md.
# shellcheck disable=SC2329,SC2016
set -u

bin=bin/backroom
kind=
img=
guest=windows
mem=8GiB
disk=64GiB
cpus=4
timeout=15m
skip_snap=0
usage() { sed -n '2,19p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }
while getopts "k:i:g:b:m:d:p:t:sh" o; do
  case $o in
    k) kind=$OPTARG ;;
    i) img=$OPTARG ;;
    g) guest=$OPTARG ;;
    b) bin=$OPTARG ;;
    m) mem=$OPTARG ;;
    d) disk=$OPTARG ;;
    p) cpus=$OPTARG ;;
    t) timeout=$OPTARG ;;
    s) skip_snap=1 ;;
    *) usage ;;
  esac
done
case $kind in proxmox | libvirt | qemu) ;; *) echo "-k must be proxmox, libvirt or qemu" >&2; usage ;; esac
case $guest in windows | linux) ;; *) echo "-g must be windows or linux" >&2; usage ;; esac
case $img in *:*) ;; *) echo "-i must be <name>:<tag>" >&2; usage ;; esac
[ -x "$bin" ] || { echo "no backroom binary at $bin (run make build, or pass -b)" >&2; exit 2; }
command -v cmp >/dev/null || { echo "cmp is required" >&2; exit 2; }

work=$(mktemp -d)
name="bkv-$$-$(date +%s)"
branch="$name-b"
cfg=$work/backroom.yaml
fails=0
trap cleanup EXIT

cat >"$cfg" <<EOF
version: 1
name: $name
backend: $kind
image:
  name: ${img%%:*}
  tag: "${img#*:}"
resources:
  cpus: $cpus
  memory: $mem
  disk: $disk
EOF

br() { "$bin" -c "$cfg" "$@"; }

cleanup() {
  br down "$branch" >/dev/null 2>&1
  br down "$name" >/dev/null 2>&1
  rm -rf "$work"
}

step() { # step <title> <command...>: PASS when the command exits 0
  local title=$1
  shift
  if out=$("$@" 2>&1); then
    echo "PASS  $title"
  else
    echo "FAIL  $title"
    printf '%s\n' "$out" | sed 's/^/      /' | tail -n 12
    fails=$((fails + 1))
    return 1
  fi
}

expect() { # expect <title> <want substring> <command...>
  local title=$1 want=$2
  shift 2
  if out=$("$@" 2>&1) && printf '%s' "$out" | grep -q -- "$want"; then
    echo "PASS  $title"
  else
    echo "FAIL  $title (wanted output containing: $want)"
    printf '%s\n' "$out" | sed 's/^/      /' | tail -n 12
    fails=$((fails + 1))
    return 1
  fi
}

exit_code() { # exit_code <title> <want> <command...>
  local title=$1 want=$2 got
  shift 2
  "$@" >/dev/null 2>&1
  got=$?
  if [ "$got" = "$want" ]; then
    echo "PASS  $title"
  else
    echo "FAIL  $title (exit $got, wanted $want)"
    fails=$((fails + 1))
    return 1
  fi
}

echo "backend $kind, image $img ($guest), guest name $name"
step "doctor --config accepts the definition" br doctor || { echo "stopping: doctor says this host cannot run the definition"; exit 1; }

export BACKROOM_BOOT_TIMEOUT=$timeout
start=$(date +%s)
if ! step "up boots the guest and the agent answers" br up; then
  if [ "$kind" = qemu ]; then
    echo "stopping: no guest to test. Read qemu.log in the VM's directory under the backroom home; for a Windows guest see docs/images/windows-amd64.md, for Linux docs/backends/index.md"
  else
    echo "stopping: no guest to test. Look at the console in the hypervisor UI; see docs/backends/$kind.md"
  fi
  exit 1
fi
echo "      booted in $(($(date +%s) - start))s"
step "ls lists the guest" sh -c "'$bin' -c '$cfg' ls | grep -q '$name'"

if [ "$guest" = windows ]; then
  expect "exec: cmd /c ver" "Windows" br exec "$name" -- cmd /c ver
  expect "exec: powershell" "5." br exec "$name" -- powershell -NoProfile -Command '$PSVersionTable.PSVersion.ToString()'
  exit_code "exec: exit code 7 is propagated" 7 br exec "$name" -- cmd /c exit 7
  gpath='C:/Windows/Temp/bkverify.txt'
  stdin_test() { printf hello-from-stdin | br exec "$name" -- powershell -NoProfile -Command '[Console]::In.ReadToEnd()'; }
  hello=(cmd /c ver)
else
  expect "exec: uname" "Linux" br exec "$name" -- uname -a
  exit_code "exec: exit code 7 is propagated" 7 br exec "$name" -- sh -c 'exit 7'
  gpath=/tmp/bkverify.txt
  stdin_test() { printf hello-from-stdin | br exec "$name" -- cat; }
  hello=(uname -a)
fi
expect "exec: stdin reaches the command" "hello-from-stdin" stdin_test

head -c 200000 /dev/urandom >"$work/blob" 2>/dev/null
step "cp: host to guest" br cp "$work/blob" "$name:$gpath"
step "cp: guest to host, bytes identical" sh -c "'$bin' -c '$cfg' cp '$name:$gpath' '$work/back' && cmp '$work/blob' '$work/back'"

if [ "$skip_snap" = 0 ]; then
  step "snapshot create (stops the guest)" br snapshot create clean "$name" --stop
  expect "snapshot ls shows it" clean br snapshot ls "$name"
  step "branch (full clone, stopped)" br branch "$branch" "$name"
  step "restore returns the disk to the snapshot" br restore clean "$name"
  step "up again after restore" br up
  step "up the branch" br up "$branch"
  expect "exec in the branch" "." br exec "$branch" -- "${hello[@]}"
  step "down the branch" br down "$branch"
fi

step "down removes the guest" br down "$name"
step "ls no longer lists it" sh -c "! '$bin' -c '$cfg' ls | grep -q '$name'"

if [ "$fails" = 0 ]; then
  echo "ALL STEPS PASSED: a $guest guest booted on $kind and ran exec"
  exit 0
fi
echo "$fails step(s) FAILED"
exit 1
