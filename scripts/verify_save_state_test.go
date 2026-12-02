package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeBackroom stands in for the backroom binary with a guest that keeps its
// memory (a marker and a background process) across saves and resumes, the way
// a real saved VM does, and that only understands the commands of its OS: a
// Windows guest answers PowerShell and nothing else (no sh, cat or sync), a
// Linux guest answers sh, cat and sync. The state lives in $FAKE_DIR.
const fakeBackroom = `#!/bin/sh
d=$FAKE_DIR
while [ "$1" = --config ] || [ "$1" = -o ]; do shift 2; done
cmd=$1; shift
state() { cat "$d/state" 2>/dev/null; }
saved_err() { echo '{"error":{"code":"saved","message":"vm is saved to disk"}}' >&2; exit 1; }
case $cmd in
up)
	case " $* " in *" --fresh "*) rm -f "$d/marker"; ;; esac
	echo running > "$d/state"; echo "demo: running" ;;
down)
	case " $* " in
	*" --keep "*) [ "$(state)" = running ] && { echo saved > "$d/state"; touch -t 202001010000 "$d/savedat"; }; echo "demo: kept, $(state)" ;;
	*) rm -f "$d/state" "$d/marker" ;;
	esac ;;
pause) echo saved > "$d/state"; touch -t 202001010000 "$d/savedat"; echo "demo: saved" ;;
resume)
	[ "$(state)" = saved ] || { echo "demo: running"; exit 0; }
	if [ "$d/disk" -nt "$d/savedat" ]; then echo '{"error":{"code":"saved_stale","message":"disk changed"}}' >&2; exit 1; fi
	echo running > "$d/state"; echo "demo: running" ;;
status) printf '{\n  "state": "%s"\n}\n' "$(state)" ;;
ls) printf '{"vms":[{"name": "demo", "state": "%s"}]}\n' "$(state)" ;;
snapshot|branch) [ "$(state)" = saved ] && saved_err ;;
exec)
	[ "$(state)" = saved ] && saved_err
	shift # the VM name
	shift # --
	if [ "$FAKE_GUEST" = windows ]; then
		if [ "$1" = powershell ]; then
			script=$(eval "echo \${$#}")
			case $script in
			*Start-Process*) echo "$script" | sed "s/.*#\([^']*\)'.*/\1/" > "$d/marker" ;;
			*Win32_Process*) [ -f "$d/marker" ] && cat "$d/marker" ;;
			*LastBootUpTime*) echo 10 ;;
			*UtcNow*) date +%s ;;
			esac
			exit 0
		fi
		[ "$1" = cmd ] && exit 0
		exit 127 # a Windows guest has no sh, cat or sync
	fi
	case $1 in
	sync) ;;
	date) date +%s ;;
	cat) [ -f "$d/marker" ] && cat "$d/marker" ;;
	sh)
		case $3 in
		*"echo "*"> /tmp/bk-marker"*) echo "$3" | sed 's/^echo \([^ ]*\) >.*/\1/' > "$d/marker" ;;
		*kill*) [ -f "$d/marker" ] && echo alive ;;
		*uptime*) echo 10 ;;
		esac ;;
	cmd) exit 1 ;;
	esac ;;
esac
`

// TestVerifySaveStateScript runs scripts/verify-save-state.sh against a fake
// backroom whose guest keeps its memory over a save, a resume, a second save
// by `down --keep` and a second resume. Every step, the down --keep one
// included, must read the guest with the commands of the guest's own OS: the
// plain script once read the marker after `down --keep` with `cat` on a
// Windows guest, got nothing back and reported a lost marker that had never
// been lost.
func TestVerifySaveStateScript(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	for _, guest := range []string{"linux", "windows"} {
		t.Run(guest, func(t *testing.T) {
			dir := t.TempDir()
			fake := filepath.Join(dir, "backroom")
			if err := os.WriteFile(fake, []byte(fakeBackroom), 0o755); err != nil { //nolint:gosec // an executable test double
				t.Fatal(err)
			}
			cfg := filepath.Join(dir, "backroom.yaml")
			if err := os.WriteFile(cfg, []byte("name: demo\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			disk := filepath.Join(dir, "disk")
			if err := os.WriteFile(disk, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			old := time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC)
			if err := os.Chtimes(disk, old, old); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", "verify-save-state.sh", "-c", cfg, "-b", fake, "-g", guest, "-t", disk, "-s", "1")
			cmd.Env = append(os.Environ(), "FAKE_DIR="+dir, "FAKE_GUEST="+guest)
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "all checks passed") {
				t.Fatalf("script failed (%v):\n%s", err, out)
			}
			for _, want := range []string{
				"PASS the marker survived down --keep and resume",
				"PASS the background process survived down --keep",
				"PASS a branch of the kept VM is refused with code saved",
				"PASS the old memory is gone after --fresh",
			} {
				if !strings.Contains(string(out), want) {
					t.Errorf("no %q in:\n%s", want, out)
				}
			}
		})
	}
}
