#!/bin/sh
# Verify the macOS driver on this Mac against a prepared base image.
# Usage: scripts/vz/verify-local.sh [name[:tag]]   (default macos:latest)
# Boots real guests (two at once, then a third that must be refused).
set -u

ref=${1:-macos:latest}
name=${ref%%:*}
tag=latest
case "$ref" in *:*) tag=${ref#*:} ;; esac
root=$(cd "$(dirname "$0")/../.." && pwd)
bin=${BACKROOM_BIN_DIR:-$root/bin}
br="$bin/backroom"
tmp=$(mktemp -d)
fail=0

ok() { echo "PASS  $1"; }
bad() { echo "FAIL  $1"; fail=1; }
check() { # check <label> <command...>
	label=$1; shift
	if "$@" >"$tmp/out" 2>"$tmp/err"; then ok "$label"; else bad "$label: $(cat "$tmp/err")"; fi
}

cfg() { # cfg <name>
	cat > "$tmp/$1.yaml" <<YAML
version: 1
name: $1
image: {name: $name, tag: $tag}
resources: {cpus: 2, memory: 4GiB, disk: 64GiB}
YAML
}

cleanup() {
	for n in vz-a vz-b vz-c; do "$br" down "$n" >/dev/null 2>&1 || true; done
	rm -rf "$tmp"
}
trap cleanup EXIT INT TERM
for n in vz-a vz-b vz-c; do "$br" down "$n" >/dev/null 2>&1 || true; cfg "$n"; done

[ -x "$br" ] && [ -x "$bin/backroom-vzhost" ] || { echo "run 'make build' first" >&2; exit 1; }

check "up vz-a" "$br" -c "$tmp/vz-a.yaml" up
check "status vz-a is running" sh -c "'$br' -o json status vz-a | grep -q '\"state\": \"running\"'"
check "ls lists vz-a" sh -c "'$br' ls | grep -q '^vz-a'"
check "exec runs a command" sh -c "'$br' exec vz-a -- sw_vers -productName | grep -q macOS"
"$br" exec vz-a -- sh -c 'exit 7' >/dev/null 2>&1; [ $? -eq 7 ] && ok "exec passes the exit code" || bad "exec passes the exit code"
check "exec captures stderr" sh -c "'$br' exec vz-a -- sh -c 'echo oops >&2' 2>&1 | grep -q oops"

# The guest signs in by itself. Of the picture's 6 million bytes a desktop
# leaves nearly all neither 0 nor 255, the boot screen under 1 million, and a
# black picture none.
lit() { # count those bytes, past the 138 byte BMP header
	sips -s format bmp "$tmp/shot.png" --out "$tmp/shot.bmp" >/dev/null 2>&1 && tail -c +139 "$tmp/shot.bmp" | tr -d '\000\377' | wc -c
}
n=0
while :; do
	if ! "$br" screenshot vz-a --file "$tmp/shot.png" >/dev/null 2>"$tmp/err"; then
		reason=$(cat "$tmp/err")
	elif [ "$(lit)" -gt 3000000 ]; then
		ok "screenshot shows the desktop"
		break
	else
		reason="the last picture is black or the boot screen"
	fi
	n=$((n + 1))
	[ $n -lt 90 ] || { bad "screenshot shows the desktop: $reason"; break; }
	sleep 1
done

# Headless: the host process must not own a window or the front app.
front_before=$(osascript -e 'tell application "System Events" to get name of first process whose frontmost is true' 2>/dev/null || echo unknown)
"$br" screenshot vz-a --file "$tmp/shot2.png" >/dev/null 2>&1
front_after=$(osascript -e 'tell application "System Events" to get name of first process whose frontmost is true' 2>/dev/null || echo unknown)
[ "$front_before" = "$front_after" ] && ok "host focus unchanged ($front_after)" || bad "host focus changed: $front_before -> $front_after"

check "up vz-b (second guest)" "$br" -c "$tmp/vz-b.yaml" up
if "$br" -c "$tmp/vz-c.yaml" up >"$tmp/out" 2>"$tmp/err"; then
	bad "third guest must be refused"
elif grep -q "at most 2" "$tmp/err"; then
	ok "third guest refused with a clear error"
else
	bad "third guest refused, but the error is unclear: $(cat "$tmp/err")"
fi
check "down vz-b" "$br" down vz-b
check "down vz-a" "$br" down vz-a
check "ls is empty afterwards" sh -c "! '$br' ls | grep -q '^vz-'"

[ $fail -eq 0 ] && echo "ALL PASS" || echo "SOME CHECKS FAILED"
exit $fail
