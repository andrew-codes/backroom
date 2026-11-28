#!/bin/sh
# One-time setup of a macOS base image: finish Setup Assistant and install the
# guest agent. Usage: scripts/vz/prepare-image.sh [name[:tag]]   (default macos:latest)
# Run `bin/backroom image pull <name:tag>` first. See docs/backends/macos.md.
set -eu

ref=${1:-macos:latest}
name=${ref%%:*}
tag=latest
case "$ref" in *:*) tag=${ref#*:} ;; esac

root=$(cd "$(dirname "$0")/../.." && pwd)
bin=${BACKROOM_BIN_DIR:-$root/bin}
home=${BACKROOM_HOME:-$HOME/Library/Application Support/backroom}
image="$home/vz/images/$name/$tag"

for f in "$bin/backroom" "$bin/backroom-vzhost" "$bin/backroom-agent"; do
	[ -x "$f" ] || { echo "missing $f: run 'make build' first" >&2; exit 1; }
done
[ -f "$image/disk.img" ] || { echo "image $name:$tag not found at $image: run 'bin/backroom image pull $ref' first" >&2; exit 1; }

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT INT TERM
mkdir "$stage/agent"
cp "$bin/backroom-agent" "$root/scripts/vz/guest-install.sh" "$stage/agent/"

cat <<MSG
A window with the guest will open. In it:
  1. Click through Setup Assistant and create a user.
  2. Open Terminal and run:  sudo "/Volumes/My Shared Files/agent/guest-install.sh"
  3. Shut the guest down from the Apple menu, then come back here.
MSG
"$bin/backroom-vzhost" prepare --image "$image" --share "$stage/agent" || true

printf 'Press Return once the guest has shut down: '
read -r _

# Mark the image ready, then prove it by booting a throwaway VM and running a command.
sed -i '' 's/"agent_ready": false/"agent_ready": true/' "$image/image.json"
cfg="$stage/verify.yaml"
cat > "$cfg" <<YAML
version: 1
name: prepare-check
image: {name: $name, tag: $tag}
resources: {cpus: 2, memory: 4GiB, disk: 64GiB}
YAML
export BACKROOM_HOME="$home"
cleanup() { "$bin/backroom" down prepare-check >/dev/null 2>&1 || true; }
trap 'cleanup; rm -rf "$stage"' EXIT INT TERM
if "$bin/backroom" -c "$cfg" up && "$bin/backroom" exec prepare-check -- sw_vers; then
	echo "image $name:$tag is ready"
else
	sed -i '' 's/"agent_ready": true/"agent_ready": false/' "$image/image.json"
	echo "the agent did not answer; image left not-ready. See docs/backends/macos.md" >&2
	exit 1
fi
