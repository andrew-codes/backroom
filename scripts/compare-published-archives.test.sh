#!/bin/sh
# Tests for scripts/compare-published-archives.sh with a stand-in `gh` that serves a
# chosen checksums.txt. Run: sh scripts/compare-published-archives.test.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fail=0

mkdir "$work/bin" "$work/dist"
# gh release download <tag> --repo R --pattern checksums.txt --dir D: copy $PUBLISHED into D, or fail.
cat >"$work/bin/gh" <<'GH'
#!/bin/sh
while [ $# -gt 0 ]; do
	[ "$1" = --dir ] && dir=$2
	shift
done
[ -f "${PUBLISHED:-}" ] || exit 1
cp "$PUBLISHED" "$dir/checksums.txt"
GH
chmod +x "$work/bin/gh"

a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
printf '%s  backroom_1.0.0_windows_amd64.zip\n' "$a" >"$work/dist/checksums.txt"

run() { # published file or empty, expected keep, expected text in output
	name=$1 published=$2 want=$3 text=$4
	out=$(PATH="$work/bin:$PATH" PUBLISHED="$published" GITHUB_REPOSITORY=o/r sh "$here/compare-published-archives.sh" v1.0.0 "$work/dist" 2>&1)
	case "$out" in
	*"keep=$want"*) ;;
	*) echo "FAIL $name: want keep=$want, got: $out" >&2; fail=1; return ;;
	esac
	case "$out" in
	*"$text"*) echo "ok   $name" ;;
	*) echo "FAIL $name: want '$text', got: $out" >&2; fail=1 ;;
	esac
}

printf '%s  backroom_1.0.0_windows_amd64.zip\n' "$a" >"$work/same.txt"
printf '%s  backroom_1.0.0_windows_amd64.zip\n' "$b" >"$work/other.txt"
printf '%s  backroom_1.0.0_linux_amd64.tar.gz\n' "$b" >"$work/missing.txt"

run no-published-checksums "$work/none.txt" false "first publish"
run identical "$work/same.txt" true "identical"
run different-hash "$work/other.txt" true "different hash; the published one stays"
run archive-not-published "$work/missing.txt" true "not on the published release"
exit $fail
