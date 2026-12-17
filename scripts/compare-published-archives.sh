#!/bin/sh
# Decide whether a run of the release workflow may touch a published release's assets.
#
# Usage: sh scripts/compare-published-archives.sh <tag> <dist-dir>
#
# A published version's archives never change: winget and Chocolatey pin each
# Windows zip by hash. The release's own build is the one whose checksums.txt was
# uploaded after the release was published. A checksums.txt from before that is
# the draft build's leftover and is not the published set. When the release
# carries the former, this sets keep=true, so the caller uploads and attests
# nothing, and reports every archive whose rebuilt hash differs from the
# published one. It never fails on a difference; the published archives are what
# ships. Otherwise (a first publish, or the assets were deleted on purpose) it
# sets keep=false and the caller uploads as usual. A failed gh call fails the
# script, so a read error never reads as "nothing published".
#
# Environment: GH_TOKEN and GITHUB_REPOSITORY for gh; GITHUB_OUTPUT (optional).
set -eu

tag=${1:?usage: compare-published-archives.sh <tag> <dist-dir>}
dist=${2:?usage: compare-published-archives.sh <tag> <dist-dir>}
repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must be set}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Both times are UTC in the same format, so they compare as text.
view=$(gh release view "$tag" --repo "$repo" --json publishedAt,assets)
times=$(printf '%s' "$view" | jq -r '[.publishedAt // "", ([.assets[] | select(.name == "checksums.txt") | .createdAt] | first // "")] | @tsv')
published_at=$(printf '%s' "$times" | cut -f1)
uploaded_at=$(printf '%s' "$times" | cut -f2)

keep=false
if [ -n "$published_at" ] && [ -n "$uploaded_at" ] && [ "$uploaded_at" \> "$published_at" ]; then
	keep=true
	gh release download "$tag" --repo "$repo" --pattern checksums.txt --dir "$tmp"
	[ -s "$tmp/checksums.txt" ] || { echo "::error::The published checksums.txt is empty." >&2; exit 1; }
fi

if [ "$keep" = true ]; then
	changed=0
	while read -r sum name; do
		name=${name#\*}
		old=$(awk -v f="$name" '{ n = $2; sub(/^\*/, "", n) } n == f { print $1 }' "$tmp/checksums.txt")
		if [ -z "$old" ]; then
			echo "::warning::$name is not on the published release and was not added."
			changed=1
		elif [ "$old" != "$sum" ]; then
			echo "::warning::$name was rebuilt with a different hash; the published one stays."
			changed=1
		fi
	done <"$dist/checksums.txt"
	if [ "$changed" = 0 ]; then
		echo "::notice::The rebuilt archives are identical to the ones published for $tag; nothing was uploaded."
	else
		echo "::notice::$tag already has published archives; nothing was uploaded or attested."
	fi
else
	echo "$tag has no checksums.txt uploaded after its publication; uploading as for a first publish."
fi

echo "keep=$keep"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
	echo "keep=$keep" >>"$GITHUB_OUTPUT"
fi
