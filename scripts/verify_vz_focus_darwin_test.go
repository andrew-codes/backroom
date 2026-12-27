package scripts

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeVZBackroom stands in for the backroom binary with guests that pass every
// step of the vz verify scripts, so only the host focus check decides a run.
const fakeVZBackroom = `#!/bin/sh
d=$FAKE_DIR/vms
mkdir -p "$d"
while :; do
	case $1 in
	-c) name=$(sed -n 's/^name: //p' "$2"); shift 2 ;;
	-o) shift 2 ;;
	*) break ;;
	esac
done
cmd=$1; shift
case $cmd in
up)
	if [ "$name" = vz-c ]; then echo "at most 2 macOS guests can run" >&2; exit 1; fi
	touch "$d/$name" ;;
down) rm -f "$d/$1" ;;
ls) ls "$d" ;;
status) echo '  "state": "running"' ;;
screenshot) cp "$FAKE_DIR/screen.png" "$3" ;;
exec)
	shift 2
	case $1 in
	uname) echo "Linux aarch64" ;;
	sw_vers) echo macOS ;;
	*) exec "$@" ;;
	esac ;;
esac
`

// refusingOsascript runs the real osascript. For the readings that $REFUSED
// lists by number, macOS refuses both ways to learn the front app: Apple events
// (what a missing Automation permission stops) and the launch services daemon.
const refusingOsascript = `#!/bin/sh
echo x >> "$FAKE_DIR/readings"
n=$(wc -l < "$FAKE_DIR/readings" | tr -d ' ')
case " $REFUSED " in
*" $n "*) exec sandbox-exec -p '(version 1)(allow default)(deny appleevent-send)(deny mach-lookup (global-name "com.apple.coreservices.launchservicesd"))' /usr/bin/osascript "$@" ;;
esac
exec /usr/bin/osascript "$@"
`

// TestVZVerifyScriptsFailOnRefusedFocusReading holds the vz verify scripts to
// decision 0018: a focus reading that macOS refuses is never a pass, whichever
// of the check's three readings it is. The scripts once turned a refused
// reading into the word "unknown", waited 2 minutes for each, found the two
// equal and printed PASS.
func TestVZVerifyScriptsFailOnRefusedFocusReading(t *testing.T) {
	const readings = 3
	for _, script := range []string{"verify-linux.sh", "verify-local.sh"} {
		for mask := 1; mask < 1<<readings; mask++ {
			var refused []string
			for n := range readings {
				if mask&(1<<n) != 0 {
					refused = append(refused, fmt.Sprint(n+1))
				}
			}
			t.Run(script+"/"+strings.Join(refused, "+"), func(t *testing.T) {
				t.Parallel()
				out, code := runVZVerify(t, script, refused)
				if code != 1 {
					t.Errorf("exit %d, want 1", code)
				}
				var failed []string
				for _, l := range strings.Split(out, "\n") {
					if strings.HasPrefix(l, "FAIL  ") {
						failed = append(failed, l)
					}
				}
				if len(failed) != 1 || !strings.HasPrefix(failed[0], "FAIL  host focus") {
					t.Errorf("want the host focus check as the only FAIL, got %q", failed)
				}
				// Someone who moves the mouse between the first two readings also
				// stops the check, before a refused third reading can be the reason.
				if !slices.Equal(refused, []string{"3"}) && !strings.Contains(out, "macOS did not say which app is in front") {
					t.Error("the output does not say why the check has no verdict")
				}
				if t.Failed() {
					t.Logf("output:\n%s", out)
				}
			})
		}
	}
}

func runVZVerify(t *testing.T, script string, refused []string) (string, int) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"backroom":        fakeVZBackroom,
		"backroom-vzhost": "#!/bin/sh\n",
		"osascript":       refusingOsascript,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeDesktopPicture(t, filepath.Join(dir, "screen.png"))

	// One refused reading took the old check 2 minutes.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	// verify-linux.sh imports this path instead of building an image;
	// verify-local.sh reads it as an image name.
	cmd := exec.CommandContext(ctx, "sh", filepath.Join("vz", script), "image")
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(),
		"PATH="+dir+":"+os.Getenv("PATH"),
		"BACKROOM_BIN_DIR="+dir,
		"FAKE_DIR="+dir,
		"REFUSED="+strings.Join(refused, " "),
		// Terminal's default locale. verify-local.sh once ran tr on picture bytes
		// in it, which tr rejects, so the desktop step never passed.
		"LC_ALL=en_US.UTF-8",
	)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("still running after a minute:\n%s", out)
	}
	if cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

// writeDesktopPicture writes a picture that verify-local.sh takes for a
// desktop: 1920 by 1080, with nearly no byte 0 or 255.
func writeDesktopPicture(t *testing.T, path string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	for y := range 1080 {
		for x := range 1920 {
			img.SetRGBA(x, y, color.RGBA{R: uint8(40 + x%180), G: uint8(40 + y%180), B: uint8(40 + (x+y)%180), A: 255})
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}
