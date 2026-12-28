//go:build !windows

package agent

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// leaveBehind starts a process in the background and waits until it runs, since
// a shell can miss a signal for a process it is only starting. $HELD is a named
// pipe that the shell opens and the process inherits, so it stays open until
// both have ended.
const leaveBehind = `
exec 3>"$HELD"
sh -c ': >"$HELD up"; exec sleep 300' &
until [ -e "$HELD up" ]; do sleep 0.01; done
`

// signalGroup has the ways in which a script signals its own process group, and
// the exit code of each. $SIG is the signal. The exit trap ignores it, as the
// docs tell a provision step to do, because shells differ in what a signal from
// their own exit trap does to them: the bash 3.2 of macOS lives on, dash and
// newer versions of bash end.
var signalGroup = map[string]struct {
	script string
	code   func(sig string) int
}{
	"by itself": {
		leaveBehind + `kill -$SIG 0; exit 7`,
		func(string) int { return 255 },
	},
	"in its exit trap": {
		leaveBehind + `trap 'trap "" $SIG 2>/dev/null; kill -$SIG 0' EXIT; exit 5`,
		func(sig string) int { return unlessKilled(sig, 5) },
	},
	"and handles the signal": {
		leaveBehind + `trap 'exit 4' $SIG 2>/dev/null; kill -$SIG 0; exit 7`,
		func(sig string) int { return unlessKilled(sig, 4) },
	},
}

// unlessKilled is the exit code of a script that handles or ignores sig and
// then exits with code. No script can do that with KILL.
func unlessKilled(sig string, code int) int {
	if sig == "KILL" {
		return 255
	}
	return code
}

// The ask: a provision step whose script runs kill 0 ends the processes
// of that step and no others, so the guest and its agent keep running (decision
// 0085). A provision step is a buffered exec. The rule holds for each kind of
// exec: the agent answers with the exit code of the command that signalled its
// group, and the commands that run beside it end by themselves.
func TestASignalToItsOwnGroupReachesOnlyTheCommand(t *testing.T) {
	t.Parallel()
	type run func(ctx context.Context, c Client, script string, env map[string]string) (int, error)
	kinds := map[string]run{
		"buffered": func(ctx context.Context, c Client, script string, env map[string]string) (int, error) {
			r, err := c.Exec(ctx, []string{"sh", "-c", script}, env, "", "")
			return r.ExitCode, err
		},
		"streaming": func(ctx context.Context, c Client, script string, env map[string]string) (int, error) {
			return c.ExecStream(ctx, []string{"sh", "-c", script}, env, "", "", io.Discard, io.Discard)
		},
		"terminal": func(ctx context.Context, c Client, script string, env map[string]string) (int, error) {
			return c.ExecStreamIO(ctx, []string{"sh", "-c", script}, env, "", "", StreamIO{TTY: true})
		},
	}
	for kind, signaller := range kinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			c, _ := startProcess(t, "TestAgentProcess")
			dir := t.TempDir()

			type end struct {
				kind string
				code int
				err  error
			}
			beside := make(chan end, len(kinds))
			alive := filepath.Join(dir, "alive")
			if err := os.WriteFile(alive, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			for other, run := range kinds {
				go func() {
					code, err := run(ctx, c, `: >"$STARTED"; while [ -e "$ALIVE" ]; do sleep 0.05; done; exit 3`,
						map[string]string{"ALIVE": alive, "STARTED": filepath.Join(dir, other)})
					beside <- end{other, code, err}
				}()
				waitFor(t, func() bool { _, err := os.Stat(filepath.Join(dir, other)); return err == nil }, "the "+other+" exec beside it to start")
			}

			for how, way := range signalGroup {
				for _, sig := range []string{"TERM", "HUP", "KILL"} {
					held := filepath.Join(dir, "held "+how+sig)
					if err := syscall.Mkfifo(held, 0o600); err != nil {
						t.Fatal(err)
					}
					// The read ends once no process holds the pipe open.
					ended := make(chan error, 1)
					go func() {
						_, err := os.ReadFile(held)
						ended <- err
					}()
					code, err := signaller(ctx, c, way.script, map[string]string{"SIG": sig, "HELD": held})
					if want := way.code(sig); err != nil || code != want {
						t.Fatalf("a script that sends %s to its group %s: exit code %d and error %v, want %d", sig, how, code, err, want)
					}
					select {
					case err := <-ended:
						if err != nil {
							t.Fatal(err)
						}
					case <-ctx.Done():
						t.Fatalf("a script that sends %s to its group %s left its background process running", sig, how)
					}
				}
			}

			if err := os.Remove(alive); err != nil {
				t.Fatal(err)
			}
			for range kinds {
				if e := <-beside; e.err != nil || e.code != 3 {
					t.Errorf("the %s exec beside it: exit code %d and error %v, want 3", e.kind, e.code, e.err)
				}
			}
		})
	}
}
