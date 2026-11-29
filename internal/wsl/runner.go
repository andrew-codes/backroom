package wsl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
)

// ExecRunner runs the wsl.exe found on PATH.
type ExecRunner struct {
	// Exe overrides the binary; the default is wsl.exe.
	Exe string
}

var _ Runner = ExecRunner{}

func (r ExecRunner) exe() (string, error) {
	if r.Exe != "" {
		return r.Exe, nil
	}
	p, err := exec.LookPath("wsl.exe")
	if err != nil {
		return "", errors.New("wsl.exe not found on PATH; the wsl2 driver needs Windows Subsystem for Linux (`wsl --install`)")
	}
	return p, nil
}

// env adds extra to the process environment, and asks wsl.exe for UTF-8
// output where it can.
func env(extra map[string]string) []string {
	out := append(os.Environ(), "WSL_UTF8=1")
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}

// Output implements Runner.
func (r ExecRunner) Output(ctx context.Context, args []string) ([]byte, error) {
	exe, err := r.exe()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, exe, args...) //nolint:gosec // fixed binary, arguments built by this package
	cmd.Env = env(nil)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return out.Bytes(), cerr
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return out.Bytes(), &ExitError{Code: ee.ExitCode()}
		}
		return out.Bytes(), err
	}
	return out.Bytes(), nil
}

// Stream implements Runner.
func (r ExecRunner) Stream(ctx context.Context, args []string, extra map[string]string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	exe, err := r.exe()
	if err != nil {
		return 0, err
	}
	cmd := exec.CommandContext(ctx, exe, args...) //nolint:gosec // fixed binary, arguments built by this package
	cmd.Env = env(extra)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	err = cmd.Run()
	if cerr := ctx.Err(); cerr != nil {
		return 0, cerr
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &ee):
		return ee.ExitCode(), nil
	}
	return 0, err
}

// Spawn implements Runner.
func (r ExecRunner) Spawn(_ context.Context, args []string) (int, error) {
	exe, err := r.exe()
	if err != nil {
		return 0, err
	}
	cmd := exec.Command(exe, args...) //nolint:gosec // fixed binary, arguments built by this package; not tied to a context, it must outlive the caller
	cmd.Env = env(nil)
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start wsl.exe: %w", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	return pid, nil
}
