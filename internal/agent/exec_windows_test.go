//go:build windows

package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestExecEndsWhileAProcessItLeftHoldsTheOutput needs a POSIX shell. This is
// its rule with a Windows shell and Windows pipes: a buffered exec ends while a
// process that its command started holds both outputs, with what the command
// wrote and its exit code.
func TestExecOnWindowsEndsWhileAProcessItLeftHoldsTheOutput(t *testing.T) {
	t.Parallel()
	c := serveOn(t)
	alive := filepath.Join(t.TempDir(), "alive")
	if err := os.WriteFile(alive, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// start /b gives the process cmd's own outputs. It lives until the test has
	// ended.
	r, err := c.Exec(ctx, []string{
		"cmd", "/c", "start", "/b", "powershell", "-NoProfile", "-Command", "while (Test-Path $env:ALIVE) { Start-Sleep -Milliseconds 200 }",
		"&", "echo", "started", "&", "exit", "3",
	}, map[string]string{"ALIVE": alive}, "", "")
	if err != nil || r.ExitCode != 3 || string(r.Stdout) != "started \r\n" || len(r.Stderr) != 0 {
		t.Fatalf("exit code %d, stdout %q, stderr %q, err = %v", r.ExitCode, r.Stdout, r.Stderr, err)
	}
}
