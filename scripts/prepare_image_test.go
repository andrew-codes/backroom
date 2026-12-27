//go:build darwin

package scripts

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Intent (approved plan for macOS images): a successful setup leaves a finished
// login keychain. So the image is ready only when this setup's guest-install.sh
// got to its end, whatever an earlier one installed, and a setup that did not
// leaves the earlier agent in place.
//
// The real prepare-image.sh --by-hand and guest-install.sh run against a folder
// that stands in for the guest's disk. The stand-in for the setup window does
// what the person would; guest-keychain.sh, which its own test owns, only passes
// or fails.
// The image record must read not ready for as long as the check VM is up, and
// still after the run is interrupted there, as with Ctrl-C. The check waits five
// minutes for an agent, on a clock that only the stand-ins move. A command the
// agent took and never returns is ended too, whichever one it is.
func TestPrepareImageByHandIsReadyOnlyAfterThisSetupFinished(t *testing.T) {
	const earlierDaemon = "earlier setup"
	for _, person := range []string{"passes", "check fails", "skips the installer", "window fails to open", "interrupted during the check", "passes, agent is slow", "passes, agent is silent", "passes, probe never returns", "passes, sw_vers never returns", "passes, receipt read never returns"} {
		for _, earlier := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s,earlier=%v", person, earlier), func(t *testing.T) {
				dir := t.TempDir()
				guest := filepath.Join(dir, "guest")
				daemon := filepath.Join(guest, "Library", "LaunchDaemons", "dev.backroom.agent.plist")
				image := filepath.Join(dir, "home", "vz", "images", "macos", "latest")
				write := func(path, content string) {
					t.Helper()
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				copyScript := func(name string, replace *strings.Replacer) {
					t.Helper()
					b, err := os.ReadFile(filepath.Join("vz", name))
					if err != nil {
						t.Fatal(err)
					}
					write(filepath.Join(dir, "repo", "scripts", "vz", name), replace.Replace(string(b)))
				}
				copyScript("prepare-image.sh", strings.NewReplacer())
				// The guest's system folders move under the stand-in disk.
				copyScript("guest-install.sh", strings.NewReplacer("/Library/", guest+"/Library/", "/usr/local/", guest+"/usr/local/"))
				write(filepath.Join(dir, "repo", "scripts", "vz", "guest-keychain.sh"),
					fmt.Sprintf("#!/bin/sh\nexit %d\n", map[bool]int{true: 1}[person == "check fails"]))

				write(filepath.Join(image, "disk.img"), "")
				write(filepath.Join(image, "image.json"), fmt.Sprintf(`{"agent_ready": %v}`, earlier))
				if err := os.MkdirAll(filepath.Dir(daemon), 0o755); err != nil {
					t.Fatal(err)
				}
				if earlier {
					write(daemon, earlierDaemon)
					write(filepath.Join(guest, "usr", "local", "libexec", "backroom-setup-attempt"), "earlier\n")
				}

				// Tools in the guest that need root or would change this Mac.
				for _, name := range []string{"launchctl", "chown", "pmset", "defaults"} {
					write(filepath.Join(dir, "guestbin", name), "#!/bin/sh\nexit 0\n")
				}
				write(filepath.Join(dir, "guestbin", "id"), "#!/bin/sh\necho 0\n")
				// Copies the last two arguments, leaving out the owner and mode.
				write(filepath.Join(dir, "guestbin", "install"), "#!/bin/sh\nshift $(($# - 2))\ncp \"$1\" \"$2\"\n")

				bin := filepath.Join(dir, "bin")
				write(filepath.Join(bin, "backroom-agent"), "agent")
				window := map[string]string{
					"skips the installer":  "exit 0",
					"window fails to open": "exit 1",
				}[person]
				interrupt := ""
				if person == "interrupted during the check" {
					// TERM runs the same trap as Ctrl-C, and unlike INT is never
					// inherited as ignored from a background test run.
					interrupt = "kill -TERM $PPID"
				}
				// Seconds the agent takes to answer, and seconds one try costs
				// before it fails: a silent agent holds each request a minute.
				answersAfter, tryCosts := 0, 0
				switch person {
				case "passes, agent is slow":
					answersAfter = 290
				case "passes, agent is silent":
					answersAfter, tryCosts = 100000, 60
				case "passes, probe never returns":
					answersAfter = 100000
				}
				// The command that never returns, as the check VM is asked for it.
				stuck := map[string]string{
					"passes, probe never returns":        "true",
					"passes, sw_vers never returns":      "sw_vers",
					"passes, receipt read never returns": "cat /usr/local/libexec/backroom-setup-attempt",
				}[person]
				tried := filepath.Join(dir, "tried")
				hang := ""
				if stuck != "" {
					hang = fmt.Sprintf("echo >>'%s'; exec /bin/sleep 600", tried)
					// The real limiter, with its limit cut to a few real seconds.
					write(filepath.Join(dir, "hostbin", "perl"), "#!/bin/sh\ncode=$2 limit=$3\nshift 3\n[ \"$limit\" -gt 5 ] && limit=5\nexec /usr/bin/perl -e \"$code\" \"$limit\" \"$@\"\n")
				}
				if person == "passes, probe never returns" {
					// The first try moves the clock close to the limit and the
					// later ones hang.
					hang = fmt.Sprintf("if [ -f '%[1]s' ]; then %[3]s; fi\n\techo >'%[1]s'; echo 295 >'%[2]s'; exit 1", tried, filepath.Join(dir, "clock"), hang)
				}
				clock := filepath.Join(dir, "clock")
				write(clock, "0\n")
				write(filepath.Join(dir, "hostbin", "date"), fmt.Sprintf("#!/bin/sh\ncat '%s'\n", clock))
				write(filepath.Join(dir, "hostbin", "sleep"), fmt.Sprintf("#!/bin/sh\necho $(($(cat '%[1]s') + $1)) >'%[1]s'\n", clock))
				if window == "" {
					window = fmt.Sprintf("PATH='%s':$PATH sh \"$share/guest-install.sh\"", filepath.Join(dir, "guestbin"))
				}
				write(filepath.Join(bin, "backroom-vzhost"), "#!/bin/sh\nwhile [ \"$1\" != --share ]; do shift; done\nshare=$2\n"+window+"\n")
				// The check VM boots the stand-in disk: its agent answers when a
				// daemon is installed.
				seen := filepath.Join(dir, "record-during-check")
				write(filepath.Join(bin, "backroom"), fmt.Sprintf(`#!/bin/sh
case "$*" in
down*) exit 0 ;;
esac
cat '%[3]s' >>'%[4]s'
echo >>'%[4]s'
case "$*" in
*' up') %[5]s
	;;
'exec prepare-check -- %[10]s') %[9]s ;;
esac
case "$*" in
*' up') ;;
'exec prepare-check -- true')
	now=$(cat '%[6]s')
	[ -f '%[1]s' ] && [ "$now" -ge %[7]d ] && exit 0
	echo $((now + %[8]d)) >'%[6]s'
	exit 1 ;;
'exec prepare-check -- cat '*) for path; do :; done; cat '%[2]s'"$path" ;;
*) exit 0 ;;
esac
`, daemon, guest, filepath.Join(image, "image.json"), seen, interrupt, clock, answersAfter, tryCosts, hang, stuck))

				// Far above what a case takes: it only stops a script that would
				// otherwise wait on the hung command.
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				cmd := exec.CommandContext(ctx, "sh", filepath.Join(dir, "repo", "scripts", "vz", "prepare-image.sh"), "--by-hand")
				cmd.WaitDelay = time.Second
				// Its own group, so that a command the script failed to end
				// does not outlive the test.
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				t.Cleanup(func() {
					if cmd.Process != nil {
						_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
					}
				})
				cmd.Env = []string{"PATH=" + filepath.Join(dir, "hostbin") + ":/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + dir, "BACKROOM_BIN_DIR=" + bin, "BACKROOM_HOME=" + filepath.Join(dir, "home")}
				cmd.Stdin = strings.NewReader("\n")
				out, err := cmd.CombinedOutput()

				ready := person == "passes" || person == "passes, agent is slow"
				if (err == nil) != ready {
					t.Fatalf("err %v, output %q", err, out)
				}
				record, err := os.ReadFile(filepath.Join(image, "image.json"))
				if err != nil {
					t.Fatal(err)
				}
				if want := fmt.Sprintf(`{"agent_ready": %v}`, ready); string(record) != want {
					t.Fatalf("image record %s, want %s; output %q", record, want, out)
				}
				during, err := os.ReadFile(seen)
				if err != nil {
					t.Fatalf("the check VM was never used: %v; output %q", err, out)
				}
				for _, at := range strings.Split(strings.TrimSpace(string(during)), "\n") {
					if at != `{"agent_ready": false}` {
						t.Fatalf("image record %s while the check VM was up", at)
					}
				}
				if person == "passes, agent is silent" {
					b, err := os.ReadFile(clock)
					if err != nil {
						t.Fatal(err)
					}
					// Five minutes, and no more than the try then in flight.
					waited, err := strconv.Atoi(strings.TrimSpace(string(b)))
					if err != nil || waited < 300 || waited > 365 {
						t.Fatalf("gave up on the silent agent after %d seconds: %v", waited, err)
					}
				}
				if stuck != "" {
					said := map[string]string{
						"passes, probe never returns":        "did not answer in time",
						"passes, sw_vers never returns":      "the check VM failed",
						"passes, receipt read never returns": "did not finish in this setup",
					}[person]
					if _, err := os.Stat(tried); ctx.Err() != nil || err != nil || !strings.Contains(string(out), said) {
						t.Fatalf("the hung command was not ended at its limit: %v, %v, output %q", ctx.Err(), err, out)
					}
				}
				installed, err := os.ReadFile(daemon)
				switch {
				case person == "interrupted during the check" || person == "passes, agent is silent" || stuck != "":
					// The installer had finished before the check failed.
				case ready && !strings.Contains(string(installed), "<string>dev.backroom.agent</string>"):
					t.Fatalf("no daemon installed: %v, %q", err, installed)
				case !ready && earlier && string(installed) != earlierDaemon:
					t.Fatalf("the earlier daemon is not kept: %v, %q", err, installed)
				case !ready && !earlier && !os.IsNotExist(err):
					t.Fatalf("a daemon was installed: %v, %q", err, installed)
				}
			})
		}
	}
}
