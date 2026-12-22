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

// A Linux guest's clock stands still while it is paused, as on qemu, so resume
// sets it. The agent answers the clock command with a failure, which warns.
func TestVZResumeSetsTheClockOfAPausedLinuxGuest(t *testing.T) {
	ctx := context.Background()
	failingClockCommand(t)
	warns := clockWarnings(t)
	v, _ := fixture(t, true)
	dir := bundle(t, directManifest, map[string]string{"vmlinux": "K", "initrd.img": "I"})
	if _, err := v.Create(ctx, linuxSpec("lx", dir)); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "lx"); err != nil {
		t.Fatal(err)
	}
	if err := v.Pause(ctx, "lx"); err != nil {
		t.Fatal(err)
	}
	for _, resume := range []string{"paused", "already running"} {
		if err := v.Resume(ctx, "lx"); err != nil {
			t.Fatalf("a clock that cannot be set must not fail the resume: %v", err)
		}
		if len(*warns) != 1 || !strings.Contains((*warns)[0], "lx") || !strings.Contains((*warns)[0], "no permission") {
			t.Errorf("after the resume of a guest that was %s: warnings %v, want the one clock step's", resume, *warns)
		}
	}
}

// A macOS guest has no clock command, so resume leaves its clock alone and does
// not wait for its agent (decision 0072). Waiting on a guest whose agent does not
// answer would hold the resume for 5 seconds and warn.
func TestVZResumeLeavesAMacOSGuestClockAlone(t *testing.T) {
	ctx := context.Background()
	realClockCommand(t)
	warns := clockWarnings(t)
	v, _ := fixture(t, false)
	if _, err := v.Create(ctx, spec("mac")); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "mac"); err != nil {
		t.Fatal(err)
	}
	if err := v.Pause(ctx, "mac"); err != nil {
		t.Fatal(err)
	}
	if err := v.Resume(ctx, "mac"); err != nil {
		t.Fatal(err)
	}
	if len(*warns) != 0 {
		t.Errorf("the resume of a macOS guest tried to set its clock: %v", *warns)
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
