#!/bin/sh
# Prints the UEFI evidence a failed Windows ARM64 build leaves in its output
# directory: the firmware and startup.nsh console log, and the boot entries
# stored in the UEFI variable store. Use it after a build that ended in the UEFI
# shell or in "Timeout waiting for WinRM", ran with -on-error=abort.
#
#   uefi-evidence.sh [output-directory]    default: packer/output/windows-arm64
set -eu

here=$(cd "$(dirname "$0")" && pwd)
dir=${1:-$here/packer/output/windows-arm64}
[ -d "$dir" ] || { echo "no such directory: $dir" >&2; exit 1; }

echo "== console log: $dir/uefi-serial.log (last 80 lines)"
if [ -f "$dir/uefi-serial.log" ]; then
  tail -n 80 "$dir/uefi-serial.log" | python3 -I -c '
import re, sys
sys.stdout.write(re.sub(r"\x1b\[[0-9;?=]*[A-Za-z]", "", sys.stdin.read().replace("\r", "")))'
else
  echo "(missing: the build did not start QEMU, or it ran without the serial log)"
fi

echo
echo "== boot entries in $dir/efivars.fd"
if [ -f "$dir/efivars.fd" ]; then
  python3 -I - "$dir/efivars.fd" <<'PY'
import re, sys
data = open(sys.argv[1], "rb").read()
names = set()
for m in re.finditer(rb"(?:[ -~]\x00){4,}", data):
    s = m.group().decode("utf-16-le")
    if re.search(r"Boot[0-9A-F]{4}$|BootOrder|Windows Boot Manager|bootmgfw|BOOTAA64|EFI Internal Shell|UEFI QEMU", s):
        names.add(s)
for s in sorted(names):
    print(s)
print()
print("A 'Windows Boot Manager' line means Setup (or startup.nsh) left a boot entry.")
print("A leftover line can also be a deleted entry: the shell command bcfg boot dump is authoritative.")
PY
else
  echo "(missing: no efivars.fd, the build was cleaned up)"
fi
