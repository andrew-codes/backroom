#!/usr/bin/env bash
# Run the Windows-applicable commands of every installable guide against a
# running Windows guest and print PASS, FAIL or SKIP for each guide.
#
#   scripts/verify-guides-windows.sh [-b bin/backroom] [-c backroom.yaml] <vm-name>
#
# Run it on the host (for example a Mac with a Windows 11 ARM64 guest on QEMU)
# after `backroom up`. It only uses `backroom exec`, `cp`, `screenshot`,
# `input`, `ls`, `snapshot ls` and `up <name>` on the running guest. It never
# stops, snapshots, branches or deletes it. The only guest change is a scratch
# directory under C:\Windows\Temp, removed on exit. `input move` and
# `input key shift+home` move the guest pointer and tap Shift+Home.
#
# -c is optional; its top-level name must equal <vm-name>, else exit 2. With it the script also runs the host-side author-config
# checks (`config validate`, `doctor --config`) and the `run` throwaway guest of
# parallel-guests (a second VM that `run` deletes again). Without it those are
# SKIPped, not passed.
#
# Exit 0: no guide failed (SKIPs are listed and are not passes).
# Exit 1: at least one step failed; its output is printed.
# Exit 2: bad usage or the guest is not reachable.
# Record the result in installable_skills/README.md ("Verified on").
set -u

bin=bin/backroom
cfg=
while getopts "b:c:h" o; do
  case $o in
    b) bin=$OPTARG ;;
    c) cfg=$OPTARG ;;
    *) sed -n '2,21p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
  esac
done
shift $((OPTIND - 1))
vm=${1:-}
[ -n "$vm" ] || { echo "usage: $0 [-b bin/backroom] [-c backroom.yaml] <vm-name>" >&2; exit 2; }
[ -x "$bin" ] || { echo "no backroom binary at $bin (run make build, or pass -b)" >&2; exit 2; }
br=("$bin")
if [ -n "$cfg" ]; then
  [ -f "$cfg" ] || { echo "no config at $cfg" >&2; exit 2; }
  cfgname=$(sed -n 's/^name:[[:space:]]*//p' "$cfg" | head -1 | tr -d "\"' \r")
  [ "$cfgname" = "$vm" ] || { echo "config name \"$cfgname\" in $cfg does not match <vm-name> \"$vm\"" >&2; exit 2; }
  br+=(-c "$cfg")
fi

host=$(mktemp -d)
gdir="C:\\Windows\\Temp\\bkv-$$"
summary=
total_fail=0
pass=0 fail=0 skip=0

cleanup() {
  "${br[@]}" exec "$vm" -- cmd /c rmdir /s /q "$gdir" >/dev/null 2>&1
  rm -rf "$host"
}
trap cleanup EXIT

guide() { cur=$1; pass=0 fail=0 skip=0; echo; echo "== $cur"; }

guide_end() {
  local verdict=PASS
  [ "$fail" -gt 0 ] && { verdict=FAIL; total_fail=$((total_fail + 1)); }
  [ "$pass" -eq 0 ] && [ "$fail" -eq 0 ] && verdict=SKIP
  summary="$summary$verdict  $cur ($pass passed, $fail failed, $skip skipped)
"
}

# step <label> <want-exit> <want-substring or -> <command...>
# Runs the command, compares the exit code and (when given) that the output
# contains the substring. Output is shown only on failure.
step() {
  local label=$1 want=$2 pat=$3 out rc
  shift 3
  out=$("$@" 2>&1 | tr -d '\r'; exit "${PIPESTATUS[0]}")
  rc=$?
  if [ "$rc" -eq "$want" ] && { [ "$pat" = - ] || printf '%s' "$out" | grep -qF -- "$pat"; }; then
    echo "  PASS  $label"
    pass=$((pass + 1))
  else
    echo "  FAIL  $label (exit $rc, want $want${pat:+, output containing \"$pat\"})"
    printf '%s\n' "$out" | sed 's/^/        | /'
    fail=$((fail + 1))
  fi
}

skip() { echo "  SKIP  $1: $2"; skip=$((skip + 1)); }

gx() { "${br[@]}" exec "$vm" -- "$@"; }

# Reachability first: nothing below means anything without a running guest.
if ! out=$("${br[@]}" exec "$vm" -- cmd /c ver 2>&1); then
  echo "cannot reach guest $vm: $out" >&2
  exit 2
fi
echo "guest $vm: $(printf '%s' "$out" | tr -d '\r' | grep -v '^$' | head -1)"
gx cmd /c mkdir "$gdir" >/dev/null 2>&1 || { echo "cannot create $gdir in the guest" >&2; exit 2; }

# ---------------------------------------------------------------------------
guide test-desktop-app
# The guide's Unix steps (sh -c, nohup, runuser, grep, mount -t virtiofs) do not
# exist on Windows. The Windows equivalents of each step run here instead.
step "exec returns output" 0 "nt authority" gx cmd /c whoami
step "exec exit code 3 is propagated" 3 - gx cmd /c exit 3
step "toon exec carries exit_code" 0 "exit_code" "${br[@]}" --output toon exec "$vm" -- cmd /c echo hi
printf 'backroom-cp-%s\n' "$$" >"$host/in.txt"
step "cp host to guest" 0 - "${br[@]}" cp "$host/in.txt" "$vm:$gdir\\in.txt"
step "guest sees the copied file" 0 "backroom-cp-$$" gx cmd /c type "$gdir\\in.txt"
step "cp guest to host" 0 - "${br[@]}" cp "$vm:$gdir\\in.txt" "$host/out.txt"
if cmp -s "$host/in.txt" "$host/out.txt"; then
  echo "  PASS  cp round trip is byte-identical"; pass=$((pass + 1))
else
  echo "  FAIL  cp round trip differs"; fail=$((fail + 1))
fi
# Background launch (guide step 3): PowerShell Start-Process replaces nohup ... &.
step "launch a background process" 0 - gx powershell -NoProfile -Command \
  "Start-Process -WindowStyle Hidden cmd -ArgumentList '/c','echo ready> $gdir\\app.log'"
ok=0
for _ in 1 2 3 4 5 6 7 8 9 10; do
  if gx cmd /c type "$gdir\\app.log" 2>/dev/null | tr -d '\r' | grep -q '^ready'; then ok=1; break; fi
  sleep 1
done
if [ "$ok" -eq 1 ]; then echo "  PASS  background process wrote its log"; pass=$((pass + 1))
else echo "  FAIL  background process wrote no log in 10s"; fail=$((fail + 1)); fi
step "screenshot writes a file" 0 - "${br[@]}" --output toon screenshot "$vm" --file "$host/shot.png"
if [ "$(head -c 8 "$host/shot.png" 2>/dev/null | od -An -tx1 | tr -d ' \n')" = 89504e470d0a1a0a ]; then
  echo "  PASS  screenshot is a PNG ($(wc -c <"$host/shot.png" | tr -d ' ') bytes)"; pass=$((pass + 1))
else
  echo "  FAIL  screenshot is not a PNG"; fail=$((fail + 1))
fi
step "input move" 0 - "${br[@]}" input move "$vm" 100 100
step "input key shift+home" 0 - "${br[@]}" input key "$vm" shift+home
skip "input type, click" "would change what the guest app shows; the move and key steps cover the input path"
skip "xcalc, runuser, mount -t virtiofs" "Unix-only commands"
guide_end

# ---------------------------------------------------------------------------
guide parallel-guests
step "up <name> on a running guest exits 0" 0 - "${br[@]}" up "$vm"
step "ls lists the guest as running" 0 "$vm" "${br[@]}" ls
if [ -n "$cfg" ]; then
  step "run: one-shot guest, exit code propagated" 7 - "${br[@]}" run -- cmd /c exit 7
  if "${br[@]}" ls 2>&1 | grep -q -- "-run-"; then
    echo "  FAIL  run left a -run- guest behind"; fail=$((fail + 1))
  else
    echo "  PASS  run deleted its guest"; pass=$((pass + 1))
  fi
else
  skip "run" "needs -c backroom.yaml (it boots a second guest)"
fi
skip "snapshot create, branch, restore" "they stop the guest, which this script must not do"
guide_end

# ---------------------------------------------------------------------------
guide teardown
step "ls prints the guest" 0 "$vm" "${br[@]}" ls
step "snapshot ls works" 0 - "${br[@]}" snapshot ls "$vm"
step "down of a missing VM reports not_found" 1 not_found "${br[@]}" --output toon down bkv-no-such-vm
skip "down <name>, snapshot rm, reap" "they delete the guest or its snapshots"
guide_end

# ---------------------------------------------------------------------------
guide author-config
if [ -n "$cfg" ]; then
  step "config validate" 0 'valid: true' "${br[@]}" --output toon config validate "$cfg"
  step "doctor --config" 0 - "${br[@]}" doctor --config "$cfg"
else
  skip "config validate, doctor --config" "need -c backroom.yaml"
fi
# exec flags go before the VM name: after it they belong to the guest command.
step "exec --env reaches the guest" 0 "bkv-env" "${br[@]}" exec --env BKV=bkv-env "$vm" -- cmd /c echo %BKV%
step "exec --dir sets the working directory" 0 "Temp" "${br[@]}" exec --dir 'C:\Windows\Temp' "$vm" -- cmd /c cd
step "exec --user is rejected on Windows" 1 - "${br[@]}" exec --user someone "$vm" -- cmd /c ver
skip "provision shell: sh or bash" "Unix-only; Windows steps use shell: cmd or powershell, which needs a fresh up and is not run here"
skip "mount mode: share, ports, display, ready" "need a new VM definition; not run here"
guide_end

echo
echo "Summary for $vm:"
printf '%s' "$summary"
[ "$total_fail" -eq 0 ]
