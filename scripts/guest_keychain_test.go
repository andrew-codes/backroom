//go:build !windows

package scripts

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const keptNone = "the image keeps no login keychain"

// guest is a stand-in macOS guest for scripts/vz/guest-keychain.sh: sysctl, dscl
// and sleep are fakes on PATH, the home folder and its files are real.
type guest struct {
	t        *testing.T
	bin      string
	keychain string
}

func newGuest(t *testing.T, virtual, appearsLate bool) guest {
	t.Helper()
	dir := t.TempDir()
	g := guest{t: t, bin: filepath.Join(dir, "bin"), keychain: filepath.Join(dir, "home", "Library", "Keychains", "login.keychain-db")}
	for _, d := range []string{g.bin, filepath.Dir(g.keychain)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	present := "0"
	if virtual {
		present = "1"
	}
	sleep := "exit 0"
	if appearsLate {
		sleep = fmt.Sprintf("printf late >'%s'", g.keychain)
	}
	for name, body := range map[string]string{
		"sysctl": "echo " + present,
		"dscl":   fmt.Sprintf("echo 'NFSHomeDirectory: %s'", filepath.Join(dir, "home")),
		"sleep":  sleep,
	} {
		if err := os.WriteFile(filepath.Join(g.bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

func (g guest) write(path, content string) {
	g.t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

// read returns the file's content, or "" when there is no file.
func (g guest) read(path string) string {
	g.t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		g.t.Fatal(err)
	}
	return string(b)
}

func (g guest) setup() (string, error) {
	cmd := exec.Command("sh", "vz/guest-keychain.sh")
	cmd.Env = []string{"PATH=" + g.bin + ":/usr/bin:/bin", "SUDO_USER=backroom"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Bug from review: a later --by-hand setup of the same image left the new login
// keychain in it while saying none was kept, so its VMs stopped at a prompt.
func TestGuestKeychainIsSetAsideOnEverySetup(t *testing.T) {
	g := newGuest(t, true, false)
	for _, made := range []string{"first setup", "second setup"} {
		g.write(g.keychain, made)
		out, err := g.setup()
		if err != nil || !strings.Contains(out, keptNone) {
			t.Fatalf("%s: err %v, output %q", made, err, out)
		}
		if left := g.read(g.keychain); left != "" {
			t.Fatalf("%s: the login keychain %q is still there", made, left)
		}
		if aside := g.read(g.keychain + ".from-image"); aside != made {
			t.Fatalf("%s: set aside %q", made, aside)
		}
	}
}

// Bounded check of the rule: a run that succeeds in a VM leaves no login
// keychain, and a run outside one changes nothing. It covers every start state:
// virtual or not, a copy already set aside or not, and a keychain that is there,
// appears while the script waits, or never appears.
func TestGuestKeychainEveryStartState(t *testing.T) {
	for _, virtual := range []bool{true, false} {
		for _, aside := range []bool{true, false} {
			for _, keychain := range []string{"there", "late", "never"} {
				t.Run(fmt.Sprintf("virtual=%v,aside=%v,keychain=%s", virtual, aside, keychain), func(t *testing.T) {
					g := newGuest(t, virtual, keychain == "late")
					if aside {
						g.write(g.keychain+".from-image", "old")
					}
					if keychain == "there" {
						g.write(g.keychain, "now")
					}
					out, err := g.setup()

					if !virtual {
						want := map[bool]string{true: "now"}[keychain == "there"]
						if err != nil || strings.Contains(out, keptNone) || g.read(g.keychain) != want {
							t.Fatalf("outside a VM: err %v, output %q, keychain %q", err, out, g.read(g.keychain))
						}
						return
					}
					if keychain == "never" && !aside {
						if err == nil || strings.Contains(out, keptNone) {
							t.Fatalf("no keychain ever: err %v, output %q", err, out)
						}
						return
					}
					if err != nil || !strings.Contains(out, keptNone) || g.read(g.keychain) != "" {
						t.Fatalf("err %v, output %q, keychain left %q", err, out, g.read(g.keychain))
					}
				})
			}
		}
	}
}
