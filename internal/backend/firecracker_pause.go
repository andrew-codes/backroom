//go:build linux || darwin

package backend

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/andrew-codes/backroom/internal/firecracker"
)

// Pause freezes the microVM with the Firecracker API (PATCH /vm, state Paused):
// the vCPUs stop and the firecracker process keeps the guest's memory. The state
// is recorded in vm.json, which is how exec, cp and up know to refuse while the
// VM is paused (decision 0029).
func (b *firecrackerBackend) Pause(ctx context.Context, id string) error {
	return b.setPaused(ctx, id, true)
}

// Resume continues a paused microVM (PATCH /vm, state Resumed).
func (b *firecrackerBackend) Resume(ctx context.Context, id string) error {
	return b.setPaused(ctx, id, false)
}

func (b *firecrackerBackend) setPaused(ctx context.Context, id string, pause bool) error {
	rec, dir, err := b.running(id)
	if err != nil {
		return err
	}
	want := StateRunning
	if pause {
		want = StatePaused
	}
	// Send the request even when the record already says it is done: both are
	// safe to repeat on the monitor.
	if err := firecracker.NewClient(filepath.Join(dir, "api.sock")).SetPaused(ctx, pause); err != nil {
		return fmt.Errorf("vm %q: %w", id, err)
	}
	if rec.State == want {
		return nil
	}
	rec.State = want
	return b.save(dir, rec)
}
