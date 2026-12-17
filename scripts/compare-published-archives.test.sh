#!/bin/sh
# Tests for scripts/compare-published-archives.sh with a stand-in `gh` that serves a
# chosen release record and checksums.txt. Needs jq. Run: sh scripts/compare-published-archives.test.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fail=0

mkdir "$work/bin" "$work/dist"
# gh release view ...: print $VIEW, or fail when it is unset (a gh error).
# gh release download <tag> --repo R --pattern checksums.txt --dir D: copy $PUBLISHED into D.
cat >"$work/bin/gh" <<'GH'
#!/bin/sh
case "$2" in
view)
	[ -f "${VIEW:-}" ] || { echo "gh: HTTP 502" >&2; exit 1; }
	cat "$VIEW"
	;;
download)
	while [ $# -gt 0 ]; do
		[ "$1" = --dir ] && dir=$2
		shift
	done
	cp "$PUBLISHED" "$dir/checksums.txt"
	;;
esac
GH
chmod +x "$work/bin/gh"

a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
printf '%s  backroom_1.0.0_windows_amd64.zip\n' "$a" >"$work/dist/checksums.txt"

# A release record in gh's JSON shape: published at 12:00, checksums.txt uploaded at the given time.
view() { # file publishedAt uploadedAt (empty uploadedAt: no checksums.txt asset)
	if [ -n "$3" ]; then
		printf '{"publishedAt":"%s","assets":[{"name":"backroom_1.0.0_windows_amd64.zip","createdAt":"%s"},{"name":"checksums.txt","createdAt":"%s"}]}\n' "$2" "$3" "$3" >"$1"
	else
		printf '{"publishedAt":"%s","assets":[{"name":"backroom_1.0.0_windows_amd64.zip","createdAt":"2026-01-01T11:00:00Z"}]}\n' "$2" >"$1"
	fi
}

run() { # name, view file, checksums file, expected exit (0 or 1), expected keep or "-", expected text
	name=$1 vf=$2 published=$3 status=$4 want=$5 text=$6
	rc=0
	out=$(PATH="$work/bin:$PATH" VIEW="$vf" PUBLISHED="$published" GITHUB_REPOSITORY=o/r sh "$here/compare-published-archives.sh" v1.0.0 "$work/dist" 2>&1) || rc=$?
	if [ "$rc" != "$status" ]; then echo "FAIL $name: exit $rc, want $status: $out" >&2; fail=1; return; fi
	if [ "$want" != - ]; then
		case "$out" in
		*"keep=$want"*) ;;
		*) echo "FAIL $name: want keep=$want, got: $out" >&2; fail=1; return ;;
		esac
	fi
	case "$out" in
	*"$text"*) echo "ok   $name" ;;
	*) echo "FAIL $name: want '$text', got: $out" >&2; fail=1 ;;
	esac
}

printf '%s  backroom_1.0.0_windows_amd64.zip\n' "$a" >"$work/same.txt"
printf '%s  backroom_1.0.0_windows_amd64.zip\n' "$b" >"$work/other.txt"
printf '%s  backroom_1.0.0_linux_amd64.tar.gz\n' "$b" >"$work/missing.txt"
view "$work/after.json" 2026-01-01T12:00:00Z 2026-01-01T12:05:00Z
view "$work/draft-leftover.json" 2026-01-01T12:00:00Z 2026-01-01T11:30:00Z
view "$work/no-checksums.json" 2026-01-01T12:00:00Z ""

run no-checksums-on-release "$work/no-checksums.json" "$work/same.txt" 0 false "first publish"
run draft-leftover-is-not-published "$work/draft-leftover.json" "$work/same.txt" 0 false "first publish"
run identical "$work/after.json" "$work/same.txt" 0 true "identical"
run different-hash "$work/after.json" "$work/other.txt" 0 true "different hash; the published one stays"
run archive-not-published "$work/after.json" "$work/missing.txt" 0 true "not on the published release"
run gh-error-fails-closed "$work/none.json" "$work/same.txt" 1 - "HTTP 502"
exit $fail
