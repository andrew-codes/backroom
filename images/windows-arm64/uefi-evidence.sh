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
echo "== boot entries in $dir/efivars.fd (what dmpstore Boot0000 BootOrder would show in the shell)"
if [ -f "$dir/efivars.fd" ]; then
  python3 -I - "$dir/efivars.fd" <<'PY'
import re, struct, sys
data = open(sys.argv[1], "rb").read()
GLOBAL = bytes.fromhex("61DFE48BCA93D211AA0D00E098032B8C")  # EFI global variable GUID
# Flash variable header states: 0x3F is a live variable, 0x3E a live one whose
# replacement is being written, anything else (0x3D, 0x3C, ...) was deleted.
LIVE = (0x3F, 0x3E)
entries = []
for m in re.finditer(rb"(?:[ -~]\x00){4,}", data):
    name = m.group().decode("utf-16-le")
    if not re.fullmatch(r"Boot[0-9A-F]{4}|BootOrder", name):
        continue
    h = m.start() - 60  # authenticated variable header is 60 bytes
    if h < 0 or data[h:h+2] != b"\xaa\x55" or data[h+44:h+60] != GLOBAL:
        continue
    nsize, dsize = struct.unpack_from("<II", data, h + 36)
    if nsize != len(m.group()) + 2:
        continue
    off = h + 60 + nsize  # data follows the name directly
    entries.append((name, data[h+2], data[off:off+dsize]))

def desc(v):
    # EFI_LOAD_OPTION: Attributes(4) FilePathListLength(2) Description(UTF-16, NUL ended)
    end = v.find(b"\x00\x00", 6)
    while end != -1 and end % 2:
        end = v.find(b"\x00\x00", end + 1)
    return v[6:end].decode("utf-16-le", "replace") if end != -1 else "?"

live = {}
for name, state, val in entries:
    if state in LIVE:
        live[name] = val
    elif name in live and name != "BootOrder":
        del live[name]
order = live.get("BootOrder")
print("BootOrder:", " ".join("Boot%04X" % struct.unpack_from("<H", order, i)[0]
      for i in range(0, len(order), 2)) if order else "(none)")
listed = set()
if order:
    listed = {"Boot%04X" % struct.unpack_from("<H", order, i)[0] for i in range(0, len(order), 2)}
for name in sorted(n for n in {e[0] for e in entries} if n != "BootOrder"):
    if name in live:
        note = "in BootOrder" if name in listed else "NOT IN BootOrder"
        print("  %s  %s  (%s)" % (name, desc(live[name]), note))
    else:
        last = [e for e in entries if e[0] == name][-1]
        print("  %s  DELETED  (%s)" % (name, desc(last[2])))
print()
print("Expected after Setup's first restart: a live 'Windows Boot Manager' entry, listed in BootOrder.")
print("A DELETED entry means firmware dropped it: QEMU bootindex or -boot makes edk2 rewrite BootOrder")
print("on every boot and delete entries it did not list. The template must not use bootindex.")
PY
else
  echo "(missing: no efivars.fd, the build was cleaned up)"
fi
