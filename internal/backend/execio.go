package backend

import (
	"context"
	"io"

	"github.com/andrew-codes/backroom/internal/agent"
)

// pausedCheck is the agent.Client.Paused of VM id for a driver that can pause:
// a command in the guest must outlive a pause of any length.
func pausedCheck(status func(context.Context, string) (Status, error), id string) func(context.Context) bool {
	return func(ctx context.Context) bool {
		st, err := status(ctx, id)
		return err == nil && st.State == StatePaused
	}
}

// execStreamIO runs req through the guest agent c, with the request's stdin
// and terminal settings. Every driver with a guest agent streams this way.
func execStreamIO(ctx context.Context, c agent.Client, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	return c.ExecStreamIO(ctx, req.Command, req.Env, req.Dir, req.User, agent.StreamIO{
		Stdin: req.Stdin, Stdout: stdout, Stderr: stderr,
		TTY: req.TTY, Size: req.Size, Resize: req.Resize,
	})
}
