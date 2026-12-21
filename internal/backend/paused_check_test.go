//go:build linux || darwin

package backend

import (
	"context"
	"testing"

	"github.com/andrew-codes/backroom/internal/agent"
)

// A command started before `backroom pause` outlives the pause only when the
// guest client of its driver can tell that the VM is paused (decision 0060).
func TestGuestClientsOfDriversThatPauseKnowAPausedVM(t *testing.T) {
	type pauser interface {
		Pause(context.Context, string) error
		Resume(context.Context, string) error
	}
	for name, start := range map[string]func(*testing.T) (pauser, agent.Client){
		"qemu": func(t *testing.T) (pauser, agent.Client) {
			b := newTestBackend(t)
			dir := runningQEMU(t, b, "vm1")
			serveQMP(t, dir, &inputQMP{})
			return b, b.agentClient(dir, false)
		},
		"vz": func(t *testing.T) (pauser, agent.Client) {
			v, _ := fixture(t, true)
			if _, err := v.Create(t.Context(), spec("vm1")); err != nil {
				t.Fatal(err)
			}
			if err := v.Start(t.Context(), "vm1"); err != nil {
				t.Fatal(err)
			}
			return v, v.agent("vm1")
		},
		"firecracker": func(t *testing.T) (pauser, agent.Client) {
			r := newFCRig(t)
			fcMustCreate(t, r, fcSpec(t, "vm1", goodBundle(t)))
			if err := r.Start(t.Context(), "vm1"); err != nil {
				t.Fatal(err)
			}
			return r, r.client(r.vmDir("vm1"))
		},
		"hyperv": func(t *testing.T) (pauser, agent.Client) {
			b, _ := newTestHyperV(t, agentDial)
			if _, err := b.Create(t.Context(), hvSpec(t, "vm1")); err != nil {
				t.Fatal(err)
			}
			if err := b.Start(t.Context(), "vm1"); err != nil {
				t.Fatal(err)
			}
			return b, b.agentClient("vm1")
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			b, c := start(t)
			if c.Paused == nil {
				t.Fatal("the client cannot tell a paused VM")
			}
			if c.Paused(ctx) {
				t.Error("a running VM counts as paused")
			}
			if err := b.Pause(ctx, "vm1"); err != nil {
				t.Fatal(err)
			}
			if !c.Paused(ctx) {
				t.Error("a paused VM does not count as paused")
			}
			if err := b.Resume(ctx, "vm1"); err != nil {
				t.Fatal(err)
			}
			if c.Paused(ctx) {
				t.Error("a resumed VM still counts as paused")
			}
		})
	}
}
