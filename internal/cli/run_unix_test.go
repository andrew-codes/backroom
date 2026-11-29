//go:build !windows

package cli

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRunInterruptCleansUp(t *testing.T) {
	fixedSuffix(t)
	oldSignals := signals
	signals = []os.Signal{syscall.SIGUSR1}
	t.Cleanup(func() { signals = oldSignals })

	f := newRunFake()
	f.block = make(chan struct{}) // exec never finishes on its own
	f.exec.Stdout = []byte("partial\n")
	cfg := writeConfig(t, validYAML)
	d := f.deps(t)

	go func() {
		<-f.inExec
		_ = syscall.Kill(os.Getpid(), syscall.SIGUSR1)
	}()
	codeCh := make(chan int, 1)
	var errText, outText string
	go func() {
		var c int
		c, outText, errText = execWith(t, d, "-c", cfg, "run", "sleep", "1000")
		codeCh <- c
	}()
	select {
	case code := <-codeCh:
		if code != exitInterrupted || !strings.Contains(errText, "interrupted") {
			t.Fatalf("code=%d err=%q", code, errText)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return after the interrupt")
	}
	if outText != "partial\n" {
		t.Errorf("output produced before the interrupt was lost: %q", outText)
	}
	if len(f.deleted) != 1 || len(f.vms) != 0 {
		t.Fatalf("deleted=%v vms=%v", f.deleted, f.vms)
	}
}
