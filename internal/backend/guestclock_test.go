package backend

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
)

// The drivers' tests talk to the real agent on the test host, which would run
// `date -s` for real (and change the clock of a CI machine that runs as root).
// Every test starts with a command that touches nothing; the ones that look at
// the real command put it back.
func init() {
	clockCommand = func(string, int64) []string { return []string{"true"} }
}

// clockWarnings collects what stepGuestClock warns about during the test.
func clockWarnings(t *testing.T) *[]string {
	t.Helper()
	var mu sync.Mutex
	var got []string
	old := guestClockWarn
	guestClockWarn = func(msg string) { mu.Lock(); got = append(got, msg); mu.Unlock() }
	t.Cleanup(func() { guestClockWarn = old })
	return &got
}

// realClockCommand makes the test use the command the drivers really send.
func realClockCommand(t *testing.T) {
	t.Helper()
	old := clockCommand
	clockCommand = guestClockCommand
	t.Cleanup(func() { clockCommand = old })
}

// failingClockCommand makes the real agent in a driver test answer the clock
// command with a non-zero exit.
func failingClockCommand(t *testing.T) {
	t.Helper()
	old := clockCommand
	clockCommand = func(string, int64) []string { return []string{"sh", "-c", "echo no permission >&2; exit 3"} }
	t.Cleanup(func() { clockCommand = old })
}

type fakeExecer struct {
	run  func(ctx context.Context, command []string) (agent.Response, error)
	cmds [][]string
}

func (f *fakeExecer) Exec(ctx context.Context, command []string, _ map[string]string, _, _ string) (agent.Response, error) {
	f.cmds = append(f.cmds, command)
	return f.run(ctx, command)
}

func fixedHostTime(t *testing.T, unix int64) {
	t.Helper()
	old := guestClockNow
	guestClockNow = func() time.Time { return time.Unix(unix, 0) }
	t.Cleanup(func() { guestClockNow = old })
}

func TestGuestClockCommand(t *testing.T) {
	if got := strings.Join(guestClockCommand("linux", 1700000000), " "); got != "date -s @1700000000" {
		t.Errorf("linux: %q", got)
	}
	win := guestClockCommand("windows", 1700000000)
	if len(win) == 0 || win[0] != "powershell.exe" || !strings.Contains(win[len(win)-1], "Set-Date") || !strings.Contains(win[len(win)-1], "FromUnixTimeSeconds(1700000000)") {
		t.Errorf("windows: %q", win)
	}
	if got := guestClockCommand("macos", 1); got != nil {
		t.Errorf("macos has no clock step, got %q", got)
	}
}

func TestStepGuestClockSetsTheHostTime(t *testing.T) {
	realClockCommand(t)
	fixedHostTime(t, 1700000123)
	warns := clockWarnings(t)
	f := &fakeExecer{run: func(context.Context, []string) (agent.Response, error) { return agent.Response{}, nil }}
	stepGuestClock(context.Background(), f, "vm1", "linux")
	if len(f.cmds) != 1 || strings.Join(f.cmds[0], " ") != "date -s @1700000123" {
		t.Errorf("commands = %v", f.cmds)
	}
	if len(*warns) != 0 {
		t.Errorf("unexpected warnings %v", *warns)
	}
	f.cmds = nil
	stepGuestClock(context.Background(), f, "vm1", "windows")
	if len(f.cmds) != 1 || !strings.Contains(f.cmds[0][len(f.cmds[0])-1], "FromUnixTimeSeconds(1700000123)") {
		t.Errorf("windows commands = %v", f.cmds)
	}
	f.cmds = nil
	stepGuestClock(context.Background(), f, "vm1", "macos")
	if len(f.cmds) != 0 || len(*warns) != 0 {
		t.Errorf("a macOS guest is left alone: %v %v", f.cmds, *warns)
	}
}

func TestStepGuestClockWarnsWhenTheAgentNeverAnswers(t *testing.T) {
	old := clockStepTimeout
	clockStepTimeout = 50 * time.Millisecond
	t.Cleanup(func() { clockStepTimeout = old })
	warns := clockWarnings(t)
	f := &fakeExecer{run: func(ctx context.Context, _ []string) (agent.Response, error) {
		<-ctx.Done()
		return agent.Response{}, ctx.Err()
	}}
	start := time.Now()
	stepGuestClock(context.Background(), f, "vm1", "linux")
	if time.Since(start) > 5*time.Second {
		t.Error("the step must give up after its timeout")
	}
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "vm1") || !strings.Contains((*warns)[0], "deadline exceeded") {
		t.Errorf("warnings = %v", *warns)
	}
}

func TestStepGuestClockWarnsWhenExecFails(t *testing.T) {
	warns := clockWarnings(t)
	f := &fakeExecer{run: func(context.Context, []string) (agent.Response, error) {
		return agent.Response{}, errors.New("guest exec: date: not found")
	}}
	stepGuestClock(context.Background(), f, "vm1", "linux")
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "date: not found") {
		t.Errorf("warnings = %v", *warns)
	}
	*warns = nil
	f.run = func(context.Context, []string) (agent.Response, error) {
		return agent.Response{ExitCode: 1, Stderr: []byte("date: cannot set date: Operation not permitted\n")}, nil
	}
	stepGuestClock(context.Background(), f, "vm1", "linux")
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "exit 1") || !strings.Contains((*warns)[0], "Operation not permitted") {
		t.Errorf("warnings = %v", *warns)
	}
}

func TestStepGuestClockReportsStdoutWhenStderrIsEmpty(t *testing.T) {
	warns := clockWarnings(t)
	f := &fakeExecer{run: func(context.Context, []string) (agent.Response, error) {
		return agent.Response{ExitCode: 2, Stdout: []byte("Set-Date : access denied\n")}, nil
	}}
	stepGuestClock(context.Background(), f, "vm1", "windows")
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "exit 2") || !strings.Contains((*warns)[0], "access denied") {
		t.Errorf("warnings = %v", *warns)
	}
}

func TestDefaultClockWarningGoesToStderr(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldErr := os.Stderr
	os.Stderr = w
	guestClockWarn("vm1: clock behind")
	os.Stderr = oldErr
	_ = w.Close()
	out, _ := io.ReadAll(r)
	if string(out) != "warning: vm1: clock behind\n" {
		t.Errorf("stderr = %q", out)
	}
}
