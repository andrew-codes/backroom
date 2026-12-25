#!/bin/sh
# Tests that scripts/package-release.sh builds the same archives every time.
# winget and Chocolatey pin each Windows zip by hash, so a published version's
# archives must not change when the release workflow runs again.
# Run: sh scripts/package-release.test.sh   (needs zip)
set -eu
here=$(cd "$(dirname "$0")" && pwd)
if ! command -v zip >/dev/null 2>&1; then
	# A CI runner always has zip, so a missing one there is a broken runner, not a reason to pass.
	if [ -n "${CI:-}" ]; then
		echo "FAIL package-release: zip is not installed" >&2
		exit 1
	fi
	echo "skip package-release: zip is not installed" >&2
	exit 0
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fail=0

bin="$work/bin"
mkdir "$bin"
for t in darwin-amd64 darwin-arm64 linux-amd64 linux-arm64; do printf 'binary %s\n' "$t" >"$bin/backroom-$t"; done
for t in windows-amd64 windows-arm64; do printf 'binary %s\n' "$t" >"$bin/backroom-$t.exe"; done
printf 'vzhost\n' >"$bin/backroom-vzhost"
printf 'agent\n' >"$bin/backroom-agent"

export SOURCE_DATE_EPOCH=1797534872
sh "$here/package-release.sh" 1.2.3 "$bin" "$work/first" >/dev/null

# A later run: files touched afterwards, another working directory and another
# time zone, as a re-run on another day would have.
sleep 2
touch "$bin"/*
(
	cd "$work"
	TZ=Asia/Tokyo TMPDIR="$work" sh "$here/package-release.sh" 1.2.3 "$bin" "$work/second" >/dev/null
)

if cmp -s "$work/first/checksums.txt" "$work/second/checksums.txt"; then
	echo "ok   same inputs give the same checksums"
else
	echo "FAIL archives differ between runs:" >&2
	diff "$work/first/checksums.txt" "$work/second/checksums.txt" >&2 || true
	fail=1
fi

# The commit time is part of the archive: another commit gives another hash. This only
# tells runs apart when the same commit reproduces itself, so it needs the first check
# to have passed; archives that change on every run would differ here for the wrong reason.
SOURCE_DATE_EPOCH=1797621272 sh "$here/package-release.sh" 1.2.3 "$bin" "$work/third" >/dev/null
if ! cmp -s "$work/first/checksums.txt" "$work/second/checksums.txt"; then
	echo "FAIL a different commit time cannot be told apart from run-to-run change" >&2
	fail=1
elif cmp -s "$work/first/checksums.txt" "$work/third/checksums.txt"; then
	echo "FAIL a different commit time gave the same checksums" >&2
	fail=1
else
	echo "ok   a different commit time gives different checksums"
fi

# Contents stay what the stores' manifests expect: one folder, backroom.exe inside.
unzip -Z1 "$work/first/backroom_1.2.3_windows_amd64.zip" | sort >"$work/zip-list.txt"
want=$(printf 'backroom_1.2.3_windows_amd64/LICENSE\nbackroom_1.2.3_windows_amd64/NOTICE\nbackroom_1.2.3_windows_amd64/README.md\nbackroom_1.2.3_windows_amd64/backroom.exe\n' | sort)
if [ "$(cat "$work/zip-list.txt")" = "$want" ]; then
	echo "ok   the windows zip holds backroom.exe, LICENSE, NOTICE and README.md in one folder"
else
	echo "FAIL zip entries: $(cat "$work/zip-list.txt")" >&2
	fail=1
fi

# backroom embeds a file from EDK II, whose license asks for its notice in every
# binary distribution, so an archive without NOTICE breaks that license.
for archive in "$work"/first/backroom_*; do
	base=$(basename "$archive")
	case $base in
	*.zip) unzip -p "$archive" "${base%.zip}/NOTICE" >"$work/notice" 2>/dev/null || : >"$work/notice" ;;
	*) tar -xzOf "$archive" "${base%.tar.gz}/NOTICE" >"$work/notice" 2>/dev/null || : >"$work/notice" ;;
	esac
	if cmp -s "$here/../NOTICE" "$work/notice"; then
		echo "ok   $base holds NOTICE"
	else
		echo "FAIL $base does not hold NOTICE" >&2
		fail=1
	fi
done
exit $fail
