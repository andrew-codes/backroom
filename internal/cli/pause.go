package cli

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/backend"
)

// newPauseCmd is "pause": freeze a running VM in memory.
func newPauseCmd(d Deps, opts *options) *cobra.Command {
	return newStateCmd(d, opts, stateVerb{
		use:   "pause [name]",
		short: "Pause a running VM, keeping its memory",
		long: "Pause a running VM: its CPUs stop and its memory stays, so `resume` continues exactly where it left off. " +
			"The name defaults to the one in the definition file. Pausing a paused VM does nothing. " +
			"A paused VM refuses exec, cp and up until it is resumed; down still removes it. " +
			"A driver or guest that cannot pause fails with the not_supported error.",
		do: backend.Backend.Pause,
	})
}

// newResumeCmd is "resume": continue a paused VM.
func newResumeCmd(d Deps, opts *options) *cobra.Command {
	return newStateCmd(d, opts, stateVerb{
		use:   "resume [name]",
		short: "Resume a paused VM",
		long: "Resume a paused VM where it left off. The name defaults to the one in the definition file. " +
			"Resuming a running VM does nothing.",
		do: backend.Backend.Resume,
	})
}

type stateVerb struct {
	use, short, long string
	do               func(backend.Backend, context.Context, string) error
}

// newStateCmd builds a verb that changes a VM's run state and prints the
// resulting status, like `status` does.
func newStateCmd(d Deps, opts *options, v stateVerb) *cobra.Command {
	return &cobra.Command{
		Use:   v.use,
		Short: v.short,
		Long:  v.long,
		Args:  cobra.MaximumNArgs(1),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			name, err := vmName(opts, args)
			if err != nil {
				return err
			}
			if err := v.do(b, ctx, name); err != nil {
				return err
			}
			st, err := b.Status(ctx, name)
			if err != nil {
				return err
			}
			return writeStatus(d, opts, st)
		}),
	}
}
