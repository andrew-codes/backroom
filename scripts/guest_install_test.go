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

// Intent (approved plan for macOS images): a successful setup leaves a finished
// login keychain. The host marks an image ready when its agent answers, so a
// setup whose keychain check fails must leave no daemon, not even one an earlier
// setup of the image installed.
func TestGuestInstallLeavesNoAgentWhenTheKeychainCheckFails(t *testing.T) {
	script, err := os.ReadFile("vz/guest-install.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, passes := range []bool{true, false} {
		for _, earlier := range []bool{true, false} {
			t.Run(fmt.Sprintf("passes=%v,earlier=%v", passes, earlier), func(t *testing.T) {
				dir := t.TempDir()
				write := func(path, content string) {
					t.Helper()
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				daemon := filepath.Join(dir, "Library", "LaunchDaemons", "dev.backroom.agent.plist")
				if err := os.MkdirAll(filepath.Dir(daemon), 0o755); err != nil {
					t.Fatal(err)
				}
				if earlier {
					write(daemon, "earlier setup")
				}

				// The script's system folders move under dir; launchctl, id and the
				// tools that need root or change the Mac are stand-ins.
				under := strings.NewReplacer("/Library/", dir+"/Library/", "/usr/local/", dir+"/usr/local/")
				write(filepath.Join(dir, "share", "guest-install.sh"), under.Replace(string(script)))
				exit := map[bool]int{true: 0, false: 1}[passes]
				write(filepath.Join(dir, "share", "guest-keychain.sh"), fmt.Sprintf("#!/bin/sh\nexit %d\n", exit))
				calls := filepath.Join(dir, "launchctl.log")
				for name, body := range map[string]string{
					"id":        "echo 0",
					"launchctl": fmt.Sprintf("echo \"$1\" >>'%s'", calls),
					"install":   "exit 0",
					"chown":     "exit 0",
					"pmset":     "exit 0",
					"defaults":  "exit 0",
				} {
					write(filepath.Join(dir, "bin", name), "#!/bin/sh\n"+body+"\n")
				}

				cmd := exec.Command("sh", filepath.Join(dir, "share", "guest-install.sh"))
				cmd.Env = []string{"PATH=" + filepath.Join(dir, "bin") + ":/usr/bin:/bin"}
				out, err := cmd.CombinedOutput()

				if (err == nil) != passes {
					t.Fatalf("err %v, output %q", err, out)
				}
				called, err := os.ReadFile(calls)
				if err != nil {
					t.Fatal(err)
				}
				want := "bootout\n"
				if passes {
					want += "bootstrap\n"
				}
				if string(called) != want {
					t.Fatalf("launchctl calls %q, want %q", called, want)
				}
				installed, err := os.ReadFile(daemon)
				switch {
				case passes && !strings.Contains(string(installed), "<string>dev.backroom.agent</string>"):
					t.Fatalf("no daemon installed: %v, %q", err, installed)
				case !passes && !os.IsNotExist(err):
					t.Fatalf("a daemon is left after a failed check: %v, %q", err, installed)
				}
			})
		}
	}
}
