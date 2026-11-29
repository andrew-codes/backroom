#!/bin/sh
# Measure how fast the firecracker backend boots a guest.
#
# Usage: scripts/firecracker-boot-bench.sh [-n runs] [-b bin/backroom] [-c backroom.yaml]
#
# For each run it does `backroom up` and `backroom down` on the definition and
# prints two numbers in milliseconds: boot_ms, which the driver records in the
# VM's vm.json (firecracker launched to the guest agent answering), and wall,
# the whole `up` command including the tap and port setup. It ends with the
# median of each. The definition must use backend: firecracker. Linux only.
set -eu

runs=5
bin=bin/backroom
cfg=backroom.yaml
while getopts n:b:c: opt; do
	case $opt in
	n) runs=$OPTARG ;;
	b) bin=$OPTARG ;;
	c) cfg=$OPTARG ;;
	*) echo "usage: $0 [-n runs] [-b bin/backroom] [-c backroom.yaml]" >&2; exit 2 ;;
	esac
done
[ "$(uname -s)" = Linux ] || { echo "firecracker runs on Linux only" >&2; exit 2; }
command -v jq >/dev/null 2>&1 || { echo "jq is required" >&2; exit 2; }

name=$(sed -n 's/^name:[[:space:]]*//p' "$cfg" | head -n 1 | tr -d "\"'")
[ -n "$name" ] || { echo "no name in $cfg" >&2; exit 2; }
home=${BACKROOM_HOME:-${XDG_DATA_HOME:-$HOME/.local/share}/backroom}
vmjson=$home/firecracker/vms/$name/vm.json
now_ms() { date +%s%3N; }

"$bin" -c "$cfg" down >/dev/null 2>&1 || true
boots=""
walls=""
i=1
while [ "$i" -le "$runs" ]; do
	start=$(now_ms)
	"$bin" -c "$cfg" up >/dev/null
	wall=$(($(now_ms) - start))
	boot=$(jq -r .boot_ms "$vmjson")
	echo "run $i: boot_ms=$boot wall=$wall"
	boots="$boots $boot"
	walls="$walls $wall"
	"$bin" -c "$cfg" down >/dev/null
	i=$((i + 1))
done

median() { printf '%s\n' "$@" | sort -n | awk '{a[NR]=$1} END {print a[int((NR+1)/2)]}'; }
# shellcheck disable=SC2086
echo "median: boot_ms=$(median $boots) wall=$(median $walls)"
