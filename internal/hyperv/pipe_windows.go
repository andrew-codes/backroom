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

var cancelIoEx = syscall.NewLazyDLL("kernel32.dll").NewProc("CancelIoEx")

// DialPipe connects to the named pipe Hyper-V serves for a guest COM port. It
// retries while the pipe is missing (the VM is still starting) or busy, until
// ctx ends. With BACKROOM_DEBUG_AGENT set it traces each retry to stderr.
func DialPipe(ctx context.Context, path string) (io.ReadWriteCloser, error) {
	start := time.Now()
	for attempt := 1; ; attempt++ {
		f, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // pipe name built from a validated vm name
		if err == nil {
			agent.Debugf("pipe %s: opened after %d attempt(s) in %s", path, attempt, time.Since(start).Round(time.Millisecond))
			return &pipeConn{f: f, path: path}, nil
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

// pipeConn is a pipe handle opened synchronously. A blocked Read only ends
// when its I/O is cancelled, so Close cancels it first; plain os.File.Close
// would wait for the read to return.
type pipeConn struct {
	f    *os.File
	path string
}

func (p *pipeConn) Read(b []byte) (int, error)  { return p.f.Read(b) }
func (p *pipeConn) Write(b []byte) (int, error) { return p.f.Write(b) }

func (p *pipeConn) Close() error {
	r, _, err := cancelIoEx.Call(p.f.Fd(), 0) // NULL overlapped: cancel all pending I/O
	// ERROR_NOT_FOUND just means nothing was pending.
	agent.Debugf("pipe %s: close, CancelIoEx cancelled=%t (%v)", p.path, r != 0, err)
	return p.f.Close()
}
