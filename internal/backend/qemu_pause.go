//go:build linux || darwin

package backend

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/qemu"
)

// Pause freezes the guest with the QMP stop command: the vCPUs halt and the
// qemu process keeps the guest's memory, so Resume continues where it left off.
// The state is recorded in vm.json, which is how exec, cp and up know to refuse
// while the VM is paused.
func (b *qemuBackend) Pause(ctx context.Context, id string) error {
	return b.setPaused(ctx, id, true)
}

// Resume continues a paused guest with the QMP cont command, then sets the clock
// of a Windows guest.
func (b *qemuBackend) Resume(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if err := b.setPaused(ctx, id, false); err != nil || rec.State != StatePaused {
		return err
	}
	// The guest runs either way, so an unreadable image does not fail the resume.
	if manifest, err := image.LoadManifest(rec.ImagePath); err == nil {
		stepPausedGuestClock(ctx, b.agentClient(dir, usesCOM(manifest)), id, manifest.GuestOS())
	}
	return nil
}

func (b *qemuBackend) setPaused(ctx context.Context, id string, pause bool) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if _, running := b.livePID(dir); !running {
		return b.notRunning(id, dir)
	}
	cmd, want := "cont", StateRunning
	if pause {
		cmd, want = "stop", StatePaused
	}
	// Send the command even when the record already says it is done: a pause
	// by another tool leaves the record behind, and both commands are idempotent.
	q, err := qemu.DialQMP(ctx, filepath.Join(dir, "qmp.sock"))
	if err != nil {
		return err
	}
	defer func() { _ = q.Close() }()
	if _, err := q.Execute(cmd, nil); err != nil {
		return err
	}
	if rec.State == want {
		return nil
	}
	rec.State = want
	return b.save(dir, rec)
}

// pausedAgentWait is how long the agent of a guest that was only paused may take
// to answer before its clock is left alone. A command that was running when the
// guest was paused still holds the agent channel, for as long as it runs.
var pausedAgentWait = 5 * time.Second

// stepPausedGuestClock is stepGuestClock for a Windows guest that was paused in
// memory and runs again. Its clock does not count the pause, so it is behind by
// the length of it.
func stepPausedGuestClock(ctx context.Context, c agent.Client, vm, guestOS string) {
	if guestOS != image.OSWindows {
		return
	}
	if err := c.WaitReady(ctx, pausedAgentWait); err != nil {
		guestClockWarn(fmt.Sprintf("%s: could not set the guest clock after the pause, so it runs behind real time until the guest corrects it (a command still running in the guest keeps the agent busy): %v", vm, err))
		return
	}
	stepGuestClock(ctx, c, vm, guestOS)
}
