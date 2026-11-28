package hyperv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"
)

// errPipeBusy is ERROR_PIPE_BUSY: every instance of the pipe has a client.
const errPipeBusy syscall.Errno = 231

var cancelIoEx = syscall.NewLazyDLL("kernel32.dll").NewProc("CancelIoEx")

// DialPipe connects to the named pipe Hyper-V serves for a guest COM port. It
// retries while the pipe is missing (the VM is still starting) or busy, until
// ctx ends.
func DialPipe(ctx context.Context, path string) (io.ReadWriteCloser, error) {
	for {
		f, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // pipe name built from a validated vm name
		if err == nil {
			return &pipeConn{f: f}, nil
		}
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errPipeBusy) {
			return nil, fmt.Errorf("open %s: %w", path, err)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("open %s: %w", path, err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// pipeConn is a pipe handle opened synchronously. A blocked Read only ends
// when its I/O is cancelled, so Close cancels it first; plain os.File.Close
// would wait for the read to return.
type pipeConn struct{ f *os.File }

func (p *pipeConn) Read(b []byte) (int, error)  { return p.f.Read(b) }
func (p *pipeConn) Write(b []byte) (int, error) { return p.f.Write(b) }

func (p *pipeConn) Close() error {
	_, _, _ = cancelIoEx.Call(p.f.Fd(), 0) // NULL overlapped: cancel all pending I/O
	return p.f.Close()
}
