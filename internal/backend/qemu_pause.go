//go:build linux || darwin

package backend

import (
	"context"
	"path/filepath"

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

// Resume continues a paused guest with the QMP cont command, then sets the
// guest's clock. QEMU holds the guest's clock still from stop to cont, so the
// guest does not count the pause: a Linux guest paused for 20 seconds was 20
// seconds behind after cont (decision 0074).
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
