package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// The container driver talks to Apple's `container` command line tool, never
// to the Containerization framework directly (agent-docs/decisions/0021). This
// file is the only place that starts the tool; everything else goes through
// containerCLI, so the driver is unit-tested with a fake.

// containerBinary is the name of Apple's tool on PATH.
const containerBinary = "container"

// containerIO wires one invocation of the tool to the caller.
type containerIO struct {
	// Stdin is copied to the tool's standard input; nil leaves it closed.
	Stdin io.Reader
	// Stdout and Stderr receive the tool's output; nil discards it.
	Stdout, Stderr io.Writer
	// TTY runs the tool on a pseudo-terminal of Size, which merges stderr into
	// Stdout. Every size received on Resize resizes it.
	TTY    bool
	Size   TermSize
	Resize <-chan TermSize
}

// containerCLI runs `container <args>`.
type containerCLI interface {
	// Available reports whether the tool can be found, with an install hint.
	Available() error
	// Run runs the tool to completion and returns its exit code. The error is
	// for failures to run it at all, and ctx.Err() when ctx ended first.
	Run(ctx context.Context, args []string, io containerIO) (int, error)
}

// containerError is a failed run of the tool.
type containerError struct {
	Args   []string
	Code   int
	Stderr string
}

func (e *containerError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		msg = fmt.Sprintf("exit status %d", e.Code)
	}
	return fmt.Sprintf("container %s: %s", e.Args[0], msg)
}

// containerRun runs the tool and returns its standard output. A non-zero exit
// is a *containerError carrying the standard error text.
func containerRun(ctx context.Context, cli containerCLI, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	code, err := cli.Run(ctx, args, containerIO{Stdout: &stdout, Stderr: &stderr})
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", withContainerHint(&containerError{Args: args, Code: code, Stderr: stderr.String()})
	}
	return stdout.String(), nil
}

// withContainerHint says how to fix the failure everybody hits first: the
// tool's background services are not running.
func withContainerHint(e *containerError) error {
	low := strings.ToLower(e.Stderr)
	for _, s := range []string{"xpc", "apiserver", "connection invalid", "system start", "not running"} {
		if strings.Contains(low, s) && !strings.Contains(low, "container is not running") {
			return fmt.Errorf("%w (is the container system running? start it with `container system start`)", e)
		}
	}
	return e
}

// isContainerNotFound reports whether err says the container or image does
// not exist.
func isContainerNotFound(err error) bool {
	var ce *containerError
	if !errors.As(err, &ce) {
		return false
	}
	low := strings.ToLower(ce.Stderr)
	return strings.Contains(low, "not found") || strings.Contains(low, "notfound") || strings.Contains(low, "no such")
}

// execContainerCLI is the real tool.
type execContainerCLI struct {
	// bin overrides the tool's path; empty means look it up on PATH.
	bin string
}

var _ containerCLI = execContainerCLI{}

// EnvContainer names the container tool to use instead of the one on PATH.
const EnvContainer = "BACKROOM_CONTAINER"

const containerInstallHint = "install Apple's container tool: download the signed installer from https://github.com/apple/container/releases, then run `container system start`"

func (c execContainerCLI) path() (string, error) {
	if c.bin != "" {
		return c.bin, nil
	}
	if p := os.Getenv(EnvContainer); p != "" {
		return p, nil
	}
	p, err := exec.LookPath(containerBinary)
	if err != nil {
		return "", fmt.Errorf("the container tool is not on PATH; %s", containerInstallHint)
	}
	return p, nil
}

// Available implements containerCLI.
func (c execContainerCLI) Available() error {
	_, err := c.path()
	return err
}

// Run implements containerCLI.
func (c execContainerCLI) Run(ctx context.Context, args []string, io containerIO) (int, error) {
	bin, err := c.path()
	if err != nil {
		return 0, err
	}
	cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // fixed tool, arguments built by the driver
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	var code int
	if io.TTY {
		code, err = runContainerTTY(cmd, io)
	} else {
		code, err = runContainerPipes(cmd, io)
	}
	if ctx.Err() != nil {
		return code, ctx.Err()
	}
	return code, err
}

func runContainerPipes(cmd *exec.Cmd, io containerIO) (int, error) {
	cmd.Stdin = io.Stdin
	cmd.Stdout = io.Stdout
	cmd.Stderr = io.Stderr
	return exitCodeOf(cmd.Run())
}

// exitCodeOf turns the result of a finished command into an exit code. A
// process killed by a signal reports 128 plus the signal, like a shell.
func exitCodeOf(err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), nil
		}
		return ee.ExitCode(), nil
	}
	return 0, err
}
