//go:build !windows

package scripts

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	keptKeychain = "the image keeps backroom's login keychain"
	never        = -1
)

// login is when a first login gets somewhere, counted in the script's sleeps:
// 0 is before it starts, never is not at all.
type login struct {
	created, written, finder int
}

// guest is a stand-in macOS guest for scripts/vz/guest-keychain.sh: sysctl, dscl,
// pgrep and sleep are fakes on PATH, the home folder and its files are real. The
// login moves on only while the script sleeps.
type guest struct {
	t                *testing.T
	dir, bin         string
	keychains, slept string
}

func newGuest(t *testing.T, virtual bool, l login) guest {
	t.Helper()
	dir := t.TempDir()
	g := guest{t: t, dir: dir, bin: filepath.Join(dir, "bin"), keychains: filepath.Join(dir, "home", "Library", "Keychains"), slept: filepath.Join(dir, "slept")}
	for _, d := range []string{g.bin, g.keychains} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	present := "0"
	if virtual {
		present = "1"
	}
	g.write(filepath.Join(g.bin, "sysctl"), "#!/bin/sh\necho "+present+"\n", 0o755)
	g.write(filepath.Join(g.bin, "dscl"), fmt.Sprintf("#!/bin/sh\necho 'NFSHomeDirectory: %s'\n", filepath.Join(dir, "home")), 0o755)
	finder := filepath.Join(dir, "finder")
	// Matches a process named exactly Finder of the account, whatever the order
	// of the options.
	g.write(filepath.Join(g.bin, "pgrep"), fmt.Sprintf(`#!/bin/sh
exact= user= name=
while [ $# -gt 0 ]; do
	case $1 in
	-x) exact=1 ;;
	-u) user=$2; shift ;;
	*) name=$1 ;;
	esac
	shift
done
[ "$exact.$user.$name" = 1.backroom.Finder ] && [ -e '%s' ]
`, finder), 0o755)
	g.write(filepath.Join(g.bin, "sleep"), fmt.Sprintf("#!/bin/sh\necho \"$1\" >>'%s'\nn=$(($(wc -l <'%s')))\n[ ! -f '%s/at.'$n ] || . '%s/at.'$n\n", g.slept, g.slept, dir, dir), 0o755)

	events := map[int]string{}
	at := func(when int, command string) {
		if when != never {
			events[when] += command + "\n"
		}
	}
	at(l.created, fmt.Sprintf(": >'%s'", g.keychain()))
	at(l.written, fmt.Sprintf("printf written >'%s'", g.keychain()))
	at(l.finder, fmt.Sprintf(": >'%s'", finder))
	for when, commands := range events {
		g.write(filepath.Join(dir, "at."+strconv.Itoa(when)), commands, 0o644)
	}
	if now := filepath.Join(dir, "at.0"); events[0] != "" {
		if out, err := exec.Command("sh", now).CombinedOutput(); err != nil {
			t.Fatalf("start state: %v: %s", err, out)
		}
	}
	return g
}

func (g guest) keychain() string { return filepath.Join(g.keychains, "login.keychain-db") }

func (g guest) write(path, content string, mode os.FileMode) {
	g.t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		g.t.Fatal(err)
	}
}

// files lists the keychain folder as name=content.
func (g guest) files() []string {
	g.t.Helper()
	entries, err := os.ReadDir(g.keychains)
	if err != nil {
		g.t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(g.keychains, e.Name()))
		if err != nil {
			g.t.Fatal(err)
		}
		files = append(files, e.Name()+"="+string(b))
	}
	return files
}

// sleeps returns how often the script has slept and for how many seconds in all.
func (g guest) sleeps() (times, seconds int) {
	g.t.Helper()
	b, err := os.ReadFile(g.slept)
	if err != nil && !os.IsNotExist(err) {
		g.t.Fatal(err)
	}
	for _, field := range strings.Fields(string(b)) {
		s, err := strconv.Atoi(field)
		if err != nil {
			g.t.Fatal(err)
		}
		times, seconds = times+1, seconds+s
	}
	return times, seconds
}

func (g guest) setup() (string, error) {
	cmd := exec.Command("sh", "vz/guest-keychain.sh")
	cmd.Env = []string{"PATH=" + g.bin + ":/usr/bin:/bin", "SUDO_USER=backroom"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Intent (the captain's choice for macOS images): setup waits until the first
// login has finished and login.keychain-db is not empty, then leaves it in the
// image, on every run; it does nothing outside a VM and fails after its time
// limit. An empty file left in the image stops its VMs at a prompt.
//
// Bounded check of that rule over every first login in which the keychain is
// created, written and Finder started at the start, after one or two sleeps, or
// never, with and without a copy an earlier setup set aside, in and outside a VM.
func TestGuestKeychainEveryFirstLogin(t *testing.T) {
	times := []int{0, 1, 2, never}
	var logins []login
	for _, created := range times {
		for _, written := range times {
			if written != never && (created == never || written < created) {
				continue
			}
			for _, finder := range times {
				logins = append(logins, login{created, written, finder})
			}
		}
	}
	for _, virtual := range []bool{true, false} {
		for _, aside := range []bool{true, false} {
			for _, l := range logins {
				t.Run(fmt.Sprintf("virtual=%v,aside=%v,%+v", virtual, aside, l), func(t *testing.T) {
					t.Parallel()
					g := newGuest(t, virtual, l)
					if aside {
						g.write(g.keychain()+".from-image", "old", 0o600)
					}
					// The folder as it is once the login has got as far as `until`.
					folder := func(until int) []string {
						var want []string
						switch {
						case l.written != never && l.written <= until:
							want = append(want, "login.keychain-db=written")
						case l.created != never && l.created <= until:
							want = append(want, "login.keychain-db=")
						}
						if aside {
							want = append(want, "login.keychain-db.from-image=old")
						}
						return want
					}
					check := func(run string, out string, err error, ok bool, sleeps, until int) {
						got, seconds := g.sleeps()
						if (err == nil) != ok || strings.Contains(out, keptKeychain) != (ok && virtual) {
							t.Fatalf("%s: err %v, output %q", run, err, out)
						}
						if !slices.Equal(g.files(), folder(until)) {
							t.Fatalf("%s: keychain folder %q, want %q", run, g.files(), folder(until))
						}
						if sleeps >= 0 && got != sleeps {
							t.Fatalf("%s: slept %d times, want %d", run, got, sleeps)
						}
						// Three minutes, less the sleep the last try does not need.
						if !ok && (seconds < 170 || seconds > 180) {
							t.Fatalf("%s: gave up after %d seconds", run, seconds)
						}
					}

					out, err := g.setup()
					switch {
					case !virtual:
						check("outside a VM", out, err, true, 0, 0)
					case l.written == never || l.finder == never:
						check("unfinished login", out, err, false, -1, 2)
					default:
						done := max(l.written, l.finder)
						check("first setup", out, err, true, done, done)
						out, err = g.setup()
						check("second setup", out, err, true, done, done)
					}
				})
			}
		}
	}
}
