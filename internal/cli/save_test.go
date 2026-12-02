package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/image"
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

func TestDownKeepSavesAndKeepsTheVM(t *testing.T) {
	for _, from := range []backend.State{backend.StateRunning, backend.StatePaused} {
		f := newSaveFake()
		f.vms["demo"] = from
		code, out, errText := f.run(t, "down", "--keep", "demo")
		if code != ExitOK || out != "demo: kept, saved\n" || errText != "" {
			t.Fatalf("%s: code=%d out=%q err=%q", from, code, out, errText)
		}
		if f.vms["demo"] != backend.StateSaved {
			t.Errorf("%s: state = %s, want saved and still present", from, f.vms["demo"])
		}
		if code, out, _ := f.run(t, "ls"); code != ExitOK || !strings.Contains(out, "demo") || !strings.Contains(out, "saved") {
			t.Errorf("ls after keep: %d %q", code, out)
		}
	}
}

func TestDownKeepJSONAndIdempotence(t *testing.T) {
	f := newSaveFake()
	var body struct {
		Name    string
		Deleted bool
		Kept    bool
		State   string
	}
	code, out, _ := f.run(t, "-o", "json", "down", "--keep", "demo")
	if code != ExitOK || json.Unmarshal([]byte(out), &body) != nil || body.Name != "demo" || body.Deleted || !body.Kept || body.State != "saved" {
		t.Fatalf("json: code=%d out=%q", code, out)
	}
	// Again: already saved, nothing to do, still kept.
	if code, out, _ := f.run(t, "down", "--keep", "demo"); code != ExitOK || out != "demo: kept, saved\n" {
		t.Errorf("repeat: code=%d out=%q", code, out)
	}
	// A stopped VM has nothing running to save and is left stopped.
	f.vms["idle"] = backend.StateStopped
	if code, out, _ := f.run(t, "down", "--keep", "idle"); code != ExitOK || out != "idle: kept, stopped\n" || f.vms["idle"] != backend.StateStopped {
		t.Errorf("stopped: code=%d out=%q state=%s", code, out, f.vms["idle"])
	}
}

func TestDownKeepSaveFailureLeavesTheVMRunning(t *testing.T) {
	f := newSaveFake()
	f.saveErr = errors.New("migration failed: mounted share")
	code, _, errText := f.run(t, "down", "--keep", "demo")
	if code != ExitError || !strings.Contains(errText, "migration failed") || f.vms["demo"] != backend.StateRunning {
		t.Fatalf("code=%d err=%q state=%s", code, errText, f.vms["demo"])
	}
}

func TestDownKeepOnADriverThatCannotIsNotSupported(t *testing.T) {
	f := newPauseFake() // a driver without backend.StateSaver
	code, _, errText := f.run(t, "-o", "json", "down", "--keep", "demo")
	var body errorBody
	if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != "not_supported" || !strings.Contains(body.Error.Message, "down --keep") {
		t.Fatalf("code=%d err=%q", code, errText)
	}
	if f.vms["demo"] != backend.StateRunning {
		t.Error("a refused keep must leave the VM alone")
	}
	if code, _, _ := f.run(t, "-o", "json", "down", "--keep", "nope"); code != ExitError {
		t.Errorf("unknown VM: code=%d", code)
	}
}

func TestKeptVMLifecycle(t *testing.T) {
	f := newSaveFake()
	cfg := writeConfig(t, validYAML) // names the VM demo
	if code, _, e := f.run(t, "down", "--keep", "demo"); code != ExitOK {
		t.Fatal(e)
	}
	// While kept the name is taken: a branch onto it is refused and says how to proceed.
	f.vms["src"] = backend.StateStopped
	code, _, errText := f.run(t, "-o", "json", "branch", "demo", "src")
	var body errorBody
	if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != "exists" ||
		!strings.Contains(body.Error.Message, "kept VM with saved state") || !strings.Contains(body.Error.Message, "backroom resume demo") {
		t.Fatalf("branch onto a kept name: code=%d err=%q", code, errText)
	}
	// up with that name resumes the kept VM instead of making another.
	if code, out, e := f.run(t, "--config", cfg, "up"); code != ExitOK || out != "demo: running\n" {
		t.Fatalf("up: code=%d out=%q err=%q", code, out, e)
	}
	if len(f.started) != 1 || len(f.stopped) != 0 {
		t.Errorf("started=%v stopped=%v: a resume is a start from the saved state, never a discard", f.started, f.stopped)
	}
	// A plain down deletes a kept VM.
	f.vms["demo"] = backend.StateSaved
	if code, out, _ := f.run(t, "down", "demo"); code != ExitOK || out != "demo: deleted\n" {
		t.Errorf("down: code=%d out=%q", code, out)
	}
	if _, ok := f.vms["demo"]; ok {
		t.Error("down must delete a kept VM")
	}
}

func TestDownKeepThroughRouterRefusesStoppedVMOnNonSavingDriver(t *testing.T) {
	plain := newPauseFake()
	plain.vms["idle"] = backend.StateStopped
	r, err := backend.NewRouter("qemu", map[string]backend.Factory{
		"qemu": func() (backend.Backend, error) { return plain, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	d := plain.deps(t, image.Store{Root: t.TempDir()})
	d.Backend = func() (backend.Backend, error) { return r, nil }
	for _, args := range [][]string{{"down", "--keep", "idle"}, {"down", "--keep", "demo"}} {
		code, _, errText := execWith(t, d, append([]string{"-o", "json"}, args...)...)
		var body errorBody
		if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != "not_supported" || !strings.Contains(body.Error.Message, "down --keep") {
			t.Fatalf("%v: code=%d err=%q", args, code, errText)
		}
	}
	if plain.vms["idle"] != backend.StateStopped || plain.vms["demo"] != backend.StateRunning {
		t.Error("a refused keep must leave the VMs alone")
	}
	code, _, errText := execWith(t, d, "pause", "--save", "demo")
	if code != ExitError || !strings.Contains(errText, "pause --save") {
		t.Errorf("pause --save through router: code=%d err=%q", code, errText)
	}
}
