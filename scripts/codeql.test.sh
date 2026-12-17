#!/bin/sh
# Tests for how scripts/codeql.sh picks its query pack. Run: sh scripts/codeql.test.sh
#
# Guards a bug: with CodeQL CLI 2.25.4 the script asked for the newest
# codeql/go-queries, which that CLI cannot read, and blamed the network.
#
# The codeql stand-in keeps a pack cache on disk and behaves as CLI 2.25.4 did
# when the newest pack was 1.6.16, including the empty folder that a failed
# download leaves and the lookups it breaks. The curl stand-in serves the first
# lines of the real manifest at the codeql-cli/v2.25.4 tag.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fail=0

mkdir -p "$work/bin"
cat >"$work/bin/codeql" <<'STUB'
#!/bin/sh
cache=$HOME/.codeql/packages/codeql/go-queries
readable() { # pack[@version]:suite
	spec=${1%%:*}
	case $spec in
	*@*) [ -f "$cache/${spec#*@}/qlpack.yml" ] ;;
	*)
		found=1
		for dir in "$cache"/*/; do
			[ -f "$dir/qlpack.yml" ] || return 1
			found=0
		done
		return $found
		;;
	esac
}
case "$1 $2" in
"version --format=terse") echo 2.25.4 ;;
"database create") ;;
"resolve queries") readable "$3" ;;
"pack download")
	case $3 in
	codeql/go-queries@1.6.2)
		mkdir -p "$cache/1.6.2"
		printf 'name: codeql/go-queries\nversion: 1.6.2\n' >"$cache/1.6.2/qlpack.yml"
		;;
	codeql/go-queries | codeql/go-queries@1.6.16)
		mkdir -p "$cache/1.6.16"
		echo 'A fatal error occurred: Could not get manifest for codeql/go-queries@1.6.16.' >&2
		echo '(eventual cause: UnrecognizedPropertyException "Unrecognized field "digest"...")' >&2
		exit 2
		;;
	*) exit 2 ;;
	esac
	;;
"database analyze")
	readable "$4" || exit 2
	for arg; do
		case $arg in --output=*) echo '{"runs": [{"results": []}]}' >"${arg#--output=}" ;; esac
	done
	;;
*) exit 2 ;;
esac
STUB
cat >"$work/bin/curl" <<'STUB'
#!/bin/sh
for url; do :; done
if [ -n "${OFFLINE:-}" ]; then
	echo 'curl: (6) Could not resolve host: raw.githubusercontent.com' >&2
	exit 6
fi
if [ "$url" != https://raw.githubusercontent.com/github/codeql/codeql-cli/v2.25.4/go/ql/src/qlpack.yml ]; then
	echo 'curl: (22) The requested URL returned error: 404' >&2
	exit 22
fi
printf 'name: codeql/go-queries\nversion: 1.6.2\ngroups:\n  - go\n  - queries\n'
STUB
chmod +x "$work/bin/codeql" "$work/bin/curl"

checkout() { # name: a fresh checkout to analyze
	mkdir -p "$work/$1/.github/codeql"
	cp "$here/../.github/codeql/codeql-config.yml" "$work/$1/.github/codeql/"
	git -C "$work/$1" init -q
}

check() { # name, checkout, home, expected exit code, expected line, env assignments...
	name=$1 dir=$2 home=$3 want_code=$4 want_line=$5
	shift 5
	code=0
	got=$(cd "$work/$dir" && env HOME="$work/$home" PATH="$work/bin:$PATH" "$@" sh "$here/codeql.sh" 2>&1) || code=$?
	if [ "$code" != "$want_code" ] || ! printf '%s\n' "$got" | grep -qxF "$want_line"; then
		printf 'FAIL %s: want exit %s and the line "%s", got exit %s and:\n%s\n' "$name" "$want_code" "$want_line" "$code" "$got" >&2
		fail=1
	else
		echo "ok   $name"
	fi
}

analyzed="codeql: analyzing (codeql/go-queries@1.6.2:codeql-suites/go-code-scanning.qls)"
unknown="codeql: could not look up which codeql/go-queries version was released with CodeQL CLI 2.25.4: https://raw.githubusercontent.com/github/codeql/codeql-cli/v2.25.4/go/ql/src/qlpack.yml"

checkout one
mkdir -p "$work/empty" "$work/leftover/.codeql/packages/codeql/go-queries/1.6.16"
check older-cli one empty 0 "$analyzed"
check offline-after-first-run one empty 0 "$analyzed" OFFLINE=1
check leftover-empty-pack-folder one leftover 0 "$analyzed"
checkout two
check offline-first-run two empty 1 "$unknown" OFFLINE=1
exit $fail
