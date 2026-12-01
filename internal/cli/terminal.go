package cli

import (
	"context"
	"errors"
	"os"

	"golang.org/x/term"

	"github.com/andrew-codes/backroom/internal/backend"
)

// terminalFile returns w as a file that is a terminal, or nil.
func terminalFile(w any) *os.File {
	f, ok := w.(*os.File)
	if !ok || f == nil || !term.IsTerminal(int(f.Fd())) { //nolint:gosec // a file descriptor fits an int
		return nil
	}
	return f
}

// isDevNull reports whether f is the null device, which a script or a CI job
// often hands a command as its stdin: there is nothing to forward.
func isDevNull(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err == nil && os.SameFile(fi, null)
}

// terminalSize reports the size of the first of files that is a terminal.
func terminalSize(files ...*os.File) backend.TermSize {
	for _, f := range files {
		if f == nil {
			continue
		}
		if w, h, err := term.GetSize(int(f.Fd())); err == nil && w > 0 && h > 0 { //nolint:gosec // a file descriptor fits an int
			return backend.TermSize{Rows: uint16(min(h, 1<<16-1)), Cols: uint16(min(w, 1<<16-1))} //nolint:gosec // clamped
		}
	}
	return backend.TermSize{}
}

// checkTTYOutput rejects -t with --output json or toon; it needs only the flags, so
// callers run it before any backend work.
func checkTTYOutput(opts *options) error {
	if opts.tty && opts.structured() {
		return errors.New("--tty cannot be combined with --output " + opts.output)
	}
	return nil
}

// prepareInput connects the CLI's stdin and terminal to req, right before the
// command starts, and returns what undoes it.
//
// Without a terminal (-t), stdin is forwarded when it is a pipe or a file, or a
// terminal and -i was given; a terminal stdin without -i, the null device and
// no stdin at all forward nothing. With -t the command runs on a pseudo-terminal
// the size of the user's: when stdin is a terminal it goes into raw mode, so
// every key reaches the guest (Ctrl-C included), and window size changes follow.
func prepareInput(ctx context.Context, d Deps, opts *options, req *backend.ExecRequest) (restore func(), err error) {
	restore = func() {}
	in := terminalFile(d.In)
	if opts.tty {
		if err := checkTTYOutput(opts); err != nil {
			return restore, err
		}
		req.TTY = true
		out := terminalFile(d.Out)
		req.Size = terminalSize(out, in)
		if d.In != nil {
			req.Stdin = d.In
		}
		if in == nil {
			return restore, nil
		}
		fd := int(in.Fd()) //nolint:gosec // a file descriptor fits an int
		old, err := term.MakeRaw(fd)
		if err != nil {
			return restore, err
		}
		rctx, stop := context.WithCancel(ctx)
		req.Resize = watchResize(rctx, func() backend.TermSize { return terminalSize(out, in) })
		return func() {
			stop()
			_ = term.Restore(fd, old)
		}, nil
	}
	if d.In == nil {
		return restore, nil
	}
	if f, ok := d.In.(*os.File); ok && (isDevNull(f) || (in != nil && !opts.interactive)) {
		return restore, nil
	}
	req.Stdin = d.In
	return restore, nil
}
