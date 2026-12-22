package backend

import (
	"context"
	"fmt"

	"github.com/andrew-codes/backroom/internal/vzctl"
)

// Pause freezes the guest through Virtualization.framework's pause: the CPUs
// stop and the host process keeps the guest's memory. The host process, not the
// driver, owns the machine, so the request goes over its control socket.
func (v *vz) Pause(_ context.Context, id string) error { return v.setPaused(id, vzctl.OpPause) }

// Resume continues a paused guest, then sets the clock of a Linux guest.
func (v *vz) Resume(ctx context.Context, id string) error {
	paused := v.paused(id)
	if err := v.setPaused(id, vzctl.OpResume); err != nil || !paused {
		return err
	}
	// The guest runs either way, so an unreadable spec does not fail the resume.
	if sp, err := v.store.LoadSpec(id); err == nil {
		stepPausedGuestClock(ctx, v.agent(id), sp.Name, vzGuestOS(sp))
	}
	return nil
}

func (v *vz) setPaused(id, op string) error {
	if err := v.running(id); err != nil {
		return err
	}
	resp, err := v.call(id, vzctl.Request{Op: op})
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	return resp.Err()
}

// paused reports whether the host process says the guest is paused. A host
// that does not answer is not treated as paused.
func (v *vz) paused(id string) bool {
	resp, err := v.call(id, vzctl.Request{Op: vzctl.OpStatus})
	return err == nil && resp.OK && resp.State == string(StatePaused)
}

// active is running plus not paused: what an operation needs when it talks to
// the guest.
func (v *vz) active(id string) error {
	if err := v.running(id); err != nil {
		return err
	}
	if v.paused(id) {
		return pausedErr(id)
	}
	return nil
}
