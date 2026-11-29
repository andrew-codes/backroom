package backend

import (
	"context"
	"io"

	"github.com/andrew-codes/backroom/internal/agent"
)

// execStreamIO runs req through the guest agent c, with the request's stdin
// and terminal settings. Every driver with a guest agent streams this way.
func execStreamIO(ctx context.Context, c agent.Client, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	return c.ExecStreamIO(ctx, req.Command, req.Env, req.Dir, req.User, agent.StreamIO{
		Stdin: req.Stdin, Stdout: stdout, Stderr: stderr,
		TTY: req.TTY, Size: req.Size, Resize: req.Resize,
	})
}
