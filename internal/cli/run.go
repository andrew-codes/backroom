package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/config"
)

const (
	// exitInterrupted is the conventional shell status for SIGINT (128+2).
	exitInterrupted = 130
	// cleanupTimeout bounds the teardown of a throwaway guest. It runs on a
	// context detached from the interrupt that may have started it.
	cleanupTimeout = 2 * time.Minute
	// runSuffixLen is the length of "-run-" plus six hex characters.
	runSuffixLen = 11
)

// runSuffix returns the unique tail of a throwaway guest's name. Tests replace it.
var runSuffix = func() (string, error) {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "-run-" + hex.EncodeToString(b[:]), nil
}

// signals are the interrupts that tear a run down. The slice is a var so a
// test can send itself one without killing the test binary.
var signals = []os.Signal{os.Interrupt, syscall.SIGTERM}

func newRunCmd(d Deps, opts *options) *cobra.Command {
	var env []string
	var dir string
	var keep bool
	cmd := &cobra.Command{
		Use:   "run [--env KEY=VALUE]... [--dir /path] [--keep] -- <command> [args...]",
		Short: "Run one command in a throwaway VM",
		Long: "Create a throwaway VM from the definition file, start it, run one command in it and delete the VM again. " +
			"The VM gets a unique name (<name>-run-<hex>), so it never collides with the VM that `up` manages. " +
			"The command's stdout and stderr are passed through once it finishes (not streamed) and backroom exits with the command's exit code. " +
			"The VM is deleted whether the command succeeds, fails or is interrupted with Ctrl-C or SIGTERM (exit 130). " +
			"With --keep the VM is left running and its name is printed on stderr.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			command := args
			if command[0] == "--" {
				command = command[1:]
			}
			if len(command) == 0 {
				return errors.New("run: no command given")
			}
			req := backend.ExecRequest{Command: command, Dir: dir}
			var err error
			if req.Env, err = parseEnv(env); err != nil {
				return err
			}
			c, err := config.Load(opts.config)
			if err != nil {
				return err
			}
			b, err := d.Backend()
			if err != nil {
				return err
			}
			return runOnce(cmd.Context(), d, opts, b, *c, req, keep)
		},
	}
	// Flags after the command belong to the guest command.
	cmd.Flags().SetInterspersed(false)
	cmd.Flags().StringArrayVar(&env, "env", nil, "environment variable for the command, KEY=VALUE (repeatable)")
	cmd.Flags().StringVar(&dir, "dir", "", "working directory inside the guest")
	cmd.Flags().BoolVar(&keep, "keep", false, "leave the VM running afterwards and print its name on stderr")
	return cmd
}

// runOnce creates a uniquely named copy of c, runs req in it and deletes it.
func runOnce(parent context.Context, d Deps, opts *options, b backend.Backend, c config.Config, req backend.ExecRequest, keep bool) error {
	suffix, err := runSuffix()
	if err != nil {
		return err
	}
	if room := 63 - runSuffixLen; len(c.Name) > room {
		c.Name = strings.TrimRight(c.Name[:room], "-")
	}
	c.Name += suffix

	ctx, stop := signal.NotifyContext(parent, signals...)
	defer stop()

	// From here on the guest may exist, even if a step below fails halfway.
	code, runErr := runSteps(ctx, d, opts, b, c, req)
	interrupted := ctx.Err() != nil && parent.Err() == nil

	if keep {
		_, _ = fmt.Fprintf(d.Err, "kept %s; remove it with: backroom down %s\n", c.Name, c.Name)
	} else {
		// Detach from the interrupt: cleanup is the whole point of getting here.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(parent), cleanupTimeout)
		cleanupErr := b.Delete(cctx, c.Name)
		cancel()
		if errors.Is(cleanupErr, backend.ErrNotFound) {
			cleanupErr = nil // creation never got far enough to leave anything
		}
		if cleanupErr != nil {
			cleanupErr = fmt.Errorf("delete throwaway vm %q (remove it with: backroom down %s): %w", c.Name, c.Name, cleanupErr)
			if runErr == nil && code == 0 {
				runErr = cleanupErr
			} else {
				_, _ = fmt.Fprintf(d.Err, "warning: %v\n", cleanupErr)
			}
		}
	}

	switch {
	case interrupted:
		_, _ = fmt.Fprintln(d.Err, "interrupted")
		return &exitError{code: exitInterrupted}
	case runErr != nil:
		return runErr
	case code != 0:
		return &exitError{code: code}
	}
	return nil
}

// runSteps creates, starts and execs. It returns the guest command's exit
// code, or an error when the guest never got to run it.
func runSteps(ctx context.Context, d Deps, opts *options, b backend.Backend, c config.Config, req backend.ExecRequest) (int, error) {
	if err := createVM(ctx, d, b, c); err != nil {
		return 0, err
	}
	if err := b.Start(ctx, c.Name); err != nil {
		return 0, err
	}
	// Exec may not return when ctx is cancelled, so race it: the caller
	// deletes the guest, which unblocks the abandoned call.
	type result struct {
		res backend.ExecResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := b.Exec(ctx, c.Name, req)
		done <- result{res, err}
	}()
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case r := <-done:
		if r.err != nil {
			return 0, r.err
		}
		err := writeExecResult(d, opts, map[string]any{"name": c.Name}, r.res)
		var ee *exitError
		if errors.As(err, &ee) {
			return ee.code, nil
		}
		return 0, err
	}
}

// writeExecResult prints an exec result the way `exec` and `run` both do and
// returns an exitError for a non-zero guest exit code. extra adds keys to the
// JSON document.
func writeExecResult(d Deps, opts *options, extra map[string]any, res backend.ExecResult) error {
	if opts.output == formatJSON {
		doc := map[string]any{
			"exit_code": res.ExitCode,
			"stdout":    string(res.Stdout),
			"stderr":    string(res.Stderr),
		}
		for k, v := range extra {
			doc[k] = v
		}
		if err := writeJSON(d.Out, doc); err != nil {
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
}

// parseEnv turns KEY=VALUE flags into a map, or nil when there are none.
func parseEnv(env []string) (map[string]string, error) {
	if len(env) == 0 {
		return nil, nil
	}
	m := map[string]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("invalid --env %q: want KEY=VALUE", kv)
		}
		m[k] = v
	}
	return m, nil
}
