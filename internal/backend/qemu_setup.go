//go:build linux || darwin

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
	"github.com/andrew-codes/backroom/internal/qemu"
)

// resolveMounts turns the definition's mounts into absolute host directories,
// expanding $VAR in each source from the host environment.
func resolveMounts(in []config.Mount) ([]vmMount, error) {
	var out []vmMount
	for _, m := range in {
		abs, err := m.ResolveSource()
		if err != nil {
			return nil, err
		}
		out = append(out, vmMount{Source: abs, Target: m.Target, Mode: m.Mode, ReadOnly: m.ReadOnly, Owner: m.Owner})
	}
	return out, nil
}

// checkMounts rejects mounts the guest cannot take, so the mistake shows at
// create. A Linux guest takes shares and copies at paths below /. A Windows
// guest has no virtio-9p driver in the image, so it takes copies only, at a
// drive path or a path below /, and cannot chown them.
func checkMounts(guestOS string, mounts []config.Mount) error {
	windows := guestOS == image.OSWindows
	for i, m := range mounts {
		switch {
		case windows && m.Mode != config.MountCopy:
			return fmt.Errorf("mounts[%d]: a share mount needs a Linux guest, Windows has no virtio-9p driver in the image; use mode: copy", i)
		case windows && m.Owner != "":
			return fmt.Errorf("mounts[%d]: owner is not supported on a Windows guest", i)
		case !windows && config.IsWindowsPath(m.Target):
			return fmt.Errorf("mounts[%d]: target %q is a Windows path, but the guest is %s", i, m.Target, guestOS)
		}
	}
	return nil
}

// setup does what the definition asks for once the guest agent answers: mount
// the shares on every boot, then run the provision steps on the first boot
// only. Steps run in order and the first failure ends the run and fails Start,
// which stops the VM. The next Start runs every step again from the first, so
// steps should be safe to repeat.
func (b *qemuBackend) setup(ctx context.Context, rec *vmRecord, dir string, client agent.Client) error {
	for i, mt := range rec.Mounts {
		if mt.isCopy() {
			continue
		}
		opts := "trans=virtio,version=9p2000.L,msize=524288"
		if err := client.Mount(ctx, qemu.ShareTag(i), mt.Target, "9p", opts, mt.ReadOnly); err != nil {
			return fmt.Errorf("mount %s on %s: %w", mt.Source, mt.Target, err)
		}
	}
	if err := b.copyMounts(ctx, rec, dir, client); err != nil {
		return err
	}
	if rec.Provisioned || len(rec.Provision) == 0 {
		return nil
	}
	manifest, err := image.LoadManifest(rec.ImagePath)
	if err != nil {
		return err
	}
	for _, step := range rec.Provision {
		if err := runProvisionStep(ctx, client, manifest.GuestOS(), step); err != nil {
			return err
		}
	}
	rec.Provisioned = true
	return b.save(dir, rec)
}

// copyMounts copies each copy-mode mount into the guest on the first boot
// only, before the provision steps so they can use the files. The tree lands
// in the target directory, merged with whatever the image has there. A failure
// fails Start; nothing is recorded, so the next Start copies again.
func (b *qemuBackend) copyMounts(ctx context.Context, rec *vmRecord, dir string, client agent.Client) error {
	if rec.Copied {
		return nil
	}
	var guestOS string
	copied := false
	for _, mt := range rec.Mounts {
		if !mt.isCopy() {
			continue
		}
		if !copied {
			manifest, err := image.LoadManifest(rec.ImagePath)
			if err != nil {
				return err
			}
			guestOS = manifest.GuestOS()
		}
		copied = true
		if err := copyMount(ctx, client, guestOS, mt); err != nil {
			return fmt.Errorf("copy %s to %s: %w", mt.Source, mt.Target, err)
		}
	}
	if !copied {
		return nil
	}
	rec.Copied = true
	return b.save(dir, rec)
}

// copyMount puts one host directory at the mount's target and, when the mount
// names an owner, hands the copied tree to that account.
func copyMount(ctx context.Context, client agent.Client, guestOS string, mt vmMount) error {
	windows := guestOS == image.OSWindows
	target := mt.Target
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
	if err := client.PutAs(ctx, mt.Source, parent, name); err != nil {
		return err
	}
	if mt.Owner == "" {
		return nil
	}
	if err := guestRun(ctx, client, []string{"chown", "-R", "--", mt.Owner, target}); err != nil {
		return fmt.Errorf("make %s the owner of %s: %w", mt.Owner, mt.Target, err)
	}
	return nil
}

// mkdirCommand creates dir and its parents, and succeeds when it exists.
func mkdirCommand(windows bool, dir string) []string {
	if !windows {
		return []string{"mkdir", "-p", dir}
	}
	quoted := "'" + strings.ReplaceAll(dir, "'", "''") + "'"
	return []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command",
		"$ErrorActionPreference = 'Stop'; New-Item -ItemType Directory -Force -LiteralPath " + quoted + " | Out-Null"}
}

// guestRun runs a command in the guest and turns a failure into an error that
// carries the command and the tail of its output.
func guestRun(ctx context.Context, client agent.Client, cmd []string) error {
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

func runProvisionStep(ctx context.Context, client agent.Client, guestOS string, step config.Provision) error {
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
		if ctx.Err() != nil && step.Timeout > 0 {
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
