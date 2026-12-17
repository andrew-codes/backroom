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
// The pipe is opened for overlapped I/O, so a Read and a Write run at the same
// time. On a synchronous handle Windows holds the file object's lock for the
// whole of a ReadFile, so the read an exec always has pending would hold back
// every stdin, cancel and resize frame until the guest sent output, and a
// command waiting for its input would never see it end. The guest agent opens
// its end overlapped for the same reason (decision 0043). Close cancels a
// pending Read.
func DialPipe(ctx context.Context, path string) (io.ReadWriteCloser, error) {
	start := time.Now()
	for attempt := 1; ; attempt++ {
		f, err := os.OpenFile(path, os.O_RDWR|syscall.FILE_FLAG_OVERLAPPED, 0) //nolint:gosec // pipe name built from a validated vm name
		if err == nil {
			agent.Debugf("pipe %s: opened after %d attempt(s) in %s", path, attempt, time.Since(start).Round(time.Millisecond))
			return f, nil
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
