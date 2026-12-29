#!/usr/bin/env bash
# Build a throwaway virtual machine with VirtualBox, Proxmox VE or VMware
# Workstation inside it, boot a backroom Windows 11 guest there with its network
# off, and print how far the guest's clock is from the host's right after `up`,
# with the host west and then east of UTC. The machine is deleted afterwards.
# Nothing is installed on this computer: QEMU runs in a Docker container.
# See agent-docs/clock-hosts.md.
#
#   scripts/clock-hosts/run.sh virtualbox|proxmox|vmware <backroom binary for linux/amd64>
#
# IMAGE         image in this computer's backroom store (default win11-amd64:1)
# ZONES         host time zones (default "America/New_York Asia/Tokyo")
# CACHE         downloads and the machine's disk (default ~/.cache/backroom/clock-hosts)
# VMWARE_BUNDLE the VMware Workstation installer, for vmware only
# MIN_FREE_GIB  free space that must remain on CACHE's disk (default 150)
# KEEP=1        leave the machine running for a look; stop it with docker rm -f
#
# The container uses at most 6 GiB and 8 CPUs, and one host runs at a time.
set -euo pipefail

usage() { sed -n '2,/^set /p' "$0" | sed '$d;s/^# \{0,1\}//'; exit 2; }
[ $# -eq 2 ] || usage
product=$1
case $product in virtualbox | proxmox | vmware) ;; *) usage ;; esac
binary=$(readlink -f "$2")
[ -f "$binary" ] || { echo "no backroom binary at $2" >&2; exit 2; }
[ "$product" != vmware ] || [ -f "${VMWARE_BUNDLE:-}" ] || { echo "set VMWARE_BUNDLE to the VMware Workstation .bundle installer" >&2; exit 2; }
[ -w /dev/kvm ] || { echo "/dev/kvm is not usable" >&2; exit 2; }

here=$(cd "$(dirname "$0")" && pwd)
cache=${CACHE:-$HOME/.cache/backroom/clock-hosts}
store=${BACKROOM_HOME:-$HOME/.local/share/backroom}/images
image=${IMAGE:-win11-amd64:1}
digest=$(cat "$store/refs/${image%%:*}/${image#*:}") || { echo "no image $image in $store" >&2; exit 2; }
blob=$store/blobs/${digest#sha256:}
[ -f "$blob/windows.qcow2" ] || { echo "$image has no windows.qcow2" >&2; exit 2; }

mkdir -p "$cache"
free=$(($(df --output=avail -k "$cache" | tail -1) / 1024 / 1024))
need=$((${MIN_FREE_GIB:-150} + 90))
[ "$free" -ge "$need" ] || { echo "$free GiB free, a host needs $need GiB to leave ${MIN_FREE_GIB:-150} GiB" >&2; exit 2; }

# One run at a time. Holding the lock also means that any work folder still here
# belongs to a run that was killed before it could remove it.
exec 9>"$cache/lock"
flock -n 9 || { echo "a clock host run is already going" >&2; exit 2; }

name=backroom-clock-host
if docker container inspect "$name" >/dev/null 2>&1; then
  echo "a clock host is already running: docker rm -f $name" >&2
  exit 2
fi
rm -rf "$cache"/work.*
docker build -q --build-arg uid="$(id -u)" -t backroom-clock-host "$here" >/dev/null
work=$(mktemp -d "$cache/work.XXXXXX")
cleanup() {
  [ "${KEEP:-0}" = 1 ] && { echo "kept: docker rm -f $name; rm -rf $work"; return; }
  docker rm -f "$name" >/dev/null 2>&1 || true
  rm -rf "$work"
}
# A signal ends the script, and ending it runs cleanup.
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

cp "$binary" "$work/backroom"
[ "$product" != vmware ] || cp "$VMWARE_BUNDLE" "$work/vmware.bundle"
docker run -d --name "$name" --init --memory 6g --cpus 8 \
  --user "$(id -u):$(id -g)" --group-add "$(stat -c %g /dev/kvm)" --device /dev/kvm \
  -v "$cache:/cache" -v "$work:/work" -v "$here:/scripts:ro" -v "$blob:/image:ro" \
  backroom-clock-host sleep infinity >/dev/null
# In the background so that a signal is handled now, not when the host is done.
docker exec -e ZONES="${ZONES:-America/New_York Asia/Tokyo}" "$name" bash /scripts/host.sh "$product" 9>&- &
wait $!
