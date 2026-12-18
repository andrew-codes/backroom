package hyperv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
)

// errPipeBusy is ERROR_PIPE_BUSY: every instance of the pipe has a client.
const errPipeBusy syscall.Errno = 231

// DialPipe connects to the named pipe Hyper-V serves for a guest COM port. It
// retries while the pipe is missing (the VM is still starting) or busy, until
// ctx ends. With BACKROOM_DEBUG_AGENT set it traces each retry to stderr.
//
// The pipe is opened with agent.OpenSerial, the guest agent's own port: each
// Read and Write is its own overlapped operation, so they run at the same time.
// On a synchronous handle Windows holds the file object's lock for the whole of
// a ReadFile, so the read an exec always has pending would hold back every
// stdin, cancel and resize frame until the guest sent output, and a command
// waiting for its input would never see it end (decision 0043 is the guest
// side). An *os.File opened overlapped is no way around it: its Read and Write
// share an offset field without a lock, which the race detector reports.
//
// Close ends a pending Read at once, but lets go of the pipe only once the
// guest has stopped sending (see quietConn): on Hyper-V, leaving the pipe while
// the guest writes can stop COM1's guest to host direction until the VM
// restarts.
func DialPipe(ctx context.Context, path string) (io.ReadWriteCloser, error) {
	start := time.Now()
	for attempt := 1; ; attempt++ {
		p, err := agent.OpenSerial(path)
		if err == nil {
			agent.Debugf("pipe %s: opened after %d attempt(s) in %s", path, attempt, time.Since(start).Round(time.Millisecond))
			return newQuietConn(p, pipeQuiet, pipeQuietLimit), nil
		}
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errPipeBusy) {
			agent.Debugf("pipe %s: open failed for good: %v", path, err)
			return nil, fmt.Errorf("open %s: %w", path, err)
		}
		if attempt == 1 || attempt%50 == 0 { // every 5 seconds or so
			agent.Debugf("pipe %s: attempt %d: %v, retrying", path, attempt, err)
		}
		select {
		case <-ctx.Done():
			agent.Debugf("pipe %s: gave up after %d attempt(s): %v", path, attempt, err)
			return nil, fmt.Errorf("open %s: %w", path, err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}
