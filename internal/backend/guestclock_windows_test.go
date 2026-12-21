package backend

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The command a restored Windows guest runs, in the real PowerShell. Set-Date is
// replaced by a function that prints what it was given, so the clock of the
// machine running the test stays as it is.
func TestWindowsClockCommand(t *testing.T) {
	for name, c := range map[string]struct{ stdin, want string }{
		"the time it is given":                     {"1700000009000\n", "1700000009000"},
		"no input, as from an agent without stdin": {"", "1700000000000"},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := guestClockCommand("windows", time.Unix(1700000000, 0))
			last := len(cmd) - 1
			cmd[last] = "function Set-Date($Date) { [Console]::Out.WriteLine(([DateTimeOffset]$Date).ToUnixTimeMilliseconds()) }; " + cmd[last]
			ps := exec.CommandContext(t.Context(), cmd[0], cmd[1:]...) //nolint:gosec // the driver's own command
			ps.Stdin = strings.NewReader(c.stdin)
			out, err := ps.CombinedOutput()
			if got := strings.Join(strings.Fields(string(out)), " "); err != nil || got != "ready "+c.want {
				t.Errorf("printed %q (err %v), want %q", got, err, "ready "+c.want)
			}
		})
	}
}
