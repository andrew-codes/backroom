//go:build !windows

package backend

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeFakeTool writes a shell script that stands in for the container tool.
func writeFakeTool(t *testing.T, body string) execContainerCLI {
	t.Helper()
	p := filepath.Join(t.TempDir(), "container")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil { //nolint:gosec // a test script
		t.Fatal(err)
	}
	return execContainerCLI{bin: p}
}

func TestExecContainerCLIRun(t *testing.T) {
	cli := writeFakeTool(t, `
case "$1" in
  ok) echo "out $2"; echo "err" >&2 ;;
  code) exit 7 ;;
  cat) cat ;;
  kill) kill -9 $$ ;;
esac
`)
	if err := cli.Available(); err != nil {
		t.Fatal(err)
	}
	var so, se bytes.Buffer
	code, err := cli.Run(context.Background(), []string{"ok", "x"}, containerIO{Stdout: &so, Stderr: &se})
	if err != nil || code != 0 || so.String() != "out x\n" || se.String() != "err\n" {
		t.Fatalf("ok: %d %v %q %q", code, err, so.String(), se.String())
	}
	if code, err = cli.Run(context.Background(), []string{"code"}, containerIO{}); err != nil || code != 7 {
		t.Fatalf("code: %d %v", code, err)
	}
	if code, err = cli.Run(context.Background(), []string{"kill"}, containerIO{}); err != nil || code != 137 {
		t.Fatalf("a killed tool must report 128+signal: %d %v", code, err)
	}
	so.Reset()
	if code, err = cli.Run(context.Background(), []string{"cat"}, containerIO{Stdin: strings.NewReader("piped"), Stdout: &so}); err != nil || code != 0 || so.String() != "piped" {
		t.Fatalf("stdin: %d %v %q", code, err, so.String())
	}
	out, err := containerRun(context.Background(), cli, "ok", "y")
	if err != nil || out != "out y\n" {
		t.Fatalf("containerRun: %q %v", out, err)
	}
	_, err = containerRun(context.Background(), cli, "code")
	var ce *containerError
	if !errors.As(err, &ce) || ce.Code != 7 {
		t.Fatalf("containerRun on exit 7: %v", err)
	}
}

func TestExecContainerCLIEnvOverride(t *testing.T) {
	tool := writeFakeTool(t, "echo via-env")
	t.Setenv(EnvContainer, tool.bin)
	out, err := containerRun(context.Background(), execContainerCLI{}, "x")
	if err != nil || out != "via-env\n" {
		t.Fatalf("%q %v", out, err)
	}
}

func TestExecContainerCLIMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	cli := execContainerCLI{}
	err := cli.Available()
	if err == nil || !strings.Contains(err.Error(), "github.com/apple/container/releases") {
		t.Fatalf("err = %v", err)
	}
	if _, err := cli.Run(context.Background(), []string{"ls"}, containerIO{}); err == nil {
		t.Fatal("run without the tool must fail")
	}
	if _, err := containerRun(context.Background(), cli, "ls"); err == nil {
		t.Fatal("containerRun without the tool must fail")
	}
	bad := execContainerCLI{bin: filepath.Join(t.TempDir(), "nope")}
	if _, err := bad.Run(context.Background(), []string{"x"}, containerIO{}); err == nil {
		t.Fatal("an unrunnable path must fail")
	}
}

func TestExecContainerCLICancel(t *testing.T) {
	cli := writeFakeTool(t, `echo started; exec sleep 30`)
	ctx, cancel := context.WithCancel(context.Background())
	var so bytes.Buffer
	done := make(chan error, 1)
	go func() {
		_, err := cli.Run(ctx, []string{"x"}, containerIO{Stdout: &so})
		done <- err
	}()
	time.Sleep(300 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("cancel did not stop the tool")
	}
}

func TestExecContainerCLITTY(t *testing.T) {
	cli := writeFakeTool(t, `
if [ -t 0 ] && [ -t 1 ]; then echo "tty $(stty size)"; else echo notty; fi
read line
echo "got $line"
exit 3
`)
	resize := make(chan TermSize, 1)
	resize <- TermSize{Rows: 40, Cols: 120}
	var so bytes.Buffer
	code, err := cli.Run(context.Background(), []string{"x"}, containerIO{
		TTY: true, Size: TermSize{Rows: 30, Cols: 100}, Resize: resize,
		Stdin: strings.NewReader("hello\n"), Stdout: &so,
	})
	if err != nil || code != 3 {
		t.Fatalf("code = %d, err = %v, out %q", code, err, so.String())
	}
	out := so.String()
	if !strings.Contains(out, "tty ") || !strings.Contains(out, "got hello") {
		t.Fatalf("output = %q", out)
	}
	// With no Stdout the output is discarded and nothing blocks.
	quiet := writeFakeTool(t, `echo ignored; exit 4`)
	if code, err = quiet.Run(context.Background(), []string{"x"}, containerIO{TTY: true}); err != nil || code != 4 {
		t.Fatalf("no stdout: %d %v", code, err)
	}
}
