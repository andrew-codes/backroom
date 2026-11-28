#!/bin/sh
# Verify Linux guests on the vz driver on this Mac.
# Usage: scripts/vz/verify-linux.sh [image-archive]
# Builds the minimal arm64 Linux image if no archive is given, imports it into a
# private state directory (your own backroom state is untouched), boots three
# guests, and prints PASS or FAIL per step.
set -u

root=$(cd "$(dirname "$0")/../.." && pwd)
bin=${BACKROOM_BIN_DIR:-$root/bin}
br="$bin/backroom"
tmp=$(mktemp -d /tmp/bkvl.XXXXXX)
fail=0
export BACKROOM_HOME=$tmp/home
export BACKROOM_VZHOST=$bin/backroom-vzhost

ok() { echo "PASS  $1"; }
bad() { echo "FAIL  $1"; fail=1; }
check() { # check <label> <command...>
	label=$1; shift
	if "$@" >"$tmp/out" 2>"$tmp/err"; then ok "$label"; else bad "$label: $(cat "$tmp/err")"; fi
}

cleanup() {
	for n in lx-a lx-b lx-c; do "$br" down "$n" >/dev/null 2>&1 || true; done
	rm -rf "$tmp"
}
trap cleanup EXIT INT TERM

[ -x "$br" ] && [ -x "$bin/backroom-vzhost" ] || { echo "run 'make build' first" >&2; exit 1; }

archive=${1:-}
if [ -z "$archive" ]; then
	archive=$tmp/linux-arm64.tar.gz
	echo "building the arm64 Linux image (downloads Debian packages)"
	sh "$root/images/linux-arm64/build.sh" "$archive" >/dev/null || { echo "image build failed" >&2; exit 1; }
fi
check "import the image" "$br" image import "$archive" linux:arm64

for n in lx-a lx-b lx-c; do
	cat > "$tmp/$n.yaml" <<YAML
version: 1
name: $n
image: {name: linux, tag: arm64}
resources: {cpus: 2, memory: 1GiB, disk: 4GiB}
YAML
done

check "up lx-a" "$br" -c "$tmp/lx-a.yaml" up
check "status lx-a is running" sh -c "'$br' -o json status lx-a | grep -q '\"state\": \"running\"'"
check "ls lists lx-a" sh -c "'$br' ls | grep -q '^lx-a'"
check "exec runs a command" sh -c "'$br' exec lx-a -- uname -sm | grep -q 'Linux aarch64'"
"$br" exec lx-a -- sh -c 'exit 7' >/dev/null 2>&1; [ $? -eq 7 ] && ok "exec passes the exit code" || bad "exec passes the exit code"
check "exec captures stderr" sh -c "'$br' exec lx-a -- sh -c 'echo oops >&2' 2>&1 | grep -q oops"

"$br" screenshot lx-a --file "$tmp/shot.png" >/dev/null 2>&1
if file "$tmp/shot.png" | grep -q 'PNG image' && [ "$(wc -c < "$tmp/shot.png")" -gt 5000 ]; then ok "screenshot is a PNG with content"; else bad "screenshot is a PNG with content"; fi

# Headless: the host process must not take the front app.
front_before=$(osascript -e 'tell application "System Events" to get name of first process whose frontmost is true' 2>/dev/null || echo unknown)
"$br" screenshot lx-a --file "$tmp/shot2.png" >/dev/null 2>&1
front_after=$(osascript -e 'tell application "System Events" to get name of first process whose frontmost is true' 2>/dev/null || echo unknown)
[ "$front_before" = "$front_after" ] && ok "host focus unchanged ($front_after)" || bad "host focus changed: $front_before -> $front_after"

# Linux guests are not subject to Apple's two-macOS-guest limit.
check "up lx-b" "$br" -c "$tmp/lx-b.yaml" up
check "up lx-c (a third guest)" "$br" -c "$tmp/lx-c.yaml" up
check "ls shows three guests" sh -c "[ \$('$br' ls | grep -c '^lx-') -eq 3 ]"
for n in lx-c lx-b lx-a; do check "down $n" "$br" down "$n"; done
check "ls is empty afterwards" sh -c "! '$br' ls | grep -q '^lx-'"

[ $fail -eq 0 ] && echo "ALL PASS" || echo "SOME CHECKS FAILED"
exit $fail
