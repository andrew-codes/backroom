// Package hostcmd runs the command line tools of a desktop hypervisor
// (VBoxManage, vmrun) behind a Runner interface, so the drivers' logic is
// tested against a fake that records the exact command lines.
package hostcmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Runner runs one command and returns its standard output. A failing command
// returns an *Error.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Error is a command that did not succeed. Output holds what it printed, which
// is where these tools say what went wrong.
type Error struct {
	Cmd    string
	Args   []string
	Output string
	Err    error
}

// Error implements error.
func (e *Error) Error() string {
	msg := fmt.Sprintf("%s %s: %v", e.Cmd, strings.Join(e.Args, " "), e.Err)
	if out := strings.TrimSpace(e.Output); out != "" {
		msg += ": " + out
	}
	return msg
}

// Unwrap returns the underlying error.
func (e *Error) Unwrap() error { return e.Err }

// Output returns the printed text of err when it is an *Error, else "".
func Output(err error) string {
	var ce *Error
	if errors.As(err, &ce) {
		return ce.Output
	}
	return ""
}

// ExecRunner runs commands on the host.
type ExecRunner struct{}

var _ Runner = ExecRunner{}

// Run implements Runner. The caller's environment is passed through.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // the tool name comes from Find and the arguments from the driver
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return stdout.Bytes(), ctx.Err()
		}
		return stdout.Bytes(), &Error{Cmd: name, Args: args, Output: stdout.String() + stderr.String(), Err: err}
	}
	return stdout.Bytes(), nil
}

// Finder is the part of the host that Find needs.
type Finder struct {
	LookPath func(string) (string, error)
	Exists   func(string) bool
	Getenv   func(string) string
}

// Find locates a tool: the path in the environment variable env when set,
// then PATH, then each of the usual install locations. Desktop hypervisors do
// not always put their tools on PATH (vmrun on macOS and Windows, VBoxManage
// on Windows).
func (f Finder) Find(env, name string, installed []string) (string, error) {
	if p := f.Getenv(env); p != "" {
		if !f.Exists(p) {
			return "", fmt.Errorf("%s=%s does not exist", env, p)
		}
		return p, nil
	}
	if p, err := f.LookPath(name); err == nil {
		return p, nil
	}
	for _, p := range installed {
		if f.Exists(p) {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s not found on PATH or in %s; install it or set %s", name, strings.Join(installed, ", "), env)
}
