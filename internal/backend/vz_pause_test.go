//go:build !windows

package backend

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
)

func TestVZPauseAndResume(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	if _, err := v.Create(ctx, spec("p1")); err != nil {
		t.Fatal(err)
	}
	if err := v.Pause(ctx, "p1"); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("pause of a stopped vm: %v", err)
	}
	if err := v.Start(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if err := v.Pause(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if st, err := v.Status(ctx, "p1"); err != nil || st.State != StatePaused {
		t.Fatalf("status after pause = %v, %v", st.State, err)
	}
	// Repeating is harmless.
	if err := v.Pause(ctx, "p1"); err != nil {
		t.Errorf("second pause: %v", err)
	}
	if _, err := v.Exec(ctx, "p1", ExecRequest{Command: []string{"true"}}); !errors.Is(err, ErrPaused) {
		t.Errorf("exec while paused: %v, want ErrPaused", err)
	}
	if _, err := v.ExecStream(ctx, "p1", ExecRequest{Command: []string{"true"}}, nil, nil); !errors.Is(err, ErrPaused) {
		t.Errorf("exec stream while paused: %v, want ErrPaused", err)
	}
	if err := v.Input(ctx, "p1", InputEvent{Kind: "key", Keys: "a"}); !errors.Is(err, ErrPaused) {
		t.Errorf("input while paused: %v, want ErrPaused", err)
	}
	if err := v.Start(ctx, "p1"); !errors.Is(err, ErrPaused) {
		t.Errorf("start while paused: %v, want ErrPaused", err)
	}

	if err := v.Resume(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if err := v.Resume(ctx, "p1"); err != nil {
		t.Errorf("second resume: %v", err)
	}
	if st, err := v.Status(ctx, "p1"); err != nil || st.State != StateRunning {
		t.Fatalf("status after resume = %v, %v", st.State, err)
	}
	if _, err := v.Exec(ctx, "p1", ExecRequest{Command: []string{"true"}}); errors.Is(err, ErrPaused) {
		t.Errorf("exec after resume: %v", err)
	}
	// A paused guest can still be stopped.
	if err := v.Pause(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if err := v.Stop(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
}

func TestVZPauseUnknownVM(t *testing.T) {
	v, _ := fixture(t, true)
	for _, fn := range []func(context.Context, string) error{v.Pause, v.Resume} {
		if err := fn(context.Background(), "ghost"); !errors.Is(err, ErrNotFound) {
			t.Errorf("unknown vm: %v, want ErrNotFound", err)
		}
	}
}

func TestVZDisplay(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	sp := spec("d1")
	sp.Config.Display = config.Display{Width: 1280, Height: 720, Scale: 1}
	if _, err := v.Create(ctx, sp); err != nil {
		t.Fatal(err)
	}
	got, err := v.store.LoadSpec("d1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Width != 1280 || got.Height != 720 || got.PPI != 72 {
		t.Errorf("spec display = %dx%d@%d, want 1280x720@72", got.Width, got.Height, got.PPI)
	}

	// Without a display section the earlier defaults stay.
	if _, err := v.Create(ctx, spec("d2")); err != nil {
		t.Fatal(err)
	}
	if got, _ = v.store.LoadSpec("d2"); got.Width != 1920 || got.Height != 1080 || got.PPI != 144 {
		t.Errorf("default display = %dx%d@%d, want 1920x1080@144", got.Width, got.Height, got.PPI)
	}

	// Scale alone keeps the default size.
	sp = spec("d3")
	sp.Config.Display = config.Display{Scale: 2}
	if _, err := v.Create(ctx, sp); err != nil {
		t.Fatal(err)
	}
	if got, _ = v.store.LoadSpec("d3"); got.Width != 1920 || got.PPI != 144 {
		t.Errorf("scale 2 display = %dx%d@%d", got.Width, got.Height, got.PPI)
	}
}
