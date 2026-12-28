package agent

import (
	"bytes"
	"context"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// captureDebug turns the host trace on and returns what it has written so far.
func captureDebug(t *testing.T) func() string {
	t.Helper()
	t.Setenv(DebugEnv, "1")
	var buf bytes.Buffer
	debugMu.Lock()
	old := debugOut
	debugOut = &buf
	debugMu.Unlock()
	t.Cleanup(func() {
		debugMu.Lock()
		debugOut = old
		debugMu.Unlock()
	})
	return func() string {
		debugMu.Lock()
		defer debugMu.Unlock()
		return buf.String()
	}
}

func TestDebugEnabled(t *testing.T) {
	for value, want := range map[string]bool{"": false, "0": false, "false": false, "FALSE": false, "1": true, "true": true, "yes": true} {
		t.Setenv(DebugEnv, value)
		if got := DebugEnabled(); got != want {
			t.Errorf("%s=%q: DebugEnabled = %t, want %t", DebugEnv, value, got, want)
		}
	}
}

func TestDebugTracesAConnection(t *testing.T) {
	out := captureDebug(t)
	c := serveOn(t)
	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	text := out()
	for _, want := range []string{
		"backroom-debug: conn#",
		"dial ok",
		"op=ping",
		"write bytes=",
		"read want=",
		"close err=<nil>",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("debug output lacks %q:\n%s", want, text)
		}
	}
	// The reply is matched to the request by id.
	req := regexp.MustCompile(`request id=(\d+) op=ping`).FindStringSubmatch(text)
	if req == nil || !strings.Contains(text, "response id="+req[1]+" ") {
		t.Errorf("no response traced for the ping's id:\n%s", text)
	}
	// Every line has a timestamp to line it up with the agent's log.
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if !regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}\S* backroom-debug: `).MatchString(line) {
			t.Errorf("line without a timestamp: %q", line)
		}
	}
}

func TestDebugNeverTracesBodies(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	out := captureDebug(t)
	c := serveOn(t)
	if _, err := c.Exec(context.Background(), []string{"sh", "-c", "echo marker-out-4d8; exit 0", "marker-arg-1b3"}, map[string]string{"TOKEN": "marker-secret-6e0"}, "", ""); err != nil {
		t.Fatal(err)
	}
	// The streaming path carries stdin as Data frames too.
	var stdout bytes.Buffer
	sio := StreamIO{Stdin: strings.NewReader("marker-stdin-2a7"), Stdout: &stdout}
	if _, err := c.ExecStreamIO(context.Background(), []string{"cat"}, map[string]string{"TOKEN": "marker-secret-6e0"}, "", "", sio); err != nil {
		t.Fatal(err)
	}
	text := out()
	if !strings.Contains(text, "op=exec") || !strings.Contains(text, "op=exec-stream") {
		t.Errorf("the requests were not traced by op:\n%s", text)
	}
	for _, secret := range []string{"marker-secret-6e0", "marker-arg-1b3", "marker-out-4d8", "marker-stdin-2a7", "TOKEN"} {
		if strings.Contains(text, secret) {
			t.Errorf("debug output leaks %q:\n%s", secret, text)
		}
	}
}

// waitForNoAgent waits, on a synctest bubble's clock, for an agent whose socket
// does not exist.
func waitForNoAgent(t *testing.T) (err error) {
	t.Helper()
	dead := Client{Socket: filepath.Join(t.TempDir(), "none.sock")}
	synctest.Test(t, func(*testing.T) {
		err = dead.WaitReady(context.Background(), 300*time.Millisecond)
	})
	return err
}

func TestDebugIsQuietByDefault(t *testing.T) {
	var buf bytes.Buffer
	debugMu.Lock()
	old := debugOut
	debugOut = &buf
	debugMu.Unlock()
	defer func() {
		debugMu.Lock()
		debugOut = old
		debugMu.Unlock()
	}()
	t.Setenv(DebugEnv, "")
	c := serveOn(t)
	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = waitForNoAgent(t)
	debugMu.Lock()
	defer debugMu.Unlock()
	if buf.Len() != 0 {
		t.Errorf("debug output without %s:\n%s", DebugEnv, buf.String())
	}
}

func TestDebugTracesWaitReadyAttempts(t *testing.T) {
	out := captureDebug(t)
	if err := waitForNoAgent(t); err == nil {
		t.Fatal("WaitReady succeeded without an agent")
	}
	text := out()
	for _, want := range []string{"dial failed:", "wait-ready: attempt 1 failed:"} {
		if !strings.Contains(text, want) {
			t.Errorf("debug output lacks %q:\n%s", want, text)
		}
	}
}
