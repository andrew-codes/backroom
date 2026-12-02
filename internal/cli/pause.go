package cli

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/backend"
)

// newPauseCmd is "pause": freeze a running VM in memory, or with --save write
// it to disk.
func newPauseCmd(d Deps, opts *options) *cobra.Command {
	var save bool
	cmd := newStateCmd(d, opts, stateVerb{
		use:   "pause [name]",
		short: "Pause a running VM, keeping its memory, or save it to disk",
		long: "Pause a running VM: its CPUs stop and its memory stays, so `resume` continues exactly where it left off. " +
			"The name defaults to the one in the definition file. Pausing a paused VM does nothing. " +
			"A paused VM refuses exec, cp and up until it is resumed; down still removes it. " +
			"A driver or guest that cannot pause fails with the not_supported error.\n\n" +
			"With --save the memory and device state are written to disk and the VM stops running, so the VM survives a host reboot or the process owning the guest dying. " +
			"Saved state does not survive a plain `down`, which deletes the VM, its disk and everything with it; `down --keep` stops a VM the same way and keeps it. " +
			"Its state is then `saved`; `resume` or `up` starts it again where it left off, " +
			"as long as its disk, firmware and machine settings are unchanged (a snapshot, restore or branch of a saved VM is refused, and `up --fresh` discards the saved state). " +
			"A driver that cannot save fails with the not_supported error.",
		do: func(b backend.Backend, ctx context.Context, name string) error {
			if save {
				return saveVM(ctx, b, name)
			}
			return b.Pause(ctx, name)
		},
	})
	cmd.Flags().BoolVar(&save, "save", false, "write the VM's memory to disk and stop it, so it survives a restart of the host or of its process")
	return cmd
}

// requireSaver fails with not_supported, prefixed with the command, when the
// driver that owns the VM cannot save it to disk. It touches nothing.
func requireSaver(ctx context.Context, b backend.Backend, name, cmd string) (backend.StateSaver, error) {
	if c, ok := b.(backend.StateSaveChecker); ok {
		if err := c.CanSaveState(ctx, name); err != nil {
			return nil, fmt.Errorf("%s: %w", cmd, err)
		}
	}
	s, ok := b.(backend.StateSaver)
	if !ok {
		return nil, fmt.Errorf("%s: the %s driver cannot save a VM to disk: %w", cmd, b.Name(), backend.ErrNotSupported)
	}
	return s, nil
}

// saveVM saves the VM's memory to disk when the driver can.
func saveVM(ctx context.Context, b backend.Backend, name string) error {
	s, err := requireSaver(ctx, b, name, "pause --save")
	if err != nil {
		return err
	}
	return s.SaveState(ctx, name)
}

// newResumeCmd is "resume": continue a paused VM.
func newResumeCmd(d Deps, opts *options) *cobra.Command {
	return newStateCmd(d, opts, stateVerb{
		use:   "resume [name]",
		short: "Resume a paused VM",
		long: "Resume a paused VM where it left off. The name defaults to the one in the definition file. " +
			"Resuming a running VM does nothing. A VM saved to disk with `pause --save` is started again from its saved state, which can take a few seconds; " +
			"state that no longer matches the VM is refused with the saved_stale error and nothing is started.",
		do: func(b backend.Backend, ctx context.Context, name string) error {
			if st, err := b.Status(ctx, name); err == nil && st.State == backend.StateSaved {
				return b.Start(ctx, name)
			}
			return b.Resume(ctx, name)
		},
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
