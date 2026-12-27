#!/usr/bin/env bash
# Check that a backend never touches host focus.
#
# Runs against any backend: it only uses the backroom CLI on a VM that is
# already up. It records the host's focused window and mouse position, drives
# the guest (screenshot, key, type, move, click), records them again and
# compares.
#
#   scripts/verify-no-host-focus.sh [-b bin/backroom] [-c backroom.yaml] <vm-name>
#
# Exit 0: focus and pointer were unchanged (a real verdict, the probe worked).
# Exit 1: the host's focus or pointer changed.
# Exit 2: no verdict - the host probe is unavailable or unstable. This is never
#         a pass: fix the probe (see the message) and run again.
#
# Probes: macOS uses osascript JXA (NSWorkspace frontmost app, NSEvent mouse position). Linux needs an X11
# session with xdotool. Windows (Git Bash) uses PowerShell and user32, and
# needs a connected, unlocked desktop: a locked one gives no reading.
# FOCUS_PROBE=<command> replaces the built-in probe; the command prints
# "<focused window>|<x,y>" (used to test this script and to add a platform).
# Do not touch the mouse or switch windows while it runs.
set -u

bin=bin/backroom
cfg=
while getopts "b:c:h" o; do
  case $o in
    b) bin=$OPTARG ;;
    c) cfg=$OPTARG ;;
    *) sed -n '2,21p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
  esac
done
shift $((OPTIND - 1))
vm=${1:-}
[ -n "$vm" ] || { echo "usage: $0 [-b bin/backroom] [-c backroom.yaml] <vm-name>" >&2; exit 2; }
br=("$bin")
[ -n "$cfg" ] && br+=(-c "$cfg")

inconclusive() { echo "INCONCLUSIVE: $*" >&2; exit 2; }

# probe prints "<focused window>|<mouse x,y>" or fails.
probe() {
  if [ -n "${FOCUS_PROBE:-}" ]; then "$FOCUS_PROBE"; return; fi
  case "$(uname -s)" in
    Darwin)
      # NSWorkspace needs no Automation permission, unlike System Events.
      # When macOS refuses the reading, frontmostApplication is nil and JXA turns
      # its name and pid into "undefined" with exit 0, so equal readings would
      # pass without having seen the host.
      osascript -l JavaScript -e 'ObjC.import("AppKit"); var p=$.NSEvent.mouseLocation; var a=$.NSWorkspace.sharedWorkspace.frontmostApplication; if (a.isNil()) throw new Error("macOS did not say which app is in front"); ObjC.unwrap(a.localizedName)+"("+a.processIdentifier+")|"+Math.round(p.x)+","+Math.round(p.y)' ;;
    Linux)
      [ -n "${DISPLAY:-}" ] || { echo "no DISPLAY: there is no X11 session whose focus could be checked" >&2; return 1; }
      command -v xdotool >/dev/null || { echo "xdotool is not installed" >&2; return 1; }
      local win mouse
      win=$(xdotool getwindowfocus 2>&1) || { echo "$win" >&2; return 1; }
      mouse=$(xdotool getmouselocation 2>&1 | sed -n 's/^x:\([0-9-]*\) y:\([0-9-]*\).*/\1,\2/p')
      [ -n "$mouse" ] || return 1
      echo "$win|$mouse" ;;
    MINGW* | MSYS* | CYGWIN*)
      # While this session's desktop is not the input desktop (locked,
      # disconnected, a UAC prompt), GetCursorPos fails and GetForegroundWindow
      # returns 0. Printing those empty values would make every reading equal,
      # and the script would pass without having seen the host.
      local out
      # shellcheck disable=SC2016
      out=$(powershell.exe -NoProfile -Command '
Add-Type -Namespace W -Name U -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern System.IntPtr GetForegroundWindow();
[System.Runtime.InteropServices.DllImport("user32.dll", SetLastError = true)] public static extern bool GetCursorPos(out System.Drawing.Point p);
"@ -ReferencedAssemblies System.Drawing
$p = New-Object System.Drawing.Point
if (-not [W.U]::GetCursorPos([ref]$p)) {
  [Console]::Error.WriteLine("GetCursorPos failed (Win32 error " + [System.Runtime.InteropServices.Marshal]::GetLastWin32Error() + "): the desktop of this session is not the input desktop, as when it is locked, disconnected or showing a UAC prompt.")
  exit 1
}
$w = [W.U]::GetForegroundWindow()
if ($w -eq [System.IntPtr]::Zero) {
  [Console]::Error.WriteLine("no window has focus (GetForegroundWindow returned 0), as when the desktop is locked or focus is moving between windows.")
  exit 1
}
"{0}|{1},{2}" -f $w, $p.X, $p.Y') || return 1
      printf '%s\n' "${out//$'\r'/}" ;;
    *) echo "no probe for $(uname -s)" >&2; return 1 ;;
  esac
}

# The probe must work and be stable before we trust it.
a=$(probe) || inconclusive "host probe failed (see above); focus was not checked"
sleep 0.5
b=$(probe) || inconclusive "host probe failed on the second reading"
[ -n "$a" ] && [ "$a" = "$b" ] || inconclusive "host focus or pointer moved on its own before the test ($a -> $b); leave the machine alone and retry"
before=$a
echo "host before: $before"

mx=${before#*|}; mx=${mx%%,*}
# Guest points that differ from where the host pointer is, so a leaked event is visible.
p1x=40; [ "$mx" = "$p1x" ] && p1x=41
steps=(
  "screenshot $vm --file ${TMPDIR:-/tmp}/no-host-focus-$$.png"
  "input key $vm ctrl+c"
  "input type $vm x"
  "input move $vm $p1x 30"
  "input click $vm $((p1x + 100)) 60"
  "screenshot $vm --file ${TMPDIR:-/tmp}/no-host-focus-$$.png"
)
status=0
for s in "${steps[@]}"; do
  # shellcheck disable=SC2086
  if ! out=$("${br[@]}" $s 2>&1); then
    # A backend with no pointer move (UTM can only click at a point) says so; the
    # other steps still drive the guest, so the verdict stands.
    case "$s" in
      "input move "*) if printf '%s' "$out" | grep -qi 'not.supported'; then echo "skip: backroom $s (this backend cannot move the pointer without clicking)"; continue; fi ;;
    esac
    # A driver that cannot do this says so; that is not a focus failure, but it is no verdict either.
    echo "FAILED: backroom $s: $out" >&2
    status=2
    break
  fi
  echo "ok: backroom $s"
done
rm -f "${TMPDIR:-/tmp}/no-host-focus-$$.png"

sleep 0.5
after=$(probe) || inconclusive "host probe failed after the test"
echo "host after:  $after"
[ "$status" = 2 ] && inconclusive "a backroom command failed, so the guest was not fully driven"
if [ "$before" = "$after" ]; then
  echo "PASS: host focus and pointer unchanged"
  exit 0
fi
echo "FAIL: host focus or pointer changed: $before -> $after" >&2
exit 1
