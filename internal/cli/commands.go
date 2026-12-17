package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/registry"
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
			if opts.structured() {
				return writeOut(d.Out, opts.output, info)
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
			if opts.structured() {
				return writeOut(d.Out, opts.output, map[string]any{"valid": true, "file": path, "config": c})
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
			if opts.structured() {
				return writeOut(d.Out, opts.output, e)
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
				if opts.structured() {
					return writeOut(d.Out, opts.output, map[string]any{"images": entries})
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
		pullCmd(d, opts),
		pushCmd(d, opts),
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
	var wait, fresh bool
	cmd := &cobra.Command{
		Use:   "up [name]",
		Short: "Create and start the VM described by the definition file",
		Long: "Create the VM from the definition file if it does not exist, start it and wait until the guest agent answers. Safe to repeat: an existing VM is started, a running one is left alone. " +
			"With --wait it then runs the definition's ready probe in the guest until it exits 0, and fails with the last probe error once the probe's retries are used up. " +
			"A VM saved to disk with `pause --save` is started again from its saved state, after checking that its disk and machine settings are unchanged; a mismatch is refused. " +
			"With --fresh the saved state is discarded first and the VM boots from its disk. " +
			"With a name, start that existing VM instead (for example a branch) without reading the definition file; it is never created.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			b, err := d.Backend()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if len(args) == 1 {
				if wait {
					return errors.New("--wait needs the definition file's ready probe and cannot be combined with a VM name")
				}
				return startExisting(ctx, d, opts, b, args[0], fresh)
			}
			c, err := config.Load(opts.config)
			if err != nil {
				return err
			}
			created := false
			if _, err := b.Status(ctx, c.Name); errors.Is(err, backend.ErrNotFound) {
				if err := createVM(ctx, d, b, *c); err != nil {
					return err
				}
				created = true
			} else if err != nil {
				return err
			}
			before, err := b.Status(ctx, c.Name)
			if err != nil {
				return err
			}
			already := before.State == backend.StateRunning
			if !already {
				if err := discardSaved(ctx, b, c.Name, before, fresh); err != nil {
					return err
				}
			}
			if err := startOrReconcile(ctx, b, c.Name, already); err != nil {
				if created {
					return rollbackCreated(ctx, d, b, c.Name, err)
				}
				return err
			}
			st, err := b.Status(ctx, c.Name)
			if err != nil {
				return err
			}
			if !wait {
				return writeUpStatus(d, opts, st, already)
			}
			res, err := waitReady(ctx, b, c.Name, c.Ready)
			if err != nil {
				return err
			}
			if opts.structured() {
				return writeOut(d.Out, opts.output, struct {
					backend.Status
					readyResult
				}{st, res})
			}
			if c.Ready == nil {
				_, err = fmt.Fprintf(d.Out, "%s: %s%s, ready\n", st.VM.Name, st.State, alreadyNote(already))
			} else {
				_, err = fmt.Fprintf(d.Out, "%s: %s%s, ready after %d attempt(s) in %s\n", st.VM.Name, st.State, alreadyNote(already), res.Attempts, res.Elapsed.Round(time.Millisecond))
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&fresh, "fresh", false, "discard the VM's saved state (from `pause --save`) and boot it from its disk")
	cmd.Flags().BoolVar(&wait, "wait", false, "block until the definition's ready probe passes (without a probe: until the guest agent answers)")
	return cmd
}

// alreadyNote marks text output of an `up` that found the VM running.
func alreadyNote(already bool) string {
	if already {
		return " (already running, left alone)"
	}
	return ""
}

// writeUpStatus prints the VM's status after `up`. JSON stays the plain status.
func writeUpStatus(d Deps, opts *options, st backend.Status, already bool) error {
	if opts.structured() {
		return writeOut(d.Out, opts.output, st)
	}
	_, err := fmt.Fprintf(d.Out, "%s: %s%s\n", st.VM.Name, st.State, alreadyNote(already))
	return err
}

// startOrReconcile starts the VM, or, when it already runs, lets a driver that
// keeps a helper on this host bring it back.
func startOrReconcile(ctx context.Context, b backend.Backend, name string, running bool) error {
	if !running {
		return b.Start(ctx, name)
	}
	if rc, ok := b.(backend.Reconciler); ok {
		return rc.Reconcile(ctx, name)
	}
	return nil
}

// rolledBackError is a Start failure after which the VM this call created was
// deleted. It reads as the original error.
type rolledBackError struct{ err error }

func (e *rolledBackError) Error() string { return e.err.Error() }
func (e *rolledBackError) Unwrap() error { return e.err }

// rollbackCreated handles a failed Start of a VM that this call just created:
// when the start was refused or failed before the guest ran, the VM is deleted
// so nothing is left behind, and the original error is returned. A guest that
// booted (the driver marks it, see backend.Booted) or still runs is kept for
// debugging. Never call it for a VM that existed before the call.
func rollbackCreated(ctx context.Context, d Deps, b backend.Backend, name string, startErr error) error {
	if backend.GuestBooted(startErr) {
		return startErr
	}
	// Detach from an interrupt: cleanup is the point of getting here.
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if st, err := b.Status(cctx, name); err == nil && (st.State == backend.StateRunning || st.State == backend.StatePaused) {
		return startErr
	}
	if err := b.Delete(cctx, name); err != nil && !errors.Is(err, backend.ErrNotFound) {
		_, _ = fmt.Fprintf(d.Err, "warning: start failed and the VM it created could not be removed (remove it with: backroom down %s): %v\n", name, err)
		return startErr
	}
	_, _ = fmt.Fprintf(d.Err, "removed %s: it was created by this call and its start failed before the guest ran\n", name)
	return &rolledBackError{err: startErr}
}

// startExisting starts the VM called name, which must exist.
func startExisting(ctx context.Context, d Deps, opts *options, b backend.Backend, name string, fresh bool) error {
	before, err := b.Status(ctx, name)
	if err != nil {
		return err
	}
	already := before.State == backend.StateRunning
	if !already {
		if err := discardSaved(ctx, b, name, before, fresh); err != nil {
			return err
		}
	}
	if err := startOrReconcile(ctx, b, name, already); err != nil {
		return err
	}
	st, err := b.Status(ctx, name)
	if err != nil {
		return err
	}
	return writeUpStatus(d, opts, st, already)
}

// discardSaved throws away a saved VM's memory when --fresh was given, by
// stopping it: a saved VM has no process, so stopping it removes the saved state
// and leaves a VM that boots from its disk. It does nothing for a VM that is not
// saved, so --fresh is harmless on one.
func discardSaved(ctx context.Context, b backend.Backend, name string, st backend.Status, fresh bool) error {
	if !fresh || st.State != backend.StateSaved {
		return nil
	}
	return b.Stop(ctx, name)
}

// createVM resolves the image for c (unless the driver owns its images) and
// creates the VM.
func createVM(ctx context.Context, d Deps, b backend.Backend, c config.Config) error {
	path := ""
	if o, ok := b.(backend.ImageOwner); !ok || !o.OwnsImages(c) {
		store, err := d.Images()
		if err != nil {
			return err
		}
		if path, err = ensureImage(ctx, d, store, c.Image); err != nil {
			return err
		}
	}
	spec := backend.CreateSpec{Config: c, ImagePath: path}
	if p, ok := b.(backend.StartPreflighter); ok {
		if err := p.PreflightStart(ctx, spec); err != nil {
			return err
		}
	}
	_, err := b.Create(ctx, spec)
	return err
}

func newDownCmd(d Deps, opts *options) *cobra.Command {
	var keep bool
	cmd := &cobra.Command{
		Use:   "down [name]",
		Short: "Stop and delete a VM, or with --keep stop it and keep it",
		Long: "Stop and delete a VM. The name defaults to the one in the definition file. " +
			"When the definition sets stop_timeout and names this VM, the guest gets that long to shut down cleanly before it is forced off; a driver that cannot do this fails instead of ignoring the setting.\n\n" +
			"With --keep the VM is not deleted: a running or paused VM is saved to disk, like `pause --save`, and stops. " +
			"The VM, its name, its disk and its saved state stay in place, `ls` shows it as `saved`, and `resume` or `up` starts it again where it left off. " +
			"Nothing runs for it while it is kept and its port forwards are released, but its name stays taken: `up` with that name resumes it rather than making a second VM, and `branch` onto that name is refused. " +
			"A VM that is already saved or stopped is left as it is. A plain `down` on a kept VM deletes it and its saved state. " +
			"stop_timeout does not apply, since nothing is shut down. A driver that cannot save to disk fails with the not_supported error before anything is touched.",
		Args: cobra.MaximumNArgs(1),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			name, err := vmName(opts, args)
			if err != nil {
				return err
			}
			if keep {
				return keepVM(ctx, d, opts, b, name)
			}
			if grace := stopTimeout(opts, name); grace > 0 {
				g, ok := b.(backend.GracefulStopper)
				if !ok {
					return fmt.Errorf("down: stop_timeout is set but the %s driver cannot shut a guest down cleanly: %w", b.Name(), backend.ErrNotImplemented)
				}
				if err := g.StopGraceful(ctx, name, grace); err != nil {
					return err
				}
			}
			if err := b.Delete(ctx, name); err != nil {
				return err
			}
			if opts.structured() {
				return writeOut(d.Out, opts.output, map[string]any{"name": name, "deleted": true})
			}
			_, err = fmt.Fprintf(d.Out, "%s: deleted\n", name)
			return err
		}),
	}
	cmd.Flags().BoolVar(&keep, "keep", false, "stop the VM but keep it and its saved state (pause --save), so `resume` or `up` continues where it left off")
	return cmd
}

// keepVM is "down --keep": save the VM to disk and leave it in place. A VM that
// is already saved or stopped has nothing running to save and is left alone.
func keepVM(ctx context.Context, d Deps, opts *options, b backend.Backend, name string) error {
	st, err := b.Status(ctx, name)
	if err != nil {
		return err
	}
	// A driver without pause to disk refuses even a stopped VM, so the flag
	// means the same thing everywhere.
	s, err := requireSaver(ctx, b, name, "down --keep")
	if err != nil {
		return err
	}
	if st.State == backend.StateRunning || st.State == backend.StatePaused {
		if err := s.SaveState(ctx, name); err != nil {
			return err
		}
		if st, err = b.Status(ctx, name); err != nil {
			return err
		}
	}
	if opts.structured() {
		return writeOut(d.Out, opts.output, map[string]any{"name": name, "deleted": false, "kept": true, "state": st.State})
	}
	_, err = fmt.Fprintf(d.Out, "%s: kept, %s\n", name, st.State)
	return err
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
			if opts.structured() {
				return writeOut(d.Out, opts.output, map[string]any{"vms": vms})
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
	var dir, user string
	cmd := &cobra.Command{
		Use:   "exec <name> -- <command> [args...]",
		Short: "Run a command inside a VM",
		Long: "Run a command inside a running VM and wait for it. The definition's env, secrets, workdir and user apply as defaults; --env, --dir and --user override them. Secrets are read from the host each time and never stored. " +
			"The command's stdout and stderr are streamed to backroom's own as the command produces them, kept separate, and backroom exits with the command's exit code. " +
			"Stdin is forwarded to the command when it is a pipe or a file (backroom exec demo -- cat < notes.txt); the command sees end of file when it ends. A terminal stdin is forwarded only with -i, and with -t the command gets a pseudo-terminal the size of yours, with your keys passed through raw (Ctrl-C included) and window resizes followed, so shells and programs such as top work: backroom exec -t demo -- sh. A terminal merges stderr into stdout and cannot be combined with --output toon or json. " +
			"Ctrl-C (or SIGTERM) stops the command in the guest, keeps the output shown so far and exits 130; a second Ctrl-C quits at once (not with -t: Ctrl-C then goes to the command). " +
			"With --output toon or json, stdout carries one {exit_code, stdout, stderr} document once the command ends or is interrupted; the exit code is still propagated.",
		Args: cobra.MinimumNArgs(2),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			if err := checkTTYOutput(opts); err != nil {
				return err
			}
			// With flag parsing stopped at the VM name, a separating "--" is
			// still in args.
			command := args[1:]
			if command[0] == "--" {
				command = command[1:]
			}
			if len(command) == 0 {
				return errors.New("exec: no command given")
			}
			req := backend.ExecRequest{Command: command, Dir: dir, User: user}
			var err error
			if req.Env, err = parseEnv(env); err != nil {
				return err
			}
			ictx, stop := signal.NotifyContext(ctx, signals...)
			defer stop()
			go func() { // a second interrupt gets the default behaviour: quit now
				<-ictx.Done()
				stop()
			}()
			code, err := execGuest(ictx, d, opts, b, args[0], req, nil)
			switch {
			case err != nil && ictx.Err() != nil && ctx.Err() == nil:
				_, _ = fmt.Fprintln(d.Err, "interrupted")
				return &exitError{code: exitInterrupted}
			case err != nil:
				return err
			case code != 0:
				return &exitError{code: code}
			}
			return nil
		}),
	}
	// Flags after the VM name belong to the guest command.
	cmd.Flags().SetInterspersed(false)
	cmd.Flags().BoolVarP(&opts.tty, "tty", "t", false, "run the command on a pseudo-terminal, for interactive programs (shells, top)")
	cmd.Flags().BoolVarP(&opts.interactive, "interactive", "i", false, "forward stdin even when it is a terminal")
	cmd.Flags().StringArrayVar(&env, "env", nil, "environment variable for the command, KEY=VALUE (repeatable)")
	cmd.Flags().StringVar(&dir, "dir", "", "working directory inside the guest (default: workdir from the definition)")
	cmd.Flags().StringVar(&user, "user", "", "guest user to run the command as (default: user from the definition)")
	return cmd
}

func newCpCmd(d Deps, opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "cp <src> <dst>",
		Short: "Copy files between host and VM (use <name>:<path> for the VM side)",
		Long: "Copy a file or directory between the host and a running VM. Exactly one of <src> and <dst> is " +
			"<name>:<path>, a path inside the named VM; the other is a host path. Like cp -r, the copy goes into <dst> " +
			"when that is an existing directory, else it becomes <dst>. Only regular files and directories " +
			"are copied. A host path that contains a colon can be written with a leading ./ . Ctrl-C stops the " +
			"copy and exits 130; the guest deletes what it staged of it.",
		Example: "  backroom cp ./build.sh demo:/tmp/build.sh\n  backroom cp demo:/var/log ./logs",
		Args:    cobra.ExactArgs(2),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			name, req, err := parseCopyArgs(args[0], args[1])
			if err != nil {
				return err
			}
			// An interrupt ends the copy through its context, so the driver
			// can tell the guest to drop the part it staged.
			ictx, stop := signal.NotifyContext(ctx, signals...)
			defer stop()
			go func() { // a second interrupt gets the default behaviour: quit now
				<-ictx.Done()
				stop()
			}()
			if err := b.Copy(ictx, name, req); err != nil {
				if ictx.Err() != nil && ctx.Err() == nil {
					_, _ = fmt.Fprintln(d.Err, "interrupted")
					return &exitError{code: exitInterrupted}
				}
				return err
			}
			if opts.structured() {
				return writeOut(d.Out, opts.output, map[string]any{"name": name, "src": args[0], "dst": args[1], "copied": true})
			}
			_, err = fmt.Fprintf(d.Out, "%s -> %s\n", args[0], args[1])
			return err
		}),
	}
}

// parseCopyArgs works out which side of cp is the VM. A side is a VM path when
// it is "<name>:<path>" with name a valid VM name; a Windows drive path such as
// C:\dir stays a host path.
func parseCopyArgs(src, dst string) (string, backend.CopyRequest, error) {
	srcVM, srcPath, srcIsVM := splitVMPath(src)
	dstVM, dstPath, dstIsVM := splitVMPath(dst)
	switch {
	case srcIsVM && dstIsVM:
		return "", backend.CopyRequest{}, errors.New("cp: copying between two VMs is not supported; copy through the host")
	case srcIsVM:
		return srcVM, backend.CopyRequest{HostPath: dst, GuestPath: srcPath}, nil
	case dstIsVM:
		return dstVM, backend.CopyRequest{HostPath: src, GuestPath: dstPath, ToGuest: true}, nil
	default:
		return "", backend.CopyRequest{}, errors.New("cp: one of <src> and <dst> must be <name>:<path>, a path inside a VM")
	}
}

var vmNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func splitVMPath(arg string) (name, path string, ok bool) {
	name, path, found := strings.Cut(arg, ":")
	if !found || !vmNamePattern.MatchString(name) || path == "" {
		return "", "", false
	}
	if len(name) == 1 && runtime.GOOS == "windows" && (path[0] == '\\' || path[0] == '/') {
		return "", "", false
	}
	return name, path, true
}

func newScreenshotCmd(d Deps, opts *options) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "screenshot <name>",
		Short: "Capture the VM display as a PNG without touching the host screen",
		Long:  "Capture the VM display as a PNG. Without --file the PNG bytes go to stdout; --output toon or json requires --file.",
		Args:  cobra.ExactArgs(1),
		RunE: withBackend(d, func(ctx context.Context, b backend.Backend, args []string) error {
			if file == "" && opts.structured() {
				return fmt.Errorf("--output %s needs --file; PNG bytes cannot go in a structured document", opts.output)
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
			if opts.structured() {
				return writeOut(d.Out, opts.output, map[string]any{"file": file, "bytes": len(png)})
			}
			_, err = fmt.Fprintf(d.Out, "wrote %s (%d bytes)\n", file, len(png))
			return err
		}),
	}
	cmd.Flags().StringVar(&file, "file", "", "write the PNG to this path instead of stdout")
	return cmd
}

func writeStatus(d Deps, opts *options, st backend.Status) error {
	if opts.structured() {
		return writeOut(d.Out, opts.output, st)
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

// stopTimeout is the definition's stop_timeout when the definition loads and
// names this VM; otherwise zero, which keeps each driver's default.
func stopTimeout(opts *options, name string) time.Duration {
	c, err := config.Load(opts.config)
	if err != nil || c.Name != name {
		return 0
	}
	return time.Duration(c.StopTimeout)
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
func pullCmd(d Deps, opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pull <name>[:tag|@digest]",
		Short: "Fetch an image from an OCI registry (or, on macOS, install from Apple's restore image)",
		Long: "Fetch an image into the local image store. A name that starts with a registry host (ghcr.io/org/img:1.0, localhost:5000/img@sha256:...) is pulled from that OCI registry: " +
			"every chunk is verified against its digest, an interrupted pull resumes where it stopped, and an image already in the store is not downloaded again. " +
			"On macOS any other name downloads Apple's restore image (or uses --source), verifies and caches it, and installs macOS into a new base image. " +
			"Elsewhere use `image import` for local files.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if registry.LooksLikeRegistryRef(args[0]) {
				insecure, _ := cmd.Flags().GetBool("insecure")
				return pullRegistry(cmd.Context(), d, opts, args[0], insecure)
			}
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
	cmd.Flags().Bool("insecure", false, "registry pulls: allow plain HTTP to a registry that is not on loopback or a private network")
	return cmd
}
