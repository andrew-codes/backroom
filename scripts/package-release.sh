#!/bin/sh
# Package the cross-compiled binaries into release archives and a checksums file.
#
# Usage: scripts/package-release.sh <version> <bin-dir> <out-dir>
#
# Expects `make build-all` output in <bin-dir> (backroom-<os>-<arch>[.exe] for the six
# targets) and, for the darwin/arm64 archive, the signed `make build-vz` helpers
# backroom-vzhost and backroom-agent. Writes backroom_<version>_<os>_<arch>.tar.gz
# (linux, darwin) or .zip (windows) and checksums.txt (SHA-256) to <out-dir>.
set -eu

if [ $# -ne 3 ]; then
	echo "usage: $0 <version> <bin-dir> <out-dir>" >&2
	exit 2
fi
version=$1
bin=$2
out=$3

root=$(cd "$(dirname "$0")/.." && pwd)
mkdir -p "$out"
out=$(cd "$out" && pwd)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
	os=${target%/*}
	arch=${target#*/}
	ext=
	[ "$os" = windows ] && ext=.exe
	src="$bin/backroom-$os-$arch$ext"
	if [ ! -f "$src" ]; then
		echo "package-release: missing $src" >&2
		exit 1
	fi
	name="backroom_${version}_${os}_${arch}"
	dir="$stage/$name"
	mkdir -p "$dir"
	cp "$src" "$dir/backroom$ext"
	chmod 755 "$dir/backroom$ext"
	cp "$root/LICENSE" "$root/README.md" "$dir/"
	if [ "$target" = darwin/arm64 ]; then
		# The vz driver needs backroom-vzhost next to backroom.
		for helper in backroom-vzhost backroom-agent; do
			if [ ! -f "$bin/$helper" ]; then
				echo "package-release: missing $bin/$helper for darwin/arm64" >&2
				exit 1
			fi
			cp "$bin/$helper" "$dir/$helper"
			chmod 755 "$dir/$helper"
		done
	fi
	if [ "$os" = windows ]; then
		(cd "$stage" && zip -q -r "$out/$name.zip" "$name")
	else
		tar -C "$stage" -czf "$out/$name.tar.gz" "$name"
	fi
done

(
	cd "$out"
	rm -f checksums.txt
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum backroom_* >checksums.txt
	else
		shasum -a 256 backroom_* >checksums.txt
	fi
)
echo "wrote $(wc -l <"$out/checksums.txt" | tr -d ' ') archives and checksums.txt to $out"
