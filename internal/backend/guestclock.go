package backend

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/image"
)

// A guest restored from saved state continues from the moment it was saved, so
// its clock is behind real time by however long it stayed saved. stepGuestClock
// sets it to the host's time through the guest agent. It is shared by the vz,
// qemu and hyperv drivers; see agent-docs/decisions/0038-pause-to-disk.md and
// 0066-windows-guest-asks-for-the-time.md.

// clockStepTimeout bounds the one exec that sets the clock, so a guest that
// accepted the connection but never answers cannot hold up Start. PowerShell
// alone took over 20 seconds to start in a Windows guest on a busy host.
var clockStepTimeout = time.Minute

// guestClockNow is the host time stepGuestClock sets; tests replace it.
var guestClockNow = time.Now

// guestClockWarn reports a clock that could not be stepped. The start goes on:
// a guest with a wrong clock is still a guest the caller can use.
var guestClockWarn = func(msg string) { fmt.Fprintln(os.Stderr, "warning: "+msg) }

// guestExecer is the part of the guest agent client the clock step needs.
type guestExecer interface {
	Exec(ctx context.Context, command []string, env map[string]string, dir, user string) (agent.Response, error)
	ExecStreamIO(ctx context.Context, command []string, env map[string]string, dir, user string, sio agent.StreamIO) (int, error)
}

// clockCommand builds the command that sets the clock; tests whose guest is the
// real agent on the test host replace it so nothing touches the host's clock.
var clockCommand = guestClockCommand

// clockAsk is what the Windows clock command prints when it is ready to set the
// clock; the host's time is then its next line of input.
const clockAsk = "ready"

// guestClockCommand is the command that sets a guest's clock to now, or nil for
// a guest it does not know how to set (a macOS guest).
//
// PowerShell takes seconds to start in a guest that was just restored, so a time
// on its command line is that old when Set-Date runs. The Windows command asks
// for the time instead, once it is running. The time on the command line is
// what it falls back to when no input comes, which is how a guest agent that
// predates stdin support runs it. Get-Date comes first because it loads the
// module Set-Date is in, which takes seconds as well.
func guestClockCommand(guestOS string, now time.Time) []string {
	switch guestOS {
	case image.OSLinux:
		// date -s takes whole seconds, also busybox's. Truncated, the guest was
		// 0.08 to 0.95 seconds behind after a resume; rounded, it is at most half
		// a second off.
		return []string{"date", "-s", "@" + strconv.FormatInt(now.Round(time.Second).Unix(), 10)}
	case image.OSWindows:
		return []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command",
			"Get-Date | Out-Null; [Console]::Out.WriteLine('" + clockAsk + "'); $t = [Console]::In.ReadLine(); if (-not $t) { $t = '" + strconv.FormatInt(now.UnixMilli(), 10) + "' }; " +
				"Set-Date -Date ([DateTimeOffset]::FromUnixTimeMilliseconds([long]$t).LocalDateTime) | Out-Null"}
	}
	return nil
}

// clockAnswer is the standard input and output of the clock command. The input
// is one line, the host's time in unix milliseconds, taken at the moment the
// command first prints something; it is empty if ended closes before that.
type clockAnswer struct {
	ended <-chan struct{}
	asked chan struct{}
	once  sync.Once
	out   bytes.Buffer
	line  io.Reader
}

func (a *clockAnswer) Write(p []byte) (int, error) {
	a.once.Do(func() { close(a.asked) })
	return a.out.Write(p)
}

func (a *clockAnswer) Read(p []byte) (int, error) {
	if a.line == nil {
		select {
		case <-a.asked:
			a.line = strings.NewReader(strconv.FormatInt(guestClockNow().UnixMilli(), 10) + "\n")
		case <-a.ended:
			return 0, io.EOF
		}
	}
	return a.line.Read(p)
}

// execAnsweringTime runs the Windows clock command and gives it the host's time
// when it asks.
func execAnsweringTime(ctx context.Context, c guestExecer, cmd []string) (agent.Response, error) {
	answer := &clockAnswer{ended: ctx.Done(), asked: make(chan struct{})}
	var stderr bytes.Buffer
	code, err := c.ExecStreamIO(ctx, cmd, nil, "", "", agent.StreamIO{Stdin: answer, Stdout: answer, Stderr: &stderr})
	stdout := bytes.TrimPrefix(answer.out.Bytes(), []byte(clockAsk))
	return agent.Response{ExitCode: code, Stdout: stdout, Stderr: stderr.Bytes()}, err
}

// stepGuestClock sets the clock of the guest behind c to the host's, right after
// the guest agent answered. It never fails the start or resume: any problem is
// passed to guestClockWarn.
func stepGuestClock(ctx context.Context, c guestExecer, vm, guestOS string) {
	cmd := clockCommand(guestOS, guestClockNow())
	if cmd == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, clockStepTimeout)
	defer cancel()
	var resp agent.Response
	var err error
	if guestOS == image.OSWindows {
		resp, err = execAnsweringTime(ctx, c, cmd)
	} else {
		resp, err = c.Exec(ctx, cmd, nil, "", "")
	}
	switch {
	case err != nil:
		guestClockWarn(fmt.Sprintf("%s: could not set the guest clock, so it runs behind real time until the guest corrects it: %v", vm, err))
	case resp.ExitCode != 0:
		detail := strings.TrimSpace(string(resp.Stderr))
		if detail == "" {
			detail = strings.TrimSpace(string(resp.Stdout))
		}
		guestClockWarn(fmt.Sprintf("%s: setting the guest clock failed (exit %d: %s), so it runs behind real time until the guest corrects it", vm, resp.ExitCode, detail))
	}
}

// pausedAgentWait is how long the agent of a guest that was only paused may take
// to answer before its clock is left alone. A command that was running when the
// guest was paused still holds an agent channel that serves one client at a
// time (qemu's serial or virtio-serial port), for as long as it runs.
var pausedAgentWait = 5 * time.Second

// stepPausedGuestClock is stepGuestClock for a guest that was paused in memory
// and runs again, on a driver whose guest clock stands still while paused.
func stepPausedGuestClock(ctx context.Context, c agent.Client, vm, guestOS string) {
	if clockCommand(guestOS, guestClockNow()) == nil {
		return
	}
	if err := c.WaitReady(ctx, pausedAgentWait); err != nil {
		guestClockWarn(fmt.Sprintf("%s: could not set the guest clock after the pause, so it runs behind real time until the guest corrects it (a command still running in the guest keeps the agent busy): %v", vm, err))
		return
	}
	stepGuestClock(ctx, c, vm, guestOS)
}
