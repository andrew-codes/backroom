package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
)

// saveFake saves a running VM to disk and starts it again from there, the way
// a driver with backend.StateSaver does.
type saveFake struct {
	*snapFake
	saveErr  error
	startErr error
	started  []string
}

func newSaveFake() *saveFake {
	f := &saveFake{snapFake: newSnapFake()}
	f.vms["demo"] = backend.StateRunning
	return f
}

func (f *saveFake) SaveState(_ context.Context, id string) error {
	if f.saveErr != nil {
		return f.saveErr
	}
	if st := f.vms[id]; st != backend.StateRunning && st != backend.StatePaused && st != backend.StateSaved {
		return fmt.Errorf("vm %q is not running", id)
	}
	f.vms[id] = backend.StateSaved
	return nil
}

func (f *saveFake) Start(_ context.Context, id string) error {
	f.started = append(f.started, id)
	if f.startErr != nil {
		return f.startErr
	}
	f.vms[id] = backend.StateRunning
	return nil
}

func (f *saveFake) Resume(_ context.Context, id string) error {
	if f.vms[id] == backend.StateSaved {
		return fmt.Errorf("%w: %q", backend.ErrSaved, id)
	}
	f.vms[id] = backend.StateRunning
	return nil
}

func (f *saveFake) stoppedOrErr(id string) error {
	if f.vms[id] == backend.StateSaved {
		return fmt.Errorf("%w: %q", backend.ErrSaved, id)
	}
	return f.snapFake.stoppedOrErr(id)
}

func (f *saveFake) Snapshot(ctx context.Context, id, name string) (backend.Snapshot, error) {
	if err := f.stoppedOrErr(id); err != nil {
		return backend.Snapshot{}, err
	}
	return f.snapFake.Snapshot(ctx, id, name)
}

func (f *saveFake) deps(t *testing.T) Deps {
	t.Helper()
	d := f.snapFake.deps(t)
	d.Backend = func() (backend.Backend, error) { return f, nil }
	return d
}

func (f *saveFake) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return execWith(t, f.deps(t), args...)
}

func TestPauseSaveAndResumeFromSavedState(t *testing.T) {
	f := newSaveFake()
	if code, out, errText := f.run(t, "pause", "--save", "demo"); code != ExitOK || out != "demo: saved\n" || errText != "" {
		t.Fatalf("pause --save: code=%d out=%q err=%q", code, out, errText)
	}
	if code, out, _ := f.run(t, "-o", "json", "status", "demo"); code != ExitOK || !strings.Contains(out, `"state": "saved"`) {
		t.Errorf("status: %d %q", code, out)
	}
	if code, out, _ := f.run(t, "ls"); code != ExitOK || !strings.Contains(out, "saved") {
		t.Errorf("ls: %d %q", code, out)
	}
	// resume of a saved VM starts it from its saved state; it does not call Resume.
	if code, out, errText := f.run(t, "resume", "demo"); code != ExitOK || out != "demo: running\n" || errText != "" {
		t.Fatalf("resume: code=%d out=%q err=%q", code, out, errText)
	}
	if len(f.started) != 1 || f.started[0] != "demo" {
		t.Errorf("starts = %v", f.started)
	}
	// resume of a running VM still goes through Resume.
	if code, _, _ := f.run(t, "resume", "demo"); code != ExitOK || len(f.started) != 1 {
		t.Errorf("resume of a running VM started it again: %v", f.started)
	}
}

func TestPauseWithoutSaveStillPausesInMemory(t *testing.T) {
	f := newSaveFake()
	f.vms["demo"] = backend.StateRunning
	pf := &pauseFake{fakeBackend: f.fakeBackend}
	d := f.deps(t)
	d.Backend = func() (backend.Backend, error) { return pf, nil }
	if code, out, _ := execWith(t, d, "pause", "demo"); code != ExitOK || out != "demo: paused\n" {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestPauseSaveOnADriverThatCannotIsNotSupported(t *testing.T) {
	f := newPauseFake() // a driver without backend.StateSaver
	code, _, errText := f.run(t, "-o", "json", "pause", "--save", "demo")
	var body errorBody
	if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != "not_supported" || !strings.Contains(body.Error.Message, "cannot save a VM to disk") {
		t.Fatalf("code=%d err=%q", code, errText)
	}
	if f.vms["demo"] != backend.StateRunning {
		t.Error("a refused save must leave the VM alone")
	}
}

func TestSavedErrorCodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{"saved", fmt.Errorf("%w: %q", backend.ErrSaved, "demo"), "saved"},
		{"stale", fmt.Errorf("%w: %q: disk changed", backend.ErrSavedStale, "demo"), "saved_stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSaveFake()
			f.vms["demo"] = backend.StateSaved
			f.startErr = tc.err
			code, _, errText := f.run(t, "-o", "json", "resume", "demo")
			var body errorBody
			if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != tc.code {
				t.Fatalf("code=%d err=%q, want %q", code, errText, tc.code)
			}
			if f.vms["demo"] != backend.StateSaved {
				t.Error("a refused start leaves the VM saved")
			}
		})
	}
	if !errors.Is(fmt.Errorf("%w", backend.ErrSavedStale), backend.ErrSavedStale) {
		t.Fatal("sanity")
	}
}

func TestUpFreshDiscardsSavedStateBeforeStarting(t *testing.T) {
	f := newSaveFake()
	f.vms["demo"] = backend.StateSaved
	cfg := writeConfig(t, validYAML) // names the VM demo
	f.startErr = fmt.Errorf("%w: %q: disk changed", backend.ErrSavedStale, "demo")

	// Plain up refuses: the stale state is not discarded behind the user's back.
	if code, _, errText := f.run(t, "--config", cfg, "up"); code != ExitError || !strings.Contains(errText, "disk changed") {
		t.Fatalf("plain up: code=%d err=%q", code, errText)
	}
	if len(f.stopped) != 0 {
		t.Fatal("up must not discard saved state on its own")
	}

	// up --fresh stops (discards) first, then boots.
	f.startErr = nil
	if code, out, errText := f.run(t, "--config", cfg, "up", "--fresh"); code != ExitOK || out != "demo: running\n" || errText != "" {
		t.Fatalf("up --fresh: code=%d out=%q err=%q", code, out, errText)
	}
	if len(f.stopped) != 1 || f.stopped[0] != "demo" {
		t.Errorf("stops = %v", f.stopped)
	}

	// The same for an existing VM named on the command line, and harmless on a VM that is not saved.
	f.vms["branch"] = backend.StateSaved
	if code, out, _ := f.run(t, "up", "--fresh", "branch"); code != ExitOK || out != "branch: running\n" || len(f.stopped) != 2 {
		t.Errorf("up --fresh branch: code=%d out=%q stops=%v", code, out, f.stopped)
	}
	f.vms["other"] = backend.StateStopped
	if code, _, _ := f.run(t, "up", "--fresh", "other"); code != ExitOK || len(f.stopped) != 2 {
		t.Errorf("--fresh on a stopped VM stopped it: %v", f.stopped)
	}
}

func TestSnapshotOfASavedVMNeedsStopWhichDiscards(t *testing.T) {
	f := newSaveFake()
	f.vms["demo"] = backend.StateSaved
	code, _, errText := f.run(t, "snapshot", "create", "s1", "demo")
	if code != ExitError || !strings.Contains(errText, "saved to disk") || !strings.Contains(errText, "--stop to discard the saved memory") {
		t.Fatalf("without --stop: code=%d err=%q", code, errText)
	}
	if code, out, errText := f.run(t, "snapshot", "create", "--stop", "s1", "demo"); code != ExitOK || out != "demo: snapshot s1 created\n" {
		t.Fatalf("with --stop: code=%d out=%q err=%q", code, out, errText)
	}
	if len(f.stopped) != 1 {
		t.Errorf("stops = %v", f.stopped)
	}
}
