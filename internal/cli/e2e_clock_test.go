//go:build linux || (windows && hyperv_integration)

package cli

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// checkLinuxClockAfterPause pauses a running Linux guest, resumes it after
// pause and checks that its clock is within clockSlack of the host's. A Linux
// guest on qemu whose clock nobody set was 20.8 seconds behind after a 20
// second pause (agent-docs/decisions/0071-a-linux-guest-clock-is-set-after-a-plain-pause.md).
func checkLinuxClockAfterPause(t *testing.T, run func(args ...string) (int, string, string), name string, pause time.Duration) {
	t.Helper()
	const clockSlack = 2 * time.Second
	if code, _, _ := run("pause", name); code != ExitOK {
		t.Fatal("pause failed")
	}
	time.Sleep(pause)
	if code, _, _ := run("resume", name); code != ExitOK {
		t.Fatal("resume failed")
	}
	before := time.Now()
	code, out, _ := run("exec", name, "--", "date", "+%s")
	after := time.Now()
	secs, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if code != ExitOK || err != nil {
		t.Fatalf("exec date: code=%d out=%q", code, out)
	}
	// date +%s drops the fraction, so the guest read a time in [secs, secs+1),
	// at a moment between before and after.
	if behind := before.Sub(time.Unix(secs+1, 0)); behind > clockSlack {
		t.Errorf("after a pause of %v the guest clock is at least %v behind the host's", pause, behind.Round(10*time.Millisecond))
	}
	if ahead := time.Unix(secs, 0).Sub(after); ahead > clockSlack {
		t.Errorf("after a pause of %v the guest clock is at least %v ahead of the host's", pause, ahead.Round(10*time.Millisecond))
	}
}
