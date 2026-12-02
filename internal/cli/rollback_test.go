package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
)

func TestUpRollsBackACreatedVMWhenStartFailsBeforeBoot(t *testing.T) {
	f := newRunFake()
	f.startErr = errors.New("qemu-system-x86_64 not found on PATH")
	cfg := writeConfig(t, validYAML)

	code, _, errText := execWith(t, f.deps(t), "-c", cfg, "up")
	if code != ExitError || !strings.Contains(errText, "not found on PATH") {
		t.Fatalf("code=%d err=%q", code, errText)
	}
	if !strings.Contains(errText, "removed demo") {
		t.Errorf("stderr should say the VM was removed: %q", errText)
	}
	if len(f.vms) != 0 || len(f.deleted) != 1 {
		t.Fatalf("vms=%v deleted=%v, want nothing left", f.vms, f.deleted)
	}
}

func TestUpKeepsACreatedVMWhenTheGuestBooted(t *testing.T) {
	f := newRunFake()
	f.startErr = backend.Booted(errors.New("guest did not become ready"))
	cfg := writeConfig(t, validYAML)

	code, _, errText := execWith(t, f.deps(t), "-c", cfg, "up")
	if code != ExitError || !strings.Contains(errText, "did not become ready") {
		t.Fatalf("code=%d err=%q", code, errText)
	}
	if _, ok := f.vms["demo"]; !ok || len(f.deleted) != 0 {
		t.Fatalf("a booted guest stays for debugging: vms=%v deleted=%v", f.vms, f.deleted)
	}
}

func TestUpKeepsARunningVMEvenOnAnUnmarkedFailure(t *testing.T) {
	f := newRunFake()
	f.startErr = errors.New("odd failure")
	f.vms["demo"] = backend.StateCreated
	cfg := writeConfig(t, validYAML)
	// The VM exists already: up must not create it and must not delete it.
	code, _, _ := execWith(t, f.deps(t), "-c", cfg, "up")
	if code != ExitError || f.vms["demo"] != backend.StateCreated || len(f.deleted) != 0 || len(f.created) != 0 {
		t.Fatalf("pre-existing VM touched: code=%d vms=%v deleted=%v created=%d", code, f.vms, f.deleted, len(f.created))
	}

	// A created VM that Status reports running is never removed.
	g := &runningAfterFailFake{runFake: newRunFake()}
	g.startErr = errors.New("odd failure")
	gd := g.deps(t)
	gd.Backend = func() (backend.Backend, error) { return g, nil }
	if code, _, _ := execWith(t, gd, "-c", cfg, "up"); code != ExitError || len(g.deleted) != 0 || g.vms["demo"] != backend.StateRunning {
		t.Fatalf("running VM removed: code=%d vms=%v deleted=%v", code, g.vms, g.deleted)
	}
}

// runningAfterFailFake leaves the VM running when Start fails.
type runningAfterFailFake struct{ *runFake }

func (f *runningAfterFailFake) Start(ctx context.Context, id string) error {
	err := f.runFake.Start(ctx, id)
	f.vms[id] = backend.StateRunning
	return err
}

func TestUpNamedVMIsNeverRolledBack(t *testing.T) {
	f := newRunFake()
	f.startErr = errors.New("boom")
	f.vms["branch"] = backend.StateStopped
	code, _, _ := execWith(t, f.deps(t), "up", "branch")
	if code != ExitError || f.vms["branch"] != backend.StateStopped || len(f.deleted) != 0 {
		t.Fatalf("code=%d vms=%v deleted=%v", code, f.vms, f.deleted)
	}
}

func TestUpRollbackDeleteFailureKeepsTheStartError(t *testing.T) {
	f := newRunFake()
	f.startErr = errors.New("port in use")
	f.deleteErr = errors.New("stuck")
	cfg := writeConfig(t, validYAML)
	code, _, errText := execWith(t, f.deps(t), "-c", cfg, "up")
	if code != ExitError || !strings.Contains(errText, "port in use") || !strings.Contains(errText, "backroom down demo") {
		t.Fatalf("code=%d err=%q", code, errText)
	}
}

func TestRunKeepStillRollsBackAPreBootFailure(t *testing.T) {
	fixedSuffix(t)
	cfg := writeConfig(t, validYAML)

	f := newRunFake()
	f.startErr = errors.New("port in use")
	code, _, errText := execWith(t, f.deps(t), "-c", cfg, "run", "--keep", "true")
	if code != ExitError || !strings.Contains(errText, "port in use") || strings.Contains(errText, "kept ") || len(f.vms) != 0 {
		t.Fatalf("code=%d err=%q vms=%v", code, errText, f.vms)
	}

	// A guest that booted is kept with --keep.
	f = newRunFake()
	f.startErr = backend.Booted(errors.New("agent never answered"))
	code, _, errText = execWith(t, f.deps(t), "-c", cfg, "run", "--keep", "true")
	if code != ExitError || !strings.Contains(errText, "kept demo-run-abc123") || len(f.vms) != 1 {
		t.Fatalf("booted + keep: code=%d err=%q vms=%v", code, errText, f.vms)
	}
}

func TestBootedMarker(t *testing.T) {
	base := errors.New("x")
	if backend.GuestBooted(base) || backend.Booted(nil) != nil {
		t.Fatal("unmarked and nil")
	}
	e := backend.Booted(base)
	if !backend.GuestBooted(e) || !errors.Is(e, base) || e.Error() != "x" || !errors.Is(backend.Booted(e), e) {
		t.Fatal("marker must wrap, keep the text, and be idempotent")
	}
}
