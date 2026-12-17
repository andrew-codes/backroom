#!/bin/sh
# Decide whether a re-run of the release workflow may touch the release's assets.
#
# Usage: sh scripts/compare-published-archives.sh <tag> <dist-dir>
#
# A published version's archives never change: winget and Chocolatey pin each
# Windows zip by hash. If the release already carries checksums.txt, this sets
# keep=true, so the caller uploads and attests nothing, and reports every
# archive whose rebuilt hash differs from the published one. It never fails on a
# difference; the published archives are what ships. Without a published
# checksums.txt (a first publish, or the assets were deleted on purpose) it
# sets keep=false and the caller uploads as usual.
#
# Environment: GH_TOKEN and GITHUB_REPOSITORY for gh; GITHUB_OUTPUT (optional).
set -eu

tag=${1:?usage: compare-published-archives.sh <tag> <dist-dir>}
dist=${2:?usage: compare-published-archives.sh <tag> <dist-dir>}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

keep=false
if gh release download "$tag" --repo "${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must be set}" --pattern checksums.txt --dir "$tmp" 2>/dev/null && [ -s "$tmp/checksums.txt" ]; then
	keep=true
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
	echo "$tag has no published checksums.txt; uploading as for a first publish."
fi

echo "keep=$keep"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
	echo "keep=$keep" >>"$GITHUB_OUTPUT"
fi
