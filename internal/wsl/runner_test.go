//go:build !windows

package wsl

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

// fakeExe writes a shell script that stands in for wsl.exe.
func fakeExe(t *testing.T, body string) ExecRunner {
	t.Helper()
	p := filepath.Join(t.TempDir(), "wsl.exe")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { //nolint:gosec // a test script must be executable
		t.Fatal(err)
	}
	return ExecRunner{Exe: p}
}

func TestExecRunnerOutput(t *testing.T) {
	r := fakeExe(t, `echo "args: $*"; echo "utf8=$WSL_UTF8"; echo oops >&2`)
	out, err := r.Output(context.Background(), []string{"--list", "-q"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"args: --list -q", "utf8=1", "oops"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output %q lacks %q", out, want)
		}
	}
	r = fakeExe(t, `echo bad; exit 3`)
	out, err = r.Output(context.Background(), nil)
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Code != 3 || !strings.Contains(string(out), "bad") {
		t.Errorf("Output = %q, %v", out, err)
	}
}

func TestExecRunnerStream(t *testing.T) {
	r := fakeExe(t, `cat; echo "$EXTRA" >&2; exit 7`)
	var out, errb bytes.Buffer
	code, err := r.Stream(context.Background(), nil, map[string]string{"EXTRA": "val"}, strings.NewReader("hi"), &out, &errb)
	if err != nil || code != 7 {
		t.Fatalf("Stream = %d, %v", code, err)
	}
	if out.String() != "hi" || strings.TrimSpace(errb.String()) != "val" {
		t.Errorf("out %q err %q", out.String(), errb.String())
	}
}

func TestExecRunnerContextEnds(t *testing.T) {
	r := fakeExe(t, `exec sleep 30`)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := r.Stream(ctx, nil, nil, nil, nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Stream err = %v", err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel2()
	if _, err := r.Output(ctx2, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Output err = %v", err)
	}
}

func TestExecRunnerSpawn(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	r := fakeExe(t, `echo "$*" > `+marker)
	pid, err := r.Spawn(context.Background(), []string{"a", "b"})
	if err != nil || pid <= 0 {
		t.Fatalf("Spawn = %d, %v", pid, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(marker); strings.TrimSpace(string(b)) == "a b" { //nolint:gosec // test path
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("the spawned process did not run")
}

func TestExecRunnerMissingBinary(t *testing.T) {
	r := ExecRunner{Exe: filepath.Join(t.TempDir(), "nope")}
	ctx := context.Background()
	if _, err := r.Output(ctx, nil); err == nil {
		t.Error("Output ran a missing binary")
	}
	if _, err := r.Stream(ctx, nil, nil, nil, nil, nil); err == nil {
		t.Error("Stream ran a missing binary")
	}
	if _, err := r.Spawn(ctx, nil); err == nil {
		t.Error("Spawn ran a missing binary")
	}
	t.Setenv("PATH", t.TempDir())
	for name, call := range map[string]func() error{
		"Output": func() error { _, err := ExecRunner{}.Output(ctx, nil); return err },
		"Stream": func() error { _, err := ExecRunner{}.Stream(ctx, nil, nil, nil, nil, nil); return err },
		"Spawn":  func() error { _, err := ExecRunner{}.Spawn(ctx, nil); return err },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "wsl.exe not found") {
			t.Errorf("%s without wsl.exe: %v", name, err)
		}
	}
}
