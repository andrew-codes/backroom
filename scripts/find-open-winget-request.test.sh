#!/bin/sh
# Tests for scripts/find-open-winget-request.sh. Intent: a release opens no second
# request in microsoft/winget-pkgs while one for backroom is open (decision 0082).
# Needs jq. Run: sh scripts/find-open-winget-request.test.sh
#
# The answers are GitHub's own, read on 2026-12-27 and cut to the fields that
# name a request. 1.3.0 and 1.3.1 were both open that day.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fail=0

mkdir "$work/bin" "$work/answers"
# gh api ... -f q=<query> ... --jq <filter>: answer the recorded query through the
# filter, as gh does. An answer belongs to its query, so any other query fails.
cat >"$work/bin/gh" <<'GH'
#!/bin/sh
while [ $# -gt 0 ]; do
	case "$1" in
	-f) case "$2" in q=*) query=${2#q=} ;; esac; shift ;;
	--jq) filter=$2; shift ;;
	esac
	shift
done
for name in "$ANSWERS"/*; do
	[ "$query" = "repo:microsoft/winget-pkgs is:pr is:open in:title \"${name##*/}\"" ] && exec jq -r "$filter" "$name"
done
echo "gh: HTTP 502" >&2
exit 1
GH
chmod +x "$work/bin/gh"

cat >"$work/answers/andrew-codes.backroom" <<'JSON'
{"total_count":2,"incomplete_results":false,"items":[{"number":516660,"title":"andrew-codes.backroom version 1.3.1","html_url":"https://github.com/microsoft/winget-pkgs/pull/516660","state":"open"},{"number":512555,"title":"andrew-codes.backroom version 1.3.0","html_url":"https://github.com/microsoft/winget-pkgs/pull/512555","state":"open"}]}
JSON
cat >"$work/answers/andrew-codes.nothing" <<'JSON'
{"total_count":0,"incomplete_results":false,"items":[]}
JSON
cat >"$work/answers/Zen-Team.Zen-Browser" <<'JSON'
{"total_count":1,"incomplete_results":false,"items":[{"number":519308,"title":"Update version: Zen-Team.Zen-Browser.Twilight version 1.29t","html_url":"https://github.com/microsoft/winget-pkgs/pull/519308","state":"open"}]}
JSON
# What GitHub documents for a search that ran out of time.
cat >"$work/answers/andrew-codes.timeout" <<'JSON'
{"total_count":0,"incomplete_results":true,"items":[]}
JSON

run() { # name, package id, expected exit, expected GITHUB_OUTPUT, expected texts...
	name=$1 id=$2 status=$3 want=$4
	shift 4
	rc=0
	: >"$work/output"
	out=$(PATH="$work/bin:$PATH" ANSWERS="$work/answers" GITHUB_OUTPUT="$work/output" sh "$here/find-open-winget-request.sh" "$id" v1.4.0 2>&1) || rc=$?
	if [ "$rc" -ne 0 ]; then rc=1; fi
	if [ "$rc" != "$status" ]; then echo "FAIL $name: exit $rc, want $status: $out" >&2; fail=1; return; fi
	got=$(cat "$work/output")
	if [ "$got" != "$want" ]; then echo "FAIL $name: step output '$got', want '$want': $out" >&2; fail=1; return; fi
	for text in "$@"; do
		case "$out" in
		*"$text"*) ;;
		*) echo "FAIL $name: want '$text', got: $out" >&2; fail=1; return ;;
		esac
	done
	echo "ok   $name"
}

run open-requests-are-named andrew-codes.backroom 0 open=true \
	"::notice::v1.4.0 was not sent" \
	"https://github.com/microsoft/winget-pkgs/pull/516660 (andrew-codes.backroom version 1.3.1)" \
	"https://github.com/microsoft/winget-pkgs/pull/512555 (andrew-codes.backroom version 1.3.0)" \
	"with tag v1.4.0 and store winget"
run none-open andrew-codes.nothing 0 open=false "No request for andrew-codes.nothing is open"
run longer-name-is-another-package Zen-Team.Zen-Browser 0 open=false "No request for Zen-Team.Zen-Browser is open"
run unfinished-search-fails-closed andrew-codes.timeout 1 "" "did not finish the search"
run gh-error-fails-closed andrew-codes.unanswered 1 "" "HTTP 502"
exit $fail
