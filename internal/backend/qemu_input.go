//go:build linux || darwin

package backend

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/andrew-codes/backroom/internal/input"
	"github.com/andrew-codes/backroom/internal/qemu"
)

// typePause separates typed characters so a polling USB keyboard sees each one.
var typePause = 30 * time.Millisecond

// Input sends keyboard or pointer input to the guest through QMP. QEMU
// delivers it to the guest's virtual keyboard and tablet, so the host's
// focus, keyboard and cursor are never involved.
func (b *qemuBackend) Input(ctx context.Context, id string, ev InputEvent) error {
	if err := validateInput(ev); err != nil {
		return err
	}
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if _, running := b.livePID(dir); !running {
		return fmt.Errorf("vm %q is not running", id)
	}
	if rec.State == StatePaused {
		return pausedErr(id)
	}
	q, err := qemu.DialQMP(ctx, filepath.Join(dir, "qmp.sock"))
	if err != nil {
		return err
	}
	defer func() { _ = q.Close() }()
	switch ev.Kind {
	case input.KindKey:
		return qemu.SendKeySpec(q, ev.Keys)
	case input.KindType:
		return qemu.SendText(q, ev.Keys, typePause)
	}
	w, h, err := displaySize(q, dir)
	if err != nil {
		return err
	}
	button := ""
	if ev.Kind == input.KindClick {
		button = ev.Button
		if button == "" {
			button = input.ButtonLeft
		}
	}
	return qemu.SendPointer(q, ev.X, ev.Y, w, h, button)
}

// displaySize reads the guest display size from a screendump header.
func displaySize(q qemu.Executor, dir string) (w, h int, err error) {
	ppm := filepath.Join(dir, "size.ppm")
	defer func() { _ = os.Remove(ppm) }()
	if _, err := q.Execute("screendump", map[string]any{"filename": ppm}); err != nil {
		return 0, 0, err
	}
	f, err := os.Open(ppm) //nolint:gosec // inside the vm dir
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = f.Close() }()
	return qemu.PPMSize(f)
}
