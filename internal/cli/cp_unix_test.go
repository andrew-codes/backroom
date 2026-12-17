//go:build !windows

package cli

import (
	"bytes"
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/image"
)

// copyFake's Copy runs until its context ends, as a driver's copy runs until
// the transfer is stopped, and notes that it saw the end.
type copyFake struct {
	*fakeBackend
	inCopy, stopped chan struct{}
}

func (f *copyFake) Copy(ctx context.Context, _ string, _ backend.CopyRequest) error {
	close(f.inCopy)
	<-ctx.Done()
	close(f.stopped)
	return ctx.Err()
}

// An interrupted cp must end the copy through its context, which is how the
// driver learns to tell the guest to drop the part it staged, and exit 130.
// Before, the interrupt killed backroom in the middle of the copy.
func TestCpInterruptStopsTheCopyAndExits130(t *testing.T) {
	oldSignals := signals
	signals = []os.Signal{syscall.SIGUSR1}
	t.Cleanup(func() { signals = oldSignals })
	f := &copyFake{fakeBackend: newFake(), inCopy: make(chan struct{}), stopped: make(chan struct{})}
	go func() {
		<-f.inCopy
		_ = syscall.Kill(os.Getpid(), syscall.SIGUSR1)
	}()
	store := image.Store{Root: t.TempDir()}
	var out, errb bytes.Buffer
	deps := Deps{
		Backend: func() (backend.Backend, error) { return f, nil },
		Images:  func() (image.Store, error) { return store, nil },
		Out:     &out,
		Err:     &errb,
	}
	codeCh := make(chan int, 1)
	go func() { codeCh <- run([]string{"cp", "./big.bin", "demo:/tmp/big.bin"}, deps) }()
	select {
	case code := <-codeCh:
		if code != exitInterrupted {
			t.Errorf("code = %d, want %d", code, exitInterrupted)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cp did not return after the interrupt")
	}
	select {
	case <-f.stopped:
	default:
		t.Error("cp returned before the copy saw the interrupt")
	}
	if out.Len() != 0 || !strings.Contains(errb.String(), "interrupted") {
		t.Errorf("stdout=%q stderr=%q", out.String(), errb.String())
	}
}
