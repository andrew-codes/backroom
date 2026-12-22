package backend

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
)

// The drivers' tests talk to the real agent on the test host, which would run
// `date -s` for real (and change the clock of a CI machine that runs as root).
// Every test starts with a command that touches nothing; the ones that look at
// the real command put it back.
func init() {
	clockCommand = func(string, time.Time) []string { return []string{"true"} }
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
	clockCommand = func(string, time.Time) []string { return []string{"sh", "-c", "echo no permission >&2; exit 3"} }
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

func (f *fakeExecer) ExecStreamIO(ctx context.Context, command []string, _ map[string]string, _, _ string, sio agent.StreamIO) (int, error) {
	resp, err := f.Exec(ctx, command, nil, "", "")
	_, _ = sio.Stdout.Write(resp.Stdout)
	_, _ = sio.Stderr.Write(resp.Stderr)
	return resp.ExitCode, err
}

// restoredWindows is a guest just restored from saved state, whose PowerShell
// takes startup to get as far as asking for the time. Like the agent client, it
// reads the command's input from the start.
type restoredWindows struct {
	guestExecer
	startup time.Duration
	given   string
}

func (g *restoredWindows) ExecStreamIO(ctx context.Context, _ []string, _ map[string]string, _, _ string, sio agent.StreamIO) (int, error) {
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(sio.Stdin).ReadString('\n')
		line <- s
	}()
	select {
	case <-time.After(g.startup):
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	_, _ = sio.Stdout.Write([]byte("ready\r\n"))
	g.given = <-line
	return 0, nil
}

func fixedHostTime(t *testing.T, unix int64) {
	t.Helper()
	old := guestClockNow
	guestClockNow = func() time.Time { return time.Unix(unix, 0) }
	t.Cleanup(func() { guestClockNow = old })
}

// The Windows command is run by TestWindowsClockCommand, which needs PowerShell.
func TestGuestClockCommand(t *testing.T) {
	now := time.Unix(1700000000, 0)
	if got := strings.Join(guestClockCommand("linux", now), " "); got != "date -s @1700000000" {
		t.Errorf("linux: %q", got)
	}
	// date -s takes whole seconds, so the host's time is rounded to the nearest
	// one: truncated, a Linux guest on qemu was up to 0.95 seconds behind.
	for ms, want := range map[int64]string{400: "date -s @1700000000", 600: "date -s @1700000001"} {
		if got := strings.Join(guestClockCommand("linux", now.Add(time.Duration(ms)*time.Millisecond)), " "); got != want {
			t.Errorf("linux at +%d ms: %q, want %q", ms, got, want)
		}
	}
	if got := guestClockCommand("macos", now); got != nil {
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
	stepGuestClock(context.Background(), f, "vm1", "macos")
	if len(f.cmds) != 0 || len(*warns) != 0 {
		t.Errorf("a macOS guest is left alone: %v %v", f.cmds, *warns)
	}
}

// PowerShell took 7 to 10 seconds to start in a restored Windows 11 guest, and
// the clock was behind by that much when the time was read before it started.
func TestStepGuestClockGivesWindowsTheTimeWhenItAsks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		warns := clockWarnings(t)
		g := &restoredWindows{startup: 9 * time.Second}
		stepGuestClock(context.Background(), g, "vm1", "windows")
		// A synctest bubble starts at 2000-01-01T00:00:00Z, unix 946684800.
		if g.given != "946684809000\n" {
			t.Errorf("the guest was given %q, want the host's time 9 seconds in", g.given)
		}
		if len(*warns) != 0 {
			t.Errorf("unexpected warnings %v", *warns)
		}
	})
}

// synctest fails the test if the goroutine reading the time is left behind.
func TestStepGuestClockGivesUpOnAWindowsGuestThatNeverAsks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		warns := clockWarnings(t)
		stepGuestClock(context.Background(), &restoredWindows{startup: time.Hour}, "vm1", "windows")
		if len(*warns) != 1 || !strings.Contains((*warns)[0], "deadline exceeded") {
			t.Errorf("warnings = %v", *warns)
		}
	})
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
		return agent.Response{ExitCode: 2, Stdout: []byte("ready\r\nSet-Date : access denied\r\n")}, nil
	}}
	stepGuestClock(context.Background(), f, "vm1", "windows")
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "(exit 2: Set-Date : access denied)") {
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
