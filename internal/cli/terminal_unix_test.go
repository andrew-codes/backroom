//go:build !windows

package cli

import (
	"bytes"
	"context"
	"io"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"github.com/andrew-codes/backroom/internal/backend"
)

// rawMode reports whether the terminal behind fd has echo and line mode off.
func rawMode(t *testing.T, fd int) bool {
	t.Helper()
	tio, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		t.Fatal(err)
	}
	return tio.Lflag&(unix.ECHO|unix.ICANON) == 0
}

func TestExecTTYPutsTheTerminalInRawModeAndFollowsResizes(t *testing.T) {
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skip("no pty:", err)
	}
	defer func() { _ = ptmx.Close(); _ = tty.Close() }()
	if err := pty.Setsize(ptmx, &pty.Winsize{Rows: 33, Cols: 101}); err != nil {
		t.Fatal(err)
	}
	fd := int(tty.Fd()) //nolint:gosec // test
	if rawMode(t, fd) {
		t.Fatal("a fresh terminal is cooked")
	}

	f := newReqFake(t)
	var raw bool
	var sizes []backend.TermSize
	hooked := &hookFake{reqFake: f, during: func(req backend.ExecRequest) {
		raw = rawMode(t, fd)
		_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 50, Cols: 120})
		_ = syscall.Kill(syscall.Getpid(), syscall.SIGWINCH) // the test process has no controlling terminal to be told
		select {
		case sz := <-req.Resize:
			sizes = append(sizes, sz)
		case <-time.After(5 * time.Second):
		}
	}}
	var out, errb bytes.Buffer
	d := f.deps(t, &out, &errb, tty)
	d.Backend = func() (backend.Backend, error) { return hooked, nil }
	if code := run([]string{"exec", "-t", "demo", "--", "sh"}, d); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if !f.req.TTY || f.req.Size != (backend.TermSize{Rows: 33, Cols: 101}) {
		t.Errorf("req = %+v", f.req)
	}
	if !raw {
		t.Error("the terminal was not raw while the command ran")
	}
	if len(sizes) != 1 || sizes[0] != (backend.TermSize{Rows: 50, Cols: 120}) {
		t.Errorf("resize = %v", sizes)
	}
	if rawMode(t, fd) {
		t.Error("the terminal was not restored")
	}
	if !term.IsTerminal(fd) {
		t.Error("lost the terminal")
	}
}

func TestExecForwardsATerminalStdinOnlyWithI(t *testing.T) {
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skip("no pty:", err)
	}
	defer func() { _ = ptmx.Close(); _ = tty.Close() }()
	var out, errb bytes.Buffer

	f := newReqFake(t)
	if code := run([]string{"exec", "demo", "--", "true"}, f.deps(t, &out, &errb, tty)); code != 0 || f.req.Stdin != nil {
		t.Errorf("without -i: code=%d stdin=%v", code, f.req.Stdin)
	}

	f = newReqFake(t)
	go func() {
		_, _ = ptmx.Write([]byte("typed\x04\x04")) // Ctrl-D ends the line mode input
	}()
	if code := run([]string{"exec", "-i", "demo", "--", "cat"}, f.deps(t, &out, &errb, tty)); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if f.req.TTY || f.stdin != "typed" {
		t.Errorf("with -i: tty=%v stdin=%q", f.req.TTY, f.stdin)
	}
}

func TestWatchResizeIgnoresUnreadableSizes(t *testing.T) {
	ctx, cancel := contextWithCancel()
	defer cancel()
	var size atomic.Value
	size.Store(backend.TermSize{})
	ch := watchResize(ctx, func() backend.TermSize { return size.Load().(backend.TermSize) })
	_ = syscall.Kill(syscall.Getpid(), syscall.SIGWINCH)
	select {
	case sz := <-ch:
		t.Errorf("got %v for an unreadable size", sz)
	case <-time.After(300 * time.Millisecond):
	}
	want := backend.TermSize{Rows: 5, Cols: 6}
	size.Store(want)
	_ = syscall.Kill(syscall.Getpid(), syscall.SIGWINCH)
	select {
	case sz := <-ch:
		if sz != want {
			t.Errorf("size = %v", sz)
		}
	case <-time.After(5 * time.Second):
		t.Error("no resize")
	}
}

// hookFake runs a callback while ExecStream is in progress.
type hookFake struct {
	*reqFake
	during func(backend.ExecRequest)
}

func (h *hookFake) ExecStream(ctx context.Context, id string, req backend.ExecRequest, stdout, stderr io.Writer) (int, error) {
	h.during(req)
	return h.reqFake.ExecStream(ctx, id, req, stdout, stderr)
}

func contextWithCancel() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}
