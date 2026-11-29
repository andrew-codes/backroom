//go:build !windows

package agent

import (
	"io"
	"os/exec"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// ttySupported reports whether this agent can run a command on a
// pseudo-terminal.
const ttySupported = true

// ptyDrain is how long the output of a finished terminal command is read for
// after the command exited. A background process that kept the terminal open
// cannot hold the final frame back longer.
const ptyDrain = 2 * time.Second

const (
	defaultRows = 24
	defaultCols = 80
	// endOfFile is the terminal's end-of-input character (Ctrl-D).
	endOfFile = 4
)

// runOnTerminal runs cmd on a new pseudo-terminal, copies its output to out and
// feeds the stream's stdin to it. It returns the exit code and error text of
// the final frame.
func runOnTerminal(cmd *exec.Cmd, st *execStream, req Request, out io.Writer, ack func(int)) (int, string) {
	// The terminal makes the command a session leader, so its process group
	// is its own without Setpgid (which would conflict with Setsid).
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// Hang up the way a closing terminal would, then ask politely: a
		// shell ignores SIGTERM but not SIGHUP.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = killGrace
	rows, cols := req.Rows, req.Cols
	if rows == 0 || cols == 0 {
		rows, cols = defaultRows, defaultCols
	}
	preparePTY()
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: rows, Cols: cols})
	if err != nil {
		return 127, err.Error()
	}
	defer func() { _ = ptmx.Close() }()
	st.setResize(func(r, c uint16) { _ = pty.Setsize(ptmx, &pty.Winsize{Rows: r, Cols: c}) })
	if st.stdin != nil {
		defer st.stdin.close()
		go st.stdin.run(ptmx, func() { _, _ = ptmx.Write([]byte{endOfFile}) }, ack)
	}
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(out, ptmx) // ends with EIO once every holder of the terminal is gone
	}()
	code, msg := exitStatus(cmd, cmd.Wait())
	select {
	case <-copied:
	case <-time.After(ptyDrain):
		_ = ptmx.Close()
		<-copied
	}
	return code, msg
}
