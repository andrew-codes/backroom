//go:build linux || darwin

package backend

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/qemu"
)

// resolveMounts turns the definition's mounts into absolute host directories.
func resolveMounts(in []config.Mount) ([]vmMount, error) {
	var out []vmMount
	for _, m := range in {
		abs, err := filepath.Abs(m.Source)
		if err != nil {
			return nil, err
		}
		out = append(out, vmMount{Source: abs, Target: m.Target, ReadOnly: m.ReadOnly})
	}
	return out, nil
}

// setup does what the definition asks for once the guest agent answers: mount
// the shares on every boot, then run the provision steps on the first boot
// only. Steps run in order and the first failure ends the run and fails Start,
// which stops the VM. The next Start runs every step again from the first, so
// steps should be safe to repeat.
func (b *qemuBackend) setup(ctx context.Context, rec *vmRecord, dir string, client agent.Client) error {
	for i, mt := range rec.Mounts {
		opts := "trans=virtio,version=9p2000.L,msize=524288"
		if err := client.Mount(ctx, qemu.ShareTag(i), mt.Target, "9p", opts, mt.ReadOnly); err != nil {
			return fmt.Errorf("mount %s on %s: %w", mt.Source, mt.Target, err)
		}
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

// provisionCommand is the guest command line that runs a step's script: the
// POSIX shell on Linux, PowerShell on Windows.
func provisionCommand(guestOS, script string) []string {
	if guestOS == image.OSWindows {
		return []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script}
	}
	return []string{"/bin/sh", "-c", script}
}

func runProvisionStep(ctx context.Context, client agent.Client, guestOS string, step config.Provision) error {
	if step.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(step.Timeout))
		defer cancel()
	}
	resp, err := client.Exec(ctx, provisionCommand(guestOS, step.Run), step.Env, "", "")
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
