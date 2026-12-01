#!/bin/sh
# Tests for scripts/release-version.sh. Run: sh scripts/release-version.test.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
fail=0

check() { # name, expected output line, env assignments...
	name=$1
	want=$2
	shift 2
	got=$(env -i PATH="$PATH" "$@" sh "$here/release-version.sh" 2>&1) || true
	if [ "$got" != "$want" ]; then
		echo "FAIL $name: want '$want' got '$got'" >&2
		fail=1
	else
		echo "ok   $name"
	fi
}

check first-release "version=0.1.0 tag=v0.1.0 should_publish=true" GITHUB_EVENT_NAME=release RELEASE_TAG_NAME=v0.1.0
check big-version "version=12.30.4 tag=v12.30.4 should_publish=true" GITHUB_EVENT_NAME=release RELEASE_TAG_NAME=v12.30.4
check draft-on-push "version=0.2.0 tag=v0.2.0 should_publish=true" GITHUB_EVENT_NAME=push RELEASE_TAG_NAME=v0.2.0
check draft-bad-tag "release-version: release tag 'main' is not vMAJOR.MINOR.PATCH" GITHUB_EVENT_NAME=push RELEASE_TAG_NAME=main
check dispatch-dry-run "version=0.0.0-dev.abcdef1 tag=v0.0.0-dev.abcdef1 should_publish=false" GITHUB_EVENT_NAME=workflow_dispatch GITHUB_SHA=abcdef1234567890
check no-v "release-version: release tag '0.1.0' is not vMAJOR.MINOR.PATCH" GITHUB_EVENT_NAME=release RELEASE_TAG_NAME=0.1.0
check prerelease "release-version: release tag 'v0.1.0-rc.1' is not vMAJOR.MINOR.PATCH" GITHUB_EVENT_NAME=release RELEASE_TAG_NAME=v0.1.0-rc.1
check leading-zero "release-version: release tag 'v01.2.3' is not vMAJOR.MINOR.PATCH" GITHUB_EVENT_NAME=release RELEASE_TAG_NAME=v01.2.3
check empty-tag "release-version: RELEASE_TAG_NAME must be set for a release event" GITHUB_EVENT_NAME=release

out=$(mktemp)
env -i PATH="$PATH" GITHUB_EVENT_NAME=release RELEASE_TAG_NAME=v1.2.3 GITHUB_OUTPUT="$out" sh "$here/release-version.sh" >/dev/null
if [ "$(cat "$out")" != "$(printf 'version=1.2.3\ntag=v1.2.3\nshould_publish=true')" ]; then
	echo "FAIL github-output" >&2
	fail=1
else
	echo "ok   github-output"
fi
rm -f "$out"
exit $fail
