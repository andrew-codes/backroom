#!/bin/sh
# Resolve the version the release workflow builds, and whether the run may publish.
#
# Environment:
#   GITHUB_EVENT_NAME  "release" when a GitHub release was published. Then
#                      RELEASE_TAG_NAME is required.
#   RELEASE_TAG_NAME   The tag of the release the build is for, for example v0.1.0:
#                      a published release's tag, or a draft's tag on a merge to
#                      main. Empty (workflow_dispatch) is a dry run that never
#                      publishes.
#   GITHUB_SHA         Used for the dry-run version.
#   GITHUB_OUTPUT      When set, version, tag and should_publish are appended to it.
#
# release-drafter already resolved the next version when it drafted the release,
# so a published or draft release carries it in its tag. This script only checks
# that the tag is a plain semantic version and strips the leading v.
set -eu

event=${GITHUB_EVENT_NAME:-}
tag=${RELEASE_TAG_NAME:-}
if [ "$event" = release ] || [ -n "$tag" ]; then
	if [ -z "$tag" ]; then
		echo "release-version: RELEASE_TAG_NAME must be set for a release event" >&2
		exit 1
	fi
	# MAJOR.MINOR.PATCH with no leading zeros and no prerelease or build suffix.
	if ! printf '%s\n' "$tag" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'; then
		echo "release-version: release tag '$tag' is not vMAJOR.MINOR.PATCH" >&2
		exit 1
	fi
	version=${tag#v}
	should_publish=true
else
	sha=${GITHUB_SHA:-unknown}
	version="0.0.0-dev.$(printf '%s' "$sha" | cut -c1-7)"
	tag="v$version"
	should_publish=false
fi

echo "version=$version tag=$tag should_publish=$should_publish"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
	{
		echo "version=$version"
		echo "tag=$tag"
		echo "should_publish=$should_publish"
	} >>"$GITHUB_OUTPUT"
fi
