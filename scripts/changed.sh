#!/bin/sh
# List what the current change touches, so local checks can run only on that.
#
#   scripts/changed.sh files   changed files (one per line)
#   scripts/changed.sh go      "yes" and exit 0 if Go sources or build inputs changed, else exit 1
#   scripts/changed.sh gofiles changed Go files that still exist (one per line)
#   scripts/changed.sh pkgs    changed Go packages (./dir), one per line
#   scripts/changed.sh affected  changed packages plus every package that imports them
#
# "Changed" is everything since the merge base with the default branch: commits
# on this branch, staged and unstaged edits, and untracked files. When no base
# can be found it falls back to all tracked files, so a check never silently
# skips work it should have done. Override the base with CHANGED_BASE=<rev>.
set -eu

mode=${1:-files}
root=$(git rev-parse --show-toplevel)
cd "$root"

base=${CHANGED_BASE:-}
if [ -z "$base" ]; then
	for ref in origin/main main origin/master master; do
		if git rev-parse --verify --quiet "$ref^{commit}" >/dev/null; then
			base=$(git merge-base "$ref" HEAD 2>/dev/null || true)
			[ -n "$base" ] && break
		fi
	done
fi

files() {
	if [ -n "$base" ]; then
		{
			git diff --name-only --diff-filter=ACMRD "$base"
			git ls-files --others --exclude-standard
		} | sort -u
	else
		git ls-files
	fi
}

# Go inputs: sources, module files and the linter config. A change to the
# module files or linter config can affect every package.
is_go_input() {
	case $1 in
	*.go | go.mod | go.sum | .golangci.yml | .golangci.yaml) return 0 ;;
	esac
	return 1
}

is_global_input() {
	case $1 in
	go.mod | go.sum | .golangci.yml | .golangci.yaml) return 0 ;;
	esac
	return 1
}

changed=$(files)

has_go() {
	printf '%s\n' "$changed" | while IFS= read -r f; do
		[ -n "$f" ] && is_go_input "$f" && echo yes && break
	done | grep -q yes
}

has_global() {
	printf '%s\n' "$changed" | while IFS= read -r f; do
		[ -n "$f" ] && is_global_input "$f" && echo yes && break
	done | grep -q yes
}

pkgs() {
	if has_global; then
		echo ./...
		return
	fi
	printf '%s\n' "$changed" | while IFS= read -r f; do
		case $f in
		*.go)
			d=$(dirname "$f")
			# A deleted directory has nothing left to check.
			[ -d "$d" ] && echo "./$d"
			;;
		esac
	done | sed 's|^\./\.$|.|' | sort -u
}

case $mode in
files) printf '%s\n' "$changed" | sed '/^$/d' ;;
go)
	if has_go; then echo yes; else exit 1; fi
	;;
gofiles)
	printf '%s\n' "$changed" | while IFS= read -r f; do
		case $f in
		*.go) [ -f "$f" ] && echo "$f" ;;
		esac
	done
	;;
pkgs) pkgs ;;
affected)
	list=$(pkgs)
	[ -z "$list" ] && exit 0
	if [ "$list" = "./..." ]; then
		echo ./...
		exit 0
	fi
	# Import paths of the changed packages, then every package whose
	# dependency closure contains one of them.
	# shellcheck disable=SC2086
	roots=$(go list $list | sort -u)
	go list -f '{{.ImportPath}} {{join .Deps " "}}' ./... | awk -v roots="$roots" '
		BEGIN { n = split(roots, r, "\n"); for (i = 1; i <= n; i++) want[r[i]] = 1 }
		{
			if ($1 in want) { print $1; next }
			for (i = 2; i <= NF; i++) if ($i in want) { print $1; break }
		}' | sort -u
	;;
*)
	echo "usage: $0 files|go|gofiles|pkgs|affected" >&2
	exit 2
	;;
esac
