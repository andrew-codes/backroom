//go:build !windows

package backend

import (
	"errors"
	"io"
	"os/exec"
	"syscall"

	"github.com/creack/pty"
)

// runContainerTTY runs cmd on a pseudo-terminal: the tool puts its own
// terminal in raw mode and forwards keystrokes and window size to the guest,
// so it needs a real one on its side.
func runContainerTTY(cmd *exec.Cmd, in containerIO) (int, error) {
	size := &pty.Winsize{Rows: max(in.Size.Rows, 24), Cols: max(in.Size.Cols, 80)}
	ptmx, err := pty.StartWithSize(cmd, size)
	if err != nil {
		return 0, err
	}
	defer func() { _ = ptmx.Close() }()
	done := make(chan struct{})
	defer close(done)
	if in.Resize != nil {
		go func() {
			for {
				select {
				case s, ok := <-in.Resize:
					if !ok {
						return
					}
					_ = pty.Setsize(ptmx, &pty.Winsize{Rows: s.Rows, Cols: s.Cols})
				case <-done:
					return
				}
			}
		}()
	}
	if in.Stdin != nil {
		go func() { _, _ = io.Copy(ptmx, in.Stdin) }()
	}
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		if in.Stdout != nil {
			_, _ = io.Copy(in.Stdout, ptmx)
		} else {
			_, _ = io.Copy(io.Discard, ptmx)
		}
	}()
	code, err := exitCodeOf(cmd.Wait())
	// The master reads EIO once the child side closes; wait for the copy so
	// the last output is not lost.
	<-copied
	if err != nil && errors.Is(err, syscall.EIO) {
		err = nil
	}
	return code, err
}
