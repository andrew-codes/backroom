package cli

import (
	"bytes"
	"context"
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
)

// interruptGrace is how long to wait, after an interrupt, for the driver to
// stop the guest command and hand back the output it produced. A driver that
// does not honour cancellation is abandoned after it.
var interruptGrace = 8 * time.Second

// execGuest runs req in the guest name and reports it the way `exec` and `run`
// both do. In text mode the guest's stdout and stderr are copied to d.Out and
// d.Err as they arrive. In JSON mode they are collected and written as one
// document (plus extra keys) when the command ends, or when it is interrupted,
// so output produced before an interrupt is not lost.
//
// It returns the guest's exit code and an error. After an interrupt the error
// is the context's; the caller decides what that means.
func execGuest(ctx context.Context, d Deps, opts *options, b backend.Backend, name string, req backend.ExecRequest, extra map[string]any) (int, error) {
	restore, err := prepareInput(ctx, d, opts, &req)
	if err != nil {
		return 0, err
	}
	defer restore()
	stdout, stderr := d.Out, d.Err
	var outBuf, errBuf bytes.Buffer
	if opts.output == formatJSON {
		stdout, stderr = &outBuf, &errBuf
	}

	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, err := b.ExecStream(ctx, name, req, stdout, stderr)
		done <- result{code, err}
	}()
	var r result
	select {
	case r = <-done:
	case <-ctx.Done():
		select {
		case r = <-done:
		case <-time.After(interruptGrace):
			return 0, ctx.Err()
		}
	}

	if opts.output == formatJSON && (r.err == nil || ctx.Err() != nil) {
		doc := map[string]any{
			"exit_code": r.code,
			"stdout":    outBuf.String(),
			"stderr":    errBuf.String(),
		}
		for k, v := range extra {
			doc[k] = v
		}
		if err := writeJSON(d.Out, doc); err != nil {
			return r.code, err
		}
	}
	return r.code, r.err
}
