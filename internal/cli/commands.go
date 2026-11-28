package cli

import (
	"context"
	"fmt"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/version"
)

func newVersionCmd(d Deps, opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			info := map[string]string{
				"version": version.Version,
				"commit":  version.Commit,
				"date":    version.Date,
				"go":      runtime.Version(),
				"os":      runtime.GOOS,
				"arch":    runtime.GOARCH,
			}
			if opts.output == formatJSON {
				return writeJSON(d.Out, info)
			}
			_, err := fmt.Fprintf(d.Out, "backroom %s (commit %s, built %s) %s %s/%s\n",
				info["version"], info["commit"], info["date"], info["go"], info["os"], info["arch"])
			return err
		},
	}
}

func newConfigCmd(d Deps, opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Work with the VM definition file"}
	cmd.AddCommand(&cobra.Command{
		Use:   "validate [file]",
		Short: "Validate a VM definition file",
		Long:  "Validate a VM definition file. The file defaults to --config (backroom.yaml).",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			path := opts.config
			if len(args) == 1 {
				path = args[0]
			}
			c, err := config.Load(path)
			if err != nil {
				return err
			}
			if opts.output == formatJSON {
				return writeJSON(d.Out, map[string]any{"valid": true, "file": path, "config": c})
			}
			_, err = fmt.Fprintf(d.Out, "%s: valid (vm %q, image %s)\n", path, c.Name, c.Image.Name)
			return err
		},
	})
	return cmd
}

func newImageCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "image", Short: "Manage the local image store"}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "ls",
			Short: "List images in the local image store",
			Args:  cobra.NoArgs,
			RunE:  stub("image ls"),
		},
		&cobra.Command{
			Use:   "pull <name>[:tag|@digest]",
			Short: "Fetch an image into the local image store",
			Args:  cobra.ExactArgs(1),
			RunE:  stub("image pull"),
		},
	)
	return cmd
}

func newUpCmd(d Deps, opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "up",
		Short: "Create and start the VM described by the definition file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := config.Load(opts.config)
			if err != nil {
				return err
			}
			b, err := d.Backend()
			if err != nil {
				return err
			}
			_, err = b.Create(cmd.Context(), backend.CreateSpec{Config: *c})
			return err
		},
	}
}

func newDownCmd(d Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "down [name]",
		Short: "Stop and delete a VM",
		Args:  cobra.MaximumNArgs(1),
		RunE:  withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error { return b.Stop(ctx, firstArg(args)) }),
	}
}

func newLsCmd(d Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List VMs",
		Args:  cobra.NoArgs,
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, _ []string) error {
			_, err := b.Status(ctx, "")
			return err
		}),
	}
}

func newExecCmd(d Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "exec <name> -- <command> [args...]",
		Short: "Run a command inside a VM",
		Args:  cobra.MinimumNArgs(2),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			_, err := b.Exec(ctx, args[0], backend.ExecRequest{Command: args[1:]})
			return err
		}),
	}
}

func newCpCmd(d Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "cp <src> <dst>",
		Short: "Copy files between host and VM (use <name>:<path> for the VM side)",
		Args:  cobra.ExactArgs(2),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			return b.Copy(ctx, "", backend.CopyRequest{HostPath: args[0], GuestPath: args[1]})
		}),
	}
}

func newScreenshotCmd(d Deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "screenshot <name>",
		Short: "Capture the VM display as a PNG without touching the host screen",
		Args:  cobra.ExactArgs(1),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			_, err := b.Screenshot(ctx, args[0])
			return err
		}),
	}
	cmd.Flags().String("file", "", "write the PNG to this path instead of stdout")
	return cmd
}

// stub returns a RunE that reports the command is planned but unimplemented.
func stub(name string) func(*cobra.Command, []string) error {
	return func(*cobra.Command, []string) error {
		return fmt.Errorf("%s: %w", name, backend.ErrNotImplemented)
	}
}

func withBackend(d Deps, fn func(context.Context, backend.Backend, []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		b, err := d.Backend()
		if err != nil {
			return err
		}
		return fn(cmd.Context(), b, args)
	}
}

func firstArg(args []string) string {
	if len(args) > 0 {
		return args[0]
	}
	return ""
}
