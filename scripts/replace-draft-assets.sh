#!/bin/sh
# Replace every asset on a draft release with the files in a directory.
#
# Usage: sh scripts/replace-draft-assets.sh <release-id> <dir>
#
# Environment:
#   GH_TOKEN           Token that can write to the repository's releases.
#   GITHUB_REPOSITORY  owner/name of the repository.
#
# A draft has no tag a lookup by name can rely on, so this works on the release
# id. It refuses to touch a release that is no longer a draft, so a build that
# finishes after a person published the release cannot overwrite the final
# assets. Old assets are deleted first because a version bump changes every
# archive name and a plain overwrite would leave the stale ones behind.
set -eu

id=${1:?usage: replace-draft-assets.sh <release-id> <dir>}
dir=${2:?usage: replace-draft-assets.sh <release-id> <dir>}
repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must be set}

draft=$(gh api "repos/$repo/releases/$id" --jq .draft)
if [ "$draft" != true ]; then
	echo "replace-draft-assets: release $id is no longer a draft; leaving its assets alone"
	exit 0
fi

for asset in $(gh api --paginate "repos/$repo/releases/$id/assets" --jq '.[].id'); do
	gh api --method DELETE "repos/$repo/releases/assets/$asset" >/dev/null
done

for file in "$dir"/*; do
	name=$(basename "$file")
	gh api --method POST "https://uploads.github.com/repos/$repo/releases/$id/assets?name=$name" \
		-H "Content-Type: application/octet-stream" --input "$file" >/dev/null
	echo "uploaded $name"
done
