package cli

import (
	"context"
	"errors"
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/backend"
)

// stopFirst stops the VM when --stop was given and it is running or saved to
// disk (stopping a saved VM discards its saved memory). Without the flag the VM
// is left alone and the driver refuses with ErrRunning or ErrSaved.
func stopFirst(ctx context.Context, b backend.Backend, name string, stop bool) error {
	if !stop {
		return nil
	}
	st, err := b.Status(ctx, name)
	if err != nil {
		return err
	}
	if st.State != backend.StateRunning && st.State != backend.StateSaved {
		return nil
	}
	return b.Stop(ctx, name)
}

// hintStop tells the user how to get past a running or saved VM.
func hintStop(err error) error {
	switch {
	case errors.Is(err, backend.ErrRunning):
		return fmt.Errorf("%w (pass --stop to stop it first; stopping powers the guest off without a clean shutdown)", err)
	case errors.Is(err, backend.ErrSaved):
		return fmt.Errorf("%w (pass --stop to discard the saved memory first; the VM then boots from its disk)", err)
	}
	return err
}

const stopFlagHelp = "stop the VM first if it is running, or discard its saved memory if it is saved to disk"

func newSnapshotCmd(d Deps, opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "snapshot",
		Short: "Create, list and delete disk snapshots of a VM",
		Long: "Snapshots record a VM's disk copy-on-write, so they are instant and cost space only as the guest writes. " +
			"They hold the disk only, never memory or running processes, so a restored VM boots fresh. " +
			"The VM must be stopped; pass --stop to stop a running one first.",
	}
	var stop bool
	create := &cobra.Command{
		Use:   "create <snapshot> [vm]",
		Short: "Snapshot a VM's disk",
		Long:  "Snapshot a VM's disk under a name. The VM defaults to the one in the definition file.",
		Args:  cobra.RangeArgs(1, 2),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			name, err := vmName(opts, args[1:])
			if err != nil {
				return err
			}
			if err := stopFirst(ctx, b, name, stop); err != nil {
				return err
			}
			snap, err := b.Snapshot(ctx, name, args[0])
			if err != nil {
				return hintStop(err)
			}
			if opts.structured() {
				return writeOut(d.Out, opts.output, map[string]any{"vm": name, "snapshot": snap})
			}
			_, err = fmt.Fprintf(d.Out, "%s: snapshot %s created\n", name, snap.Name)
			return err
		}),
	}
	create.Flags().BoolVar(&stop, "stop", false, stopFlagHelp)
	ls := &cobra.Command{
		Use:     "ls [vm]",
		Aliases: []string{"list"},
		Short:   "List a VM's snapshots",
		Args:    cobra.MaximumNArgs(1),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			name, err := vmName(opts, args)
			if err != nil {
				return err
			}
			snaps, err := b.Snapshots(ctx, name)
			if err != nil {
				return err
			}
			if opts.structured() {
				return writeOut(d.Out, opts.output, map[string]any{"vm": name, "snapshots": snaps})
			}
			tw := tabwriter.NewWriter(d.Out, 0, 0, 2, ' ', 0)
			_, _ = fmt.Fprintln(tw, "NAME\tCREATED")
			for _, s := range snaps {
				_, _ = fmt.Fprintf(tw, "%s\t%s\n", s.Name, s.Created.Local().Format(time.DateTime))
			}
			return tw.Flush()
		}),
	}
	rm := &cobra.Command{
		Use:     "rm <snapshot> [vm]",
		Aliases: []string{"delete"},
		Short:   "Delete a snapshot",
		Long:    "Delete a snapshot and free the disk space only it used. A VM or branch made from the same disk state is not affected. Works on a running VM.",
		Args:    cobra.RangeArgs(1, 2),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			name, err := vmName(opts, args[1:])
			if err != nil {
				return err
			}
			if err := b.DeleteSnapshot(ctx, name, args[0]); err != nil {
				return err
			}
			if opts.structured() {
				return writeOut(d.Out, opts.output, map[string]any{"vm": name, "snapshot": args[0], "deleted": true})
			}
			_, err = fmt.Fprintf(d.Out, "%s: snapshot %s deleted\n", name, args[0])
			return err
		}),
	}
	cmd.AddCommand(create, ls, rm)
	return cmd
}

func newRestoreCmd(d Deps, opts *options) *cobra.Command {
	var stop bool
	cmd := &cobra.Command{
		Use:   "restore <snapshot> [vm]",
		Short: "Return a VM's disk to a snapshot",
		Long: "Return a VM's disk to a snapshot and discard every write since. The snapshot is kept and can be restored again. " +
			"The VM must be stopped; pass --stop to stop a running one first. The VM is left stopped: start it with `backroom up`.",
		Args: cobra.RangeArgs(1, 2),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			name, err := vmName(opts, args[1:])
			if err != nil {
				return err
			}
			if err := stopFirst(ctx, b, name, stop); err != nil {
				return err
			}
			if err := b.Restore(ctx, name, args[0]); err != nil {
				return hintStop(err)
			}
			if opts.structured() {
				return writeOut(d.Out, opts.output, map[string]any{"vm": name, "snapshot": args[0], "restored": true})
			}
			_, err = fmt.Fprintf(d.Out, "%s: restored to snapshot %s\n", name, args[0])
			return err
		}),
	}
	cmd.Flags().BoolVar(&stop, "stop", false, stopFlagHelp)
	return cmd
}

func newBranchCmd(d Deps, opts *options) *cobra.Command {
	var stop bool
	cmd := &cobra.Command{
		Use:   "branch <new-vm> [source-vm]",
		Short: "Create a new VM from a copy-on-write copy of another",
		Long: "Create a new VM whose disk starts as a copy-on-write copy of the source's, so a prepared guest can fan out into several independent ones without copying. " +
			"The source defaults to the VM in the definition file and must be stopped; pass --stop to stop a running one first. " +
			"The branch is created stopped: start it with `backroom up <new-vm>`. Branches share guest identity (hostname, machine id, SSH host keys) with their source, so regenerate what must be unique.",
		Args: cobra.RangeArgs(1, 2),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			src, err := vmName(opts, args[1:])
			if err != nil {
				return err
			}
			if err := stopFirst(ctx, b, src, stop); err != nil {
				return err
			}
			vm, err := b.Clone(ctx, src, args[0])
			if err != nil {
				return keptNameHint(ctx, b, args[0], hintStop(err))
			}
			if opts.structured() {
				return writeOut(d.Out, opts.output, map[string]any{"vm": vm, "source": src})
			}
			_, err = fmt.Fprintf(d.Out, "%s: branched from %s\n", vm.Name, src)
			return err
		}),
	}
	cmd.Flags().BoolVar(&stop, "stop", false, stopFlagHelp)
	return cmd
}

// keptNameHint explains a name collision with a VM that `down --keep` (or
// `pause --save`) left saved: the name is taken until that VM is resumed or
// deleted, and a new VM never replaces it.
func keptNameHint(ctx context.Context, b backend.Backend, name string, err error) error {
	if !errors.Is(err, backend.ErrExists) {
		return err
	}
	if st, serr := b.Status(ctx, name); serr == nil && st.State == backend.StateSaved {
		return fmt.Errorf("%w; %q is a kept VM with saved state, `backroom resume %s` continues it and `backroom down %s` deletes it and its saved state", err, name, name, name)
	}
	return err
}
