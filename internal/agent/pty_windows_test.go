//go:build windows

package agent

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

// These tests run a real ConPTY. They only build for Windows; run them in a
// Windows 10 1809 or later guest (see agent-docs/decisions/0023-windows-conpty.md).

func TestConPTYAdvertisedAndRunsACommand(t *testing.T) {
	found := false
	for _, f := range features() {
		found = found || f == FeatureTTY
	}
	if !found {
		t.Fatalf("features = %v, want tty", features())
	}
	c := serveOn(t)
	var out syncBuf
	code, err := c.ExecStreamIO(context.Background(), []string{"cmd.exe", "/c", "echo conpty-works & exit 3"}, nil, "", "",
		StreamIO{TTY: true, Size: Size{Rows: 30, Cols: 100}, Stdout: &out})
	if err != nil || code != 3 {
		t.Fatalf("code=%d err=%v out=%q", code, err, out.String())
	}
	if !strings.Contains(out.String(), "conpty-works") {
		t.Errorf("out = %q", out.String())
	}
}

func TestConPTYInteractiveInputAndResize(t *testing.T) {
	c := serveOn(t)
	resize := make(chan Size, 1)
	pr, pw := io.Pipe()
	var out syncBuf
	done := make(chan error, 1)
	go func() {
		_, err := c.ExecStreamIO(context.Background(), []string{"cmd.exe"}, nil, "", "",
			StreamIO{TTY: true, Size: Size{Rows: 24, Cols: 80}, Resize: resize, Stdin: pr, Stdout: &out})
		done <- err
	}()
	_, _ = pw.Write([]byte("echo first-line\r"))
	waitFor(t, func() bool { return strings.Contains(out.String(), "first-line") }, "echo of the first command")
	resize <- Size{Rows: 40, Cols: 120}
	_, _ = pw.Write([]byte("mode con\r"))
	waitFor(t, func() bool { return strings.Contains(out.String(), "120") }, "console reports the new width")
	_, _ = pw.Write([]byte("exit\r"))
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("cmd.exe did not exit")
	}
}

func TestConPTYCancelStopsTheCommand(t *testing.T) {
	c := serveOn(t)
	ctx, cancel := context.WithCancel(context.Background())
	var out syncBuf
	done := make(chan error, 1)
	go func() {
		_, err := c.ExecStreamIO(ctx, []string{"cmd.exe", "/c", "ping -n 60 127.0.0.1"}, nil, "", "",
			StreamIO{TTY: true, Stdout: &out})
		done <- err
	}()
	waitFor(t, func() bool { return strings.Contains(out.String(), "Pinging") }, "ping output")
	cancel()
	select {
	case err := <-done:
		_ = err // cancelling reports the context's error; only the stop matters here
	case <-time.After(20 * time.Second):
		t.Fatal("cancel did not stop the command")
	}
}

func TestConPTYMissingProgram(t *testing.T) {
	c := serveOn(t)
	code, err := c.ExecStreamIO(context.Background(), []string{`C:\no\such\program.exe`}, nil, "", "", StreamIO{TTY: true})
	if err == nil || code != 127 {
		t.Errorf("code=%d err=%v", code, err)
	}
}
