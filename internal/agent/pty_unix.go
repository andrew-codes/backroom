//go:build !windows

package agent

import (
	"context"
	"io"
	"os/exec"
	"syscall"

	"github.com/creack/pty"
)

// endOfFile is the terminal's end-of-input character (Ctrl-D).
const endOfFile = 4

// runOnTerminal runs cmd on a new pseudo-terminal, copies its output to out and
// feeds the stream's stdin to it. It returns the exit code and error text of
// the final frame.
func runOnTerminal(_ context.Context, cmd *exec.Cmd, st *execStream, req Request, out io.Writer, ack func(int)) (int, string) {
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
	// The copy ends with EIO once every holder of the terminal is gone.
	exited := make(chan struct{})
	copied := make(chan bool, 1)
	go func() {
		cut, _ := copyOutput(out, ptmx, func() { _ = ptmx.Close() }, exited)
		copied <- cut
	}()
	code, msg := exitStatus(cmd, cmd.Wait())
	close(exited)
	if <-copied && msg == "" {
		msg = outputCut
	}
	return code, msg
}
