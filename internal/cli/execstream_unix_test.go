//go:build !windows

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// interruptingFake writes some output, tells the test, then waits to be
// stopped the way a driver stops a guest command.
func interruptingFake(t *testing.T) (*streamFake, chan struct{}) {
	t.Helper()
	oldSignals := signals
	signals = []os.Signal{syscall.SIGUSR1}
	t.Cleanup(func() { signals = oldSignals })
	inExec := make(chan struct{})
	f := &streamFake{fakeBackend: newFake(), script: func(ctx context.Context, stdout, stderr io.Writer) (int, error) {
		_, _ = stdout.Write([]byte("partial out\n"))
		_, _ = stderr.Write([]byte("partial err\n"))
		close(inExec)
		<-ctx.Done()
		_, _ = stdout.Write([]byte("last words\n"))
		return 143, ctx.Err()
	}}
	return f, inExec
}

func interruptAfter(inExec chan struct{}) {
	go func() {
		<-inExec
		_ = syscall.Kill(os.Getpid(), syscall.SIGUSR1)
	}()
}

func TestExecInterruptKeepsOutputAndExits130(t *testing.T) {
	f, inExec := interruptingFake(t)
	interruptAfter(inExec)
	var out, errb bytes.Buffer
	codeCh := make(chan int, 1)
	go func() { codeCh <- run([]string{"exec", "demo", "--", "sleep", "99"}, f.deps(t, &out, &errb)) }()
	select {
	case code := <-codeCh:
		if code != exitInterrupted {
			t.Errorf("code = %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("exec did not return after the interrupt")
	}
	if out.String() != "partial out\nlast words\n" || !strings.HasPrefix(errb.String(), "partial err\n") || !strings.Contains(errb.String(), "interrupted") {
		t.Errorf("stdout=%q stderr=%q", out.String(), errb.String())
	}
}

func TestExecInterruptJSONKeepsOutput(t *testing.T) {
	f, inExec := interruptingFake(t)
	interruptAfter(inExec)
	var out, errb bytes.Buffer
	codeCh := make(chan int, 1)
	go func() {
		codeCh <- run([]string{"-o", "json", "exec", "demo", "--", "sleep", "99"}, f.deps(t, &out, &errb))
	}()
	select {
	case code := <-codeCh:
		if code != exitInterrupted {
			t.Errorf("code = %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("exec did not return after the interrupt")
	}
	var doc struct {
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || doc.Stdout != "partial out\nlast words\n" || doc.Stderr != "partial err\n" {
		t.Errorf("doc=%+v err=%v out=%q", doc, err, out.String())
	}
}
