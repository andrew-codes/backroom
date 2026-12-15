package backend

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
)

// Provision steps and copy mounts run through the guest agent, so every driver
// that reaches an agent shares this code: qemu (qemu_setup.go) and vz (vz_setup.go).

// guestClient is what provision steps and copy mounts need of the guest: run a
// command and put a tree in place. agent.Client is one; the wsl2 driver, which
// has no agent, supplies its own.
type guestClient interface {
	Exec(ctx context.Context, command []string, env map[string]string, dir, user string) (agent.Response, error)
	PutAs(ctx context.Context, hostPath, dir, name string) error
}

// copyToGuest puts one host directory at the mount's target and, when the mount
// names an owner, hands the copied tree to that account.
func copyToGuest(ctx context.Context, client guestClient, guestOS, source, mountTarget, owner string) error {
	windows := guestOS == image.OSWindows
	target := mountTarget
	if windows {
		target = strings.ReplaceAll(target, `\`, "/")
	}
	target = path.Clean(target)
	parent, name := path.Split(target)
	if name == "" || parent == "" {
		return errors.New("the target must be a directory below the root")
	}
	// PutAs needs the parent to exist, or the tree would land in it directly.
	if err := guestRun(ctx, client, mkdirCommand(windows, parent)); err != nil {
		return fmt.Errorf("create %s: %w", parent, err)
	}
	if err := client.PutAs(ctx, source, parent, name); err != nil {
		return err
	}
	if owner == "" {
		return nil
	}
	if err := guestRun(ctx, client, []string{"chown", "-R", "--", owner, target}); err != nil {
		return fmt.Errorf("make %s the owner of %s: %w", owner, mountTarget, err)
	}
	return nil
}

// mkdirCommand creates dir and its parents, and succeeds when it exists. On
// Windows it calls .NET's CreateDirectory, which takes the path literally:
// New-Item has no -LiteralPath parameter and -Path expands wildcards.
func mkdirCommand(windows bool, dir string) []string {
	if !windows {
		return []string{"mkdir", "-p", dir}
	}
	quoted := "'" + strings.ReplaceAll(dir, "'", "''") + "'"
	return []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command",
		"$ErrorActionPreference = 'Stop'; [void][System.IO.Directory]::CreateDirectory(" + quoted + ")"}
}

// guestRun runs a command in the guest and turns a failure into an error that
// carries the command and the tail of its output.
func guestRun(ctx context.Context, client guestClient, cmd []string) error {
	resp, err := client.Exec(ctx, cmd, nil, "", "")
	if err != nil {
		return err
	}
	if resp.ExitCode != 0 {
		return fmt.Errorf("%s failed with exit code %d\n%s", cmd[0], resp.ExitCode, stepOutput(resp))
	}
	return nil
}

// checkProvision rejects steps the guest cannot run, so the mistake shows at
// create and not at the first boot.
func checkProvision(guestOS string, steps []config.Provision) error {
	for _, s := range steps {
		if _, err := provisionCommand(guestOS, s.Shell, "x"); err != nil {
			return fmt.Errorf("provision step %q: %w", s.Name, err)
		}
		if s.User != "" && guestOS == image.OSWindows {
			return fmt.Errorf("provision step %q: user is not supported on a Windows guest", s.Name)
		}
	}
	return nil
}

// provisionCommand is the guest command line that runs a step's script with
// the named shell. An empty shell means sh on Linux and PowerShell on Windows.
// A shell the guest OS does not have is an error.
func provisionCommand(guestOS, shell, script string) ([]string, error) {
	windows := guestOS == image.OSWindows
	if shell == "" {
		shell = config.ShellSh
		if windows {
			shell = config.ShellPowerShell
		}
	}
	switch {
	case shell == config.ShellPowerShell && windows:
		return []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script}, nil
	case shell == config.ShellPowerShell:
		return []string{"pwsh", "-NoProfile", "-NonInteractive", "-Command", script}, nil
	case shell == config.ShellCmd && windows:
		return []string{"cmd.exe", "/D", "/C", script}, nil
	case shell == config.ShellSh && !windows:
		return []string{"/bin/sh", "-c", script}, nil
	case shell == config.ShellBash && !windows:
		return []string{"/bin/bash", "-c", script}, nil
	}
	return nil, fmt.Errorf("shell %q is not available on a %s guest", shell, guestOS)
}

func runProvisionStep(ctx context.Context, client guestClient, guestOS string, step config.Provision) error {
	parent := ctx
	if step.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(step.Timeout))
		defer cancel()
	}
	cmd, err := provisionCommand(guestOS, step.Shell, step.Run)
	if err != nil {
		return fmt.Errorf("provision step %q: %w", step.Name, err)
	}
	resp, err := client.Exec(ctx, cmd, step.Env, "", step.User)
	if err != nil {
		if step.Timeout > 0 && parent.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("provision step %q timed out after %s", step.Name, step.Timeout)
		}
		return fmt.Errorf("provision step %q: %w", step.Name, err)
	}
	if resp.ExitCode != 0 {
		return fmt.Errorf("provision step %q failed with exit code %d\n%s", step.Name, resp.ExitCode, stepOutput(resp))
	}
	return nil
}

// stepOutput is the tail of a failed step's output, for the error message.
func stepOutput(r agent.Response) string {
	out := strings.TrimSpace(string(r.Stderr))
	if o := strings.TrimSpace(string(r.Stdout)); o != "" {
		out = strings.TrimSpace(o + "\n" + out)
	}
	const maxOut = 2000
	if len(out) > maxOut {
		out = "..." + out[len(out)-maxOut:]
	}
	return out
}

// runProvision runs the steps in order and stops at the first failure.
func runProvision(ctx context.Context, client guestClient, guestOS string, steps []config.Provision) error {
	for _, step := range steps {
		if err := runProvisionStep(ctx, client, guestOS, step); err != nil {
			return err
		}
	}
	return nil
}
