#!/bin/sh
# Run CodeQL locally the way .github/workflows/codeql.yml does.
#
#   scripts/codeql.sh             analyze the whole repo; fail on any alert
#   scripts/codeql.sh --changed   same, but only alerts in files changed since
#                                 the default branch count (see scripts/changed.sh)
#
# Same as the workflow: language go, autobuild (no custom build command), the
# default code-scanning query suite. The database and SARIF go to .codeql/
# (git-ignored): results at .codeql/results.sarif.
#
# Local runs analyze this machine's GOOS (the workflow runs on Linux), so files
# behind other platforms' build constraints are not covered here.
set -eu

changed_only=0
case ${1:-} in
--changed) changed_only=1 ;;
"") ;;
*)
	echo "usage: $0 [--changed]" >&2
	exit 2
	;;
esac

if ! command -v codeql >/dev/null 2>&1; then
	echo "codeql: the CodeQL CLI is not installed or not on PATH." >&2
	echo "  macOS:  brew install --cask codeql" >&2
	echo "  other:  https://github.com/github/codeql-action/releases (codeql-bundle)" >&2
	exit 127
fi

root=$(git rev-parse --show-toplevel)
cd "$root"
out=.codeql
db=$out/db
sarif=$out/results.sarif

mkdir -p "$out"
rm -f "$sarif"

# Use the pack released with the installed CLI, because an older CLI cannot
# always read the newest pack. Every later use must name the version: a failed
# download leaves an empty version folder in the cache, and a lookup without a
# version fails while one is there.
cli=$(codeql version --format=terse | tr -d '\r') # Windows prints CRLF
manifest=https://raw.githubusercontent.com/github/codeql/codeql-cli/v$cli/go/ql/src/qlpack.yml
version_file=$out/go-queries-version-for-cli-$cli
if [ ! -s "$version_file" ]; then
	curl -fsS -m 60 "$manifest" 2>"$out/pack.log" | sed -n 's/^version: //p' >"$version_file"
	if [ ! -s "$version_file" ]; then
		cat "$out/pack.log" >&2
		echo "codeql: could not look up which codeql/go-queries version was released with CodeQL CLI $cli: $manifest" >&2
		exit 1
	fi
fi
pack=codeql/go-queries@$(cat "$version_file")
suite=$pack:codeql-suites/go-code-scanning.qls

echo "codeql: building database ($db)"
codeql database create "$db" --language=go --source-root="$root" --overwrite --threads=0 >"$out/create.log" 2>&1 || {
	cat "$out/create.log" >&2
	if grep -q "Bad CPU type" "$out/create.log"; then
		echo "codeql: the cask's build tracer is x86_64; on Apple silicon run: softwareupdate --install-rosetta --agree-to-license" >&2
	fi
	echo "codeql: database creation failed" >&2
	exit 1
}

# The Homebrew cask ships the CLI without query packs (the workflow's action
# bundles them). Fetch the Go pack once; it is cached under ~/.codeql/packages.
if ! codeql resolve queries "$suite" >/dev/null 2>&1; then
	echo "codeql: downloading $pack"
	codeql pack download "$pack" >"$out/pack.log" 2>&1 || {
		cat "$out/pack.log" >&2
		echo "codeql: could not download $pack, the pack released with CodeQL CLI $cli" >&2
		exit 1
	}
fi

echo "codeql: analyzing ($suite)"
codeql database analyze "$db" "$suite" --format=sarif-latest --output="$sarif" \
	--sarif-category=/language:go --threads=0 >"$out/analyze.log" 2>&1 || {
	cat "$out/analyze.log" >&2
	echo "codeql: analysis failed" >&2
	exit 1
}

changed_list=
if [ "$changed_only" = 1 ]; then
	changed_list=$out/changed-files.txt
	scripts/changed.sh files >"$changed_list"
fi

python3 -I - "$sarif" "$changed_list" .github/codeql/codeql-config.yml <<'PY'
import json
import sys

sarif_path, changed_path, config_path = sys.argv[1], sys.argv[2], sys.argv[3]
# The CLI does not apply the config's query-filters (the GitHub action does), so
# drop the rules it excludes here.
with open(config_path) as f:
    excluded = {l.split("id:", 1)[1].strip() for l in f if l.strip().startswith("id:")}
changed = None
if changed_path:
    with open(changed_path) as f:
        changed = {line.strip() for line in f if line.strip()}

with open(sarif_path) as f:
    sarif = json.load(f)

alerts = []
total = 0
for run in sarif.get("runs", []):
    for res in run.get("results", []):
        total += 1
        loc = (res.get("locations") or [{}])[0].get("physicalLocation", {})
        path = loc.get("artifactLocation", {}).get("uri", "?")
        line = loc.get("region", {}).get("startLine", 0)
        if res.get("ruleId") in excluded:
            total -= 1
            continue
        if changed is not None and path not in changed:
            continue
        alerts.append((path, line, res.get("level", "warning"), res.get("ruleId", "?"), res.get("message", {}).get("text", "")))

scope = "changed files" if changed is not None else "repo"
for path, line, level, rule, msg in sorted(alerts):
    print(f"{path}:{line}: {level}: [{rule}] {msg}")
if changed is not None and total != len(alerts):
    print(f"codeql: {total - len(alerts)} alert(s) outside changed files ignored")
if alerts:
    print(f"codeql: {len(alerts)} alert(s) in {scope}; SARIF: {sarif_path}")
    sys.exit(1)
print(f"codeql: no alerts in {scope}; SARIF: {sarif_path}")
PY
