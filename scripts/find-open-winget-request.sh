#!/bin/sh
# Look for an open request for a package in microsoft/winget-pkgs before the
# release workflow opens another one.
#
# Usage: sh scripts/find-open-winget-request.sh <package-id> <tag>
#
# Moderators review these requests by hand and a review can take weeks, so
# backroom keeps one open at a time. When one is open, this sets open=true and
# writes a notice that names it and says how to send <tag> later. Otherwise it
# sets open=false. A failed or incomplete search fails the script, so a read
# error never reads as "none open".
#
# Environment: GH_TOKEN for gh; GITHUB_OUTPUT (optional).
set -eu

id=${1:?usage: find-open-winget-request.sh <package-id> <tag>}
tag=${2:?usage: find-open-winget-request.sh <package-id> <tag>}

# The search also returns longer names: Zen-Team.Zen-Browser finds
# Zen-Team.Zen-Browser.Twilight, which is another package. So the filter compares
# whole names, in lower case because winget ignores case.
found=$(gh api --method GET search/issues \
	-f "q=repo:microsoft/winget-pkgs is:pr is:open in:title \"$id\"" -f per_page=100 \
	--jq '
		("'"$id"'" | ascii_downcase) as $id
		| .incomplete_results as $incomplete
		| [.items[] | select([.title | ascii_downcase | splits("[^a-z0-9.+_-]+")] | index($id)) | "\(.html_url) (\(.title))"]
		| if . == [] and $incomplete then error("GitHub did not finish the search for open winget requests") else join(", ") end
	')

if [ -n "$found" ]; then
	open=true
	echo "::notice::$tag was not sent to winget, because a request for $id is still open: $found. When none is open, run the Release workflow by hand with tag $tag and store winget."
else
	open=false
	echo "No request for $id is open in microsoft/winget-pkgs."
fi

echo "open=$open"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
	echo "open=$open" >>"$GITHUB_OUTPUT"
fi
