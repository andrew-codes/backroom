package cli

import (
	"context"
	"errors"
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/remote"
)

func newReapCmd(d Deps, opts *options) *cobra.Command {
	var ro backend.ReapOptions
	cmd := &cobra.Command{
		Use:   "reap",
		Short: "Delete leaked guests on a remote hypervisor",
		Long: "Delete the guests that backroom created on a remote hypervisor (the proxmox and libvirt backends) and left behind, for example after a CI job was killed. " +
			"Every such guest carries a label with its owner and its expiry time (a TTL set when it was created, BACKROOM_REMOTE_TTL, 8h by default), so reap works from any machine with access to the hypervisor, whoever made the guest. " +
			"By default it deletes only guests past their TTL. --owner limits the sweep to one owner and --all also takes guests that have not expired yet (use it with --owner). " +
			"--dry-run lists what would go and deletes nothing. A guest that fails to delete is reported and the sweep carries on; the exit code is 1 then. " +
			"The settings come from the environment, never from backroom.yaml: see docs/backends/proxmox.md and docs/backends/libvirt.md.",
		Args: cobra.NoArgs,
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, _ []string) error {
			rp, ok := b.(backend.Reaper)
			if !ok {
				return fmt.Errorf("reap: the %s backend has no remote guests: %w", b.Name(), backend.ErrNotImplemented)
			}
			if ro.Owner != "" {
				if ro.Owner = remote.CleanOwner(ro.Owner); ro.Owner == "" {
					return errors.New("reap: --owner has no letters or digits to match an owner label")
				}
			}
			if ro.All && ro.Owner == "" {
				return errors.New("reap: --all takes every guest of every owner; add --owner <name> (see the owner column of `reap --dry-run`) to say whose")
			}
			got, err := rp.Reap(ctx, ro)
			if werr := writeReaped(d, opts, got, ro.DryRun); werr != nil {
				return werr
			}
			if err != nil {
				return err
			}
			for _, r := range got {
				if r.Error != "" {
					return &exitError{code: ExitError}
				}
			}
			return nil
		}),
	}
	cmd.Flags().StringVar(&ro.Owner, "owner", "", "only guests of this owner (default: every owner)")
	cmd.Flags().BoolVar(&ro.All, "all", false, "also delete guests that have not expired; needs --owner")
	cmd.Flags().BoolVar(&ro.DryRun, "dry-run", false, "list the guests that would be deleted and delete nothing")
	return cmd
}

func writeReaped(d Deps, opts *options, got []backend.Reaped, dry bool) error {
	if got == nil {
		got = []backend.Reaped{}
	}
	if opts.structured() {
		return writeOut(d.Out, opts.output, map[string]any{"dry_run": dry, "guests": got})
	}
	if len(got) == 0 {
		_, err := fmt.Fprintln(d.Out, "no leaked guests")
		return err
	}
	tw := tabwriter.NewWriter(d.Out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "DRIVER\tNAME\tID\tOWNER\tEXPIRES\tRESULT")
	for _, r := range got {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Driver, r.Name, orDash(r.ID), orDash(r.Owner), expiry(r), reapResult(r, dry))
	}
	return tw.Flush()
}

func expiry(r backend.Reaped) string {
	if r.Expires.IsZero() {
		return "never"
	}
	s := r.Expires.Local().Format(time.RFC3339)
	if r.Expired {
		s += " (expired)"
	}
	return s
}

func reapResult(r backend.Reaped, dry bool) string {
	switch {
	case r.Error != "":
		return "failed: " + r.Error
	case dry:
		return "would delete"
	case r.Deleted:
		return "deleted"
	}
	return "kept"
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
