package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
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

func newImageCmd(d Deps, opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "image", Short: "Manage the local image store"}
	var digest string
	importCmd := &cobra.Command{
		Use:   "import <file|url> <name>[:tag]",
		Short: "Import an image bundle (tar or tar.gz) into the local image store",
		Long:  "Import an image bundle from a file or an http(s) URL. The bundle's sha256 is verified against --digest when given and becomes its digest in the store. The tag defaults to latest.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := d.Images()
			if err != nil {
				return err
			}
			name, tag := splitImageName(args[1])
			var e image.Entry
			if strings.HasPrefix(args[0], "http://") || strings.HasPrefix(args[0], "https://") {
				e, err = store.ImportURL(cmd.Context(), args[0], name, tag, digest)
			} else {
				e, err = store.ImportFile(cmd.Context(), args[0], name, tag, digest)
			}
			if err != nil {
				return err
			}
			if opts.output == formatJSON {
				return writeJSON(d.Out, e)
			}
			_, err = fmt.Fprintf(d.Out, "%s:%s %s\n", e.Name, e.Tag, e.Digest)
			return err
		},
	}
	importCmd.Flags().StringVar(&digest, "digest", "", "expected sha256 digest of the bundle, sha256:<hex>")
	cmd.AddCommand(
		&cobra.Command{
			Use:   "ls",
			Short: "List images in the local image store",
			Args:  cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error {
				store, err := d.Images()
				if err != nil {
					return err
				}
				entries, err := store.List()
				if err != nil {
					return err
				}
				if opts.output == formatJSON {
					return writeJSON(d.Out, map[string]any{"images": entries})
				}
				tw := tabwriter.NewWriter(d.Out, 0, 0, 2, ' ', 0)
				_, _ = fmt.Fprintln(tw, "NAME\tTAG\tDIGEST\tSIZE")
				for _, e := range entries {
					_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", e.Name, e.Tag, e.Digest, config.Size(e.Size))
				}
				return tw.Flush()
			},
		},
		importCmd,
		pullCmd(d),
	)
	return cmd
}

// splitImageName splits "name:tag" at the last colon that follows the last slash.
func splitImageName(s string) (name, tag string) {
	if i := strings.LastIndex(s, ":"); i > strings.LastIndex(s, "/") {
		return s[:i], s[i+1:]
	}
	return s, ""
}

func newUpCmd(d Deps, opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "up",
		Short: "Create and start the VM described by the definition file",
		Long:  "Create the VM from the definition file if it does not exist, start it and wait until the guest agent answers. Safe to repeat: an existing VM is started, a running one is left alone.",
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
			ctx := cmd.Context()
			if _, err := b.Status(ctx, c.Name); errors.Is(err, backend.ErrNotFound) {
				path := ""
				if o, ok := b.(backend.ImageOwner); !ok || !o.OwnsImages(*c) {
					store, err := d.Images()
					if err != nil {
						return err
					}
					if path, err = store.Resolve(c.Image); err != nil {
						return err
					}
				}
				if _, err := b.Create(ctx, backend.CreateSpec{Config: *c, ImagePath: path}); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
			if err := b.Start(ctx, c.Name); err != nil {
				return err
			}
			st, err := b.Status(ctx, c.Name)
			if err != nil {
				return err
			}
			return writeStatus(d, opts, st)
		},
	}
}

func newDownCmd(d Deps, opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "down [name]",
		Short: "Stop and delete a VM",
		Long:  "Stop and delete a VM. The name defaults to the one in the definition file.",
		Args:  cobra.MaximumNArgs(1),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			name, err := vmName(opts, args)
			if err != nil {
				return err
			}
			if err := b.Delete(ctx, name); err != nil {
				return err
			}
			if opts.output == formatJSON {
				return writeJSON(d.Out, map[string]any{"name": name, "deleted": true})
			}
			_, err = fmt.Fprintf(d.Out, "%s: deleted\n", name)
			return err
		}),
	}
}

func newStatusCmd(d Deps, opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "status [name]",
		Short: "Show the state of a VM",
		Long:  "Show the state of a VM. The name defaults to the one in the definition file.",
		Args:  cobra.MaximumNArgs(1),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			name, err := vmName(opts, args)
			if err != nil {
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

func newLsCmd(d Deps, opts *options) *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List VMs",
		Args:    cobra.NoArgs,
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, _ []string) error {
			vms, err := b.List(ctx)
			if err != nil {
				return err
			}
			if opts.output == formatJSON {
				return writeJSON(d.Out, map[string]any{"vms": vms})
			}
			tw := tabwriter.NewWriter(d.Out, 0, 0, 2, ' ', 0)
			_, _ = fmt.Fprintln(tw, "NAME\tSTATE")
			for _, v := range vms {
				_, _ = fmt.Fprintf(tw, "%s\t%s\n", v.VM.Name, v.State)
			}
			return tw.Flush()
		}),
	}
}

func newExecCmd(d Deps, opts *options) *cobra.Command {
	var env []string
	var dir string
	cmd := &cobra.Command{
		Use:   "exec <name> -- <command> [args...]",
		Short: "Run a command inside a VM",
		Long:  "Run a command inside a running VM and wait for it. The command's stdout and stderr are passed through and backroom exits with the command's exit code. With --output json, stdout carries {exit_code, stdout, stderr}; the exit code is still propagated.",
		Args:  cobra.MinimumNArgs(2),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			// With flag parsing stopped at the VM name, a separating "--" is
			// still in args.
			command := args[1:]
			if command[0] == "--" {
				command = command[1:]
			}
			if len(command) == 0 {
				return errors.New("exec: no command given")
			}
			req := backend.ExecRequest{Command: command, Dir: dir}
			if len(env) > 0 {
				req.Env = map[string]string{}
				for _, kv := range env {
					k, v, ok := strings.Cut(kv, "=")
					if !ok || k == "" {
						return fmt.Errorf("invalid --env %q: want KEY=VALUE", kv)
					}
					req.Env[k] = v
				}
			}
			res, err := b.Exec(ctx, args[0], req)
			if err != nil {
				return err
			}
			if opts.output == formatJSON {
				if err := writeJSON(d.Out, map[string]any{
					"exit_code": res.ExitCode,
					"stdout":    string(res.Stdout),
					"stderr":    string(res.Stderr),
				}); err != nil {
					return err
				}
			} else {
				if _, err := d.Out.Write(res.Stdout); err != nil {
					return err
				}
				if _, err := d.Err.Write(res.Stderr); err != nil {
					return err
				}
			}
			if res.ExitCode != 0 {
				return &exitError{code: res.ExitCode}
			}
			return nil
		}),
	}
	// Flags after the VM name belong to the guest command.
	cmd.Flags().SetInterspersed(false)
	cmd.Flags().StringArrayVar(&env, "env", nil, "environment variable for the command, KEY=VALUE (repeatable)")
	cmd.Flags().StringVar(&dir, "dir", "", "working directory inside the guest")
	return cmd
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

func newScreenshotCmd(d Deps, opts *options) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "screenshot <name>",
		Short: "Capture the VM display as a PNG without touching the host screen",
		Long:  "Capture the VM display as a PNG. Without --file the PNG bytes go to stdout; --output json requires --file.",
		Args:  cobra.ExactArgs(1),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			if file == "" && opts.output == formatJSON {
				return errors.New("--output json needs --file; PNG bytes cannot go in a JSON document")
			}
			png, err := b.Screenshot(ctx, args[0])
			if err != nil {
				return err
			}
			if file == "" {
				_, err = d.Out.Write(png)
				return err
			}
			if err := os.WriteFile(file, png, 0o644); err != nil { //nolint:gosec // a screenshot the user asked for
				return err
			}
			if opts.output == formatJSON {
				return writeJSON(d.Out, map[string]any{"file": file, "bytes": len(png)})
			}
			_, err = fmt.Fprintf(d.Out, "wrote %s (%d bytes)\n", file, len(png))
			return err
		}),
	}
	cmd.Flags().StringVar(&file, "file", "", "write the PNG to this path instead of stdout")
	return cmd
}

func writeStatus(d Deps, opts *options, st backend.Status) error {
	if opts.output == formatJSON {
		return writeJSON(d.Out, st)
	}
	_, err := fmt.Fprintf(d.Out, "%s: %s\n", st.VM.Name, st.State)
	return err
}

// vmName returns the VM named on the command line, else the definition file's.
func vmName(opts *options, args []string) (string, error) {
	if len(args) > 0 {
		return args[0], nil
	}
	c, err := config.Load(opts.config)
	if err != nil {
		return "", err
	}
	return c.Name, nil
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

// pullCmd is "image pull". Registries are not implemented, but a backend that
// builds its own images (macOS installs from Apple's restore image) implements
// backend.ImagePuller and is used here.
func pullCmd(d Deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pull <name>[:tag|@digest]",
		Short: "Fetch an image (macOS: install from Apple's restore image; elsewhere use import)",
		Long: "Fetch an image into the local image store. On macOS this downloads Apple's restore image " +
			"(or uses --source), verifies and caches it, and installs macOS into a new base image. " +
			"Other platforms have no registry yet; use `image import`.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			b, err := d.Backend()
			if err != nil {
				return err
			}
			p, ok := b.(backend.ImagePuller)
			if !ok {
				return fmt.Errorf("image pull: %w", backend.ErrNotImplemented)
			}
			source, _ := cmd.Flags().GetString("source")
			sum, _ := cmd.Flags().GetString("sha256")
			return p.PullImage(cmd.Context(), args[0], backend.PullOptions{
				Source: source, SHA256: sum,
				Progress: func(line string) { _, _ = fmt.Fprintln(d.Err, line) },
			})
		},
	}
	cmd.Flags().String("source", "", "restore image: a local .ipsw path or an https URL (default: latest for this Mac)")
	cmd.Flags().String("sha256", "", "expected SHA-256 of the restore image")
	return cmd
}
