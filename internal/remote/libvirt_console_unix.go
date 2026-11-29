//go:build !windows

package remote

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/term"
)

const (
	consoleBannerEnd = "Escape character is ^]"
	// consoleEscape is virsh's escape key; it must never reach the console.
	consoleEscape = 0x1d
	// consoleMaxBuf bounds what is read while waiting for the banner.
	consoleMaxBuf = 4096
)

// libvirtDialConsole runs virsh console on a pty and returns once virsh has
// attached to the guest's console, which it announces with a banner. Bytes
// written earlier would be lost: virsh puts the terminal in raw mode only after
// it has connected, and discards what was typed before.
func libvirtDialConsole(ctx context.Context, l *Libvirt, args []string) (io.ReadWriteCloser, error) {
	cmd := l.consoleCmd(args)
	ptmx, err := pty.Start(cmd)
	if err != nil {
		return nil, fmt.Errorf("start virsh console: %w", err)
	}
	c := &consoleConn{ptmx: ptmx, cmd: cmd}
	if _, err := term.MakeRaw(int(ptmx.Fd())); err != nil { //nolint:gosec // fd fits in int
		_ = c.Close()
		return nil, fmt.Errorf("set console raw: %w", err)
	}
	if err := c.attach(ctx, l.attachWait); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// consoleConn is the byte channel to the guest serial port. It drops virsh's
// banner from the read side and virsh's escape key from the write side.
type consoleConn struct {
	ptmx    *os.File
	cmd     *exec.Cmd
	pending []byte // bytes read after the banner, not yet handed out
	once    sync.Once
}

// attach reads until virsh's banner ends, keeping whatever follows it. A virsh
// that exits first (no such domain, not running, refused) has its output in the
// error.
func (c *consoleConn) attach(ctx context.Context, wait time.Duration) error {
	done := make(chan error, 1)
	go func() {
		var seen []byte
		buf := make([]byte, 4096)
		for {
			n, err := c.ptmx.Read(buf)
			seen = append(seen, buf[:n]...)
			if i := bytes.Index(seen, []byte(consoleBannerEnd)); i >= 0 {
				if nl := bytes.IndexByte(seen[i:], '\n'); nl >= 0 {
					c.pending = append([]byte(nil), seen[i+nl+1:]...)
					done <- nil
					return
				}
			}
			if err != nil || len(seen) > consoleMaxBuf {
				done <- fmt.Errorf("virsh console did not attach: %s", consoleText(seen))
				return
			}
		}
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = c.Close() // ends the read above
		drain(done)
		return ctx.Err()
	case <-time.After(wait):
		_ = c.Close()
		drain(done)
		return fmt.Errorf("virsh console did not attach within %s", wait)
	}
}

func consoleText(b []byte) string {
	s := strings.TrimSpace(strings.ReplaceAll(string(b), "\r", ""))
	if s == "" {
		return "no output"
	}
	if len(s) > 500 {
		s = s[:500] + "..."
	}
	return s
}

func (c *consoleConn) Read(p []byte) (int, error) {
	if len(c.pending) > 0 {
		n := copy(p, c.pending)
		c.pending = c.pending[n:]
		return n, nil
	}
	return c.ptmx.Read(p)
}

func (c *consoleConn) Write(p []byte) (int, error) {
	clean := bytes.ReplaceAll(p, []byte{consoleEscape}, nil)
	if _, err := c.ptmx.Write(clean); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Close kills the virsh process group and closes the pty.
func (c *consoleConn) Close() error {
	c.once.Do(func() {
		if c.cmd.Process != nil {
			_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
			_ = c.cmd.Process.Kill()
		}
		_ = c.ptmx.Close()
		go func() { _ = c.cmd.Wait() }()
	})
	return nil
}

// drain waits for the attach goroutine to finish; its error no longer matters.
func drain(ch <-chan error) {
	err := <-ch
	_ = err
}
