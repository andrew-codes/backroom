package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/image"
)

// pauseFake moves a VM between running and paused like a driver would.
type pauseFake struct {
	*fakeBackend
	err error
}

func (f *pauseFake) Pause(_ context.Context, id string) error {
	if f.err != nil {
		return f.err
	}
	if f.vms[id] != backend.StateRunning && f.vms[id] != backend.StatePaused {
		return fmt.Errorf("vm %q is not running", id)
	}
	f.vms[id] = backend.StatePaused
	return nil
}

func (f *pauseFake) Resume(_ context.Context, id string) error {
	if f.err != nil {
		return f.err
	}
	if f.vms[id] != backend.StateRunning && f.vms[id] != backend.StatePaused {
		return fmt.Errorf("vm %q is not running", id)
	}
	f.vms[id] = backend.StateRunning
	return nil
}

func newPauseFake() *pauseFake {
	f := &pauseFake{fakeBackend: newFake()}
	f.vms["demo"] = backend.StateRunning
	return f
}

func (f *pauseFake) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	d := f.deps(t, image.Store{Root: t.TempDir()})
	d.Backend = func() (backend.Backend, error) { return f, nil }
	return execWith(t, d, args...)
}

func TestPauseAndResumeVerbs(t *testing.T) {
	f := newPauseFake()
	if code, out, errText := f.run(t, "pause", "demo"); code != ExitOK || out != "demo: paused\n" || errText != "" {
		t.Fatalf("pause: code=%d out=%q err=%q", code, out, errText)
	}
	if f.vms["demo"] != backend.StatePaused {
		t.Errorf("state = %v", f.vms["demo"])
	}
	if code, out, _ := f.run(t, "ls"); code != ExitOK || !strings.Contains(out, "paused") {
		t.Errorf("ls: code=%d out=%q", code, out)
	}
	if code, out, errText := f.run(t, "resume", "demo"); code != ExitOK || out != "demo: running\n" || errText != "" {
		t.Fatalf("resume: code=%d out=%q err=%q", code, out, errText)
	}
}

func TestPauseVerbJSON(t *testing.T) {
	f := newPauseFake()
	code, out, _ := f.run(t, "-o", "json", "pause", "demo")
	var st backend.Status
	if code != ExitOK || json.Unmarshal([]byte(out), &st) != nil || st.State != backend.StatePaused || st.VM.Name != "demo" {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestPauseVerbDefaultsToTheDefinitionsName(t *testing.T) {
	f := newPauseFake()
	f.vms["other"] = backend.StateRunning
	cfg := writeConfig(t, validYAML) // names the VM demo
	if code, out, errText := f.run(t, "--config", cfg, "pause"); code != ExitOK || out != "demo: paused\n" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errText)
	}
	if f.vms["other"] != backend.StateRunning {
		t.Error("only the named VM may be paused")
	}
	if code, _, errText := f.run(t, "--config", cfg+".missing", "resume"); code != ExitError || errText == "" {
		t.Errorf("no definition and no name: code=%d err=%q", code, errText)
	}
}

func TestPauseVerbErrorCodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code string
		exit int
	}{
		{"not supported", fmt.Errorf("the x driver cannot pause: %w", backend.ErrNotSupported), "not_supported", ExitError},
		{"paused", fmt.Errorf("%w: %q", backend.ErrPaused, "demo"), "paused", ExitError},
		{"not implemented", backend.ErrNotImplemented, "not_implemented", ExitNotImplemented},
		{"not found", backend.ErrNotFound, "not_found", ExitError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPauseFake()
			f.err = tc.err
			code, _, errText := f.run(t, "-o", "json", "pause", "demo")
			var body errorBody
			if code != tc.exit || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != tc.code {
				t.Fatalf("code=%d err=%q, want exit %d and code %q", code, errText, tc.exit, tc.code)
			}
			if code, _, _ = f.run(t, "resume", "demo"); code != tc.exit {
				t.Errorf("resume exit = %d, want %d", code, tc.exit)
			}
		})
	}
}

func TestPauseVerbUnknownVM(t *testing.T) {
	f := newPauseFake()
	// The fake's Pause accepts only a running VM; Status fails first for a ghost.
	if code, _, errText := f.run(t, "pause", "ghost"); code != ExitError || !strings.Contains(errText, "ghost") {
		t.Errorf("code=%d err=%q", code, errText)
	}
}

func TestStubDriverPauseIsNotImplemented(t *testing.T) {
	f := newFake() // its Pause comes from the stub
	f.vms["demo"] = backend.StateRunning
	d := f.deps(t, image.Store{Root: t.TempDir()})
	if code, _, errText := execWith(t, d, "pause", "demo"); code != ExitNotImplemented || !strings.Contains(errText, "not implemented") {
		t.Errorf("code=%d err=%q", code, errText)
	}
}
