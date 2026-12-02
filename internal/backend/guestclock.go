package backend

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/image"
)

// A guest restored from saved state continues from the moment it was saved, so
// its clock is behind real time by however long it stayed saved. stepGuestClock
// sets it to the host's time through the guest agent. It is shared by the vz,
// qemu and hyperv drivers; see agent-docs/decisions/0038-pause-to-disk.md.

// clockStepTimeout bounds the one exec that sets the clock, so a guest that
// accepted the connection but never answers cannot hold up Start.
var clockStepTimeout = 20 * time.Second

// guestClockNow is the host time stepGuestClock sets; tests replace it.
var guestClockNow = time.Now

// guestClockWarn reports a clock that could not be stepped. The start goes on:
// a guest with a wrong clock is still a guest the caller can use.
var guestClockWarn = func(msg string) { fmt.Fprintln(os.Stderr, "warning: "+msg) }

// guestExecer is the part of the guest agent client the clock step needs.
type guestExecer interface {
	Exec(ctx context.Context, command []string, env map[string]string, dir, user string) (agent.Response, error)
}

// clockCommand builds the command that sets the clock; tests whose guest is the
// real agent on the test host replace it so nothing touches the host's clock.
var clockCommand = guestClockCommand

// guestClockCommand is the command that sets a guest's clock to unix seconds, or
// nil for a guest it does not know how to set (a macOS guest).
func guestClockCommand(guestOS string, unix int64) []string {
	n := strconv.FormatInt(unix, 10)
	switch guestOS {
	case image.OSLinux:
		return []string{"date", "-s", "@" + n}
	case image.OSWindows:
		return []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command",
			"Set-Date -Date ([DateTimeOffset]::FromUnixTimeSeconds(" + n + ").LocalDateTime) | Out-Null"}
	}
	return nil
}

// stepGuestClock sets the clock of the guest behind c to the host's, right after
// the guest agent answered following a restore. It never fails the start: any
// problem is passed to guestClockWarn.
func stepGuestClock(ctx context.Context, c guestExecer, vm, guestOS string) {
	cmd := clockCommand(guestOS, guestClockNow().Unix())
	if cmd == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, clockStepTimeout)
	defer cancel()
	resp, err := c.Exec(ctx, cmd, nil, "", "")
	switch {
	case err != nil:
		guestClockWarn(fmt.Sprintf("%s: could not set the guest clock after the restore, so it runs behind real time until the guest corrects it: %v", vm, err))
	case resp.ExitCode != 0:
		detail := strings.TrimSpace(string(resp.Stderr))
		if detail == "" {
			detail = strings.TrimSpace(string(resp.Stdout))
		}
		guestClockWarn(fmt.Sprintf("%s: setting the guest clock after the restore failed (exit %d: %s), so it runs behind real time until the guest corrects it", vm, resp.ExitCode, detail))
	}
}
