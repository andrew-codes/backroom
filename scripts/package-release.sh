#!/bin/sh
# Package the cross-compiled binaries into release archives and a checksums file.
#
# Usage: scripts/package-release.sh <version> <bin-dir> <out-dir>
#
# Expects `make build-all` output in <bin-dir> (backroom-<os>-<arch>[.exe] for the six
# targets) and, for the darwin/arm64 archive, the signed `make build-vz` helpers
# backroom-vzhost and backroom-agent. Needs Python 3 and the Go toolchain used
# to build the binaries. Writes backroom_<version>_<os>_<arch>.tar.gz (linux,
# darwin) or .zip (windows) and checksums.txt (SHA-256) to <out-dir>.
#
# The archives are byte-for-byte reproducible: the same binaries and the same
# commit give the same SHA-256, whenever and wherever this runs. winget and
# Chocolatey pin each Windows archive by hash, so a published version must never
# be re-packed into different bytes. Every file time is the commit time (or
# SOURCE_DATE_EPOCH when set), entries go in a fixed order, and no extra zip
# fields or gzip name and time are stored.
set -eu

if [ $# -ne 3 ]; then
	echo "usage: $0 <version> <bin-dir> <out-dir>" >&2
	exit 2
fi
version=$1
bin=$2
out=$3

root=$(cd "$(dirname "$0")/.." && pwd)
# zip stores local time and touch -t reads it; fix both to UTC.
TZ=UTC
export TZ
epoch=${SOURCE_DATE_EPOCH:-$(git -C "$root" log -1 --format=%ct)}
stamp=$(date -u -d "@$epoch" +%Y%m%d%H%M.%S 2>/dev/null || date -u -r "$epoch" +%Y%m%d%H%M.%S)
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
	cp "$root/LICENSE" "$root/NOTICE" "$root/README.md" "$dir/"
	set -- "$dir/backroom$ext"
	if [ "$target" = darwin/arm64 ]; then
		# The vz driver needs backroom-vzhost next to backroom.
		for helper in backroom-vzhost backroom-agent; do
			if [ ! -f "$bin/$helper" ]; then
				echo "package-release: missing $bin/$helper for darwin/arm64" >&2
				exit 1
			fi
			cp "$bin/$helper" "$dir/$helper"
			chmod 755 "$dir/$helper"
			set -- "$@" "$dir/$helper"
		done
	fi
	python3 "$root/scripts/release-notice.py" "$@" >>"$dir/NOTICE"
	find "$dir" -exec touch -t "$stamp" {} +
	# Sorted names, so the order never depends on the file system.
	files=$(cd "$stage" && find "$name" -type f | LC_ALL=C sort)
	if [ "$os" = windows ]; then
		rm -f "$out/$name.zip"
		# -X drops the extra fields (times, owners); -D drops directory entries.
		(cd "$stage" && printf '%s\n' "$files" | zip -q -X -D "$out/$name.zip" -@)
	else
		# gzip -n stores no file name or time. A runner image gives every run the
		# same owner, so tar's owner fields repeat too.
		(cd "$stage" && printf '%s\n' "$files" | tr '\n' '\0' | xargs -0 tar -cf - | gzip -n -9 >"$out/$name.tar.gz")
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
