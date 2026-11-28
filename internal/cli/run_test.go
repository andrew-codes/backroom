package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/image"
)

// runFake records the throwaway guest's lifecycle.
type runFake struct {
	*fakeBackend
	started, deleted []string
	execReq          backend.ExecRequest
	startErr         error
	deleteErr        error
	execErr          error
	block            chan struct{} // Exec waits for this or ctx
	inExec           chan struct{} // closed when Exec is entered
}

func newRunFake() *runFake {
	return &runFake{fakeBackend: newFake(), inExec: make(chan struct{})}
}

func (f *runFake) deps(t *testing.T) Deps {
	t.Helper()
	store := image.Store{Root: t.TempDir()}
	if _, err := store.ImportFile(context.Background(), bundle(t), "base", "latest", ""); err != nil {
		t.Fatal(err)
	}
	return Deps{
		Backend: func() (backend.Backend, error) { return f, nil },
		Images:  func() (image.Store, error) { return store, nil },
	}
}

func (f *runFake) Start(ctx context.Context, id string) error {
	if f.startErr != nil {
		return f.startErr
	}
	f.started = append(f.started, id)
	return f.fakeBackend.Start(ctx, id)
}

func (f *runFake) Delete(ctx context.Context, id string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, id)
	return f.fakeBackend.Delete(ctx, id)
}

func (f *runFake) ExecStream(ctx context.Context, _ string, req backend.ExecRequest, stdout, stderr io.Writer) (int, error) {
	f.execReq = req
	close(f.inExec)
	if f.block != nil {
		// Output produced before the interrupt is delivered with it.
		_, _ = stdout.Write(f.exec.Stdout)
		select {
		case <-f.block:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	if f.execErr != nil {
		return 0, f.execErr
	}
	_, _ = stdout.Write(f.exec.Stdout)
	_, _ = stderr.Write(f.exec.Stderr)
	return f.exec.ExitCode, nil
}

func fixedSuffix(t *testing.T) {
	t.Helper()
	old := runSuffix
	runSuffix = func() (string, error) { return "-run-abc123", nil }
	t.Cleanup(func() { runSuffix = old })
}

func TestRunPassesThroughAndCleansUp(t *testing.T) {
	fixedSuffix(t)
	f := newRunFake()
	f.exec = backend.ExecResult{ExitCode: 7, Stdout: []byte("out"), Stderr: []byte("err")}
	cfg := writeConfig(t, validYAML)

	code, out, errText := execWith(t, f.deps(t), "--config", cfg, "run", "--env", "A=1", "--dir", "/tmp", "--", "sh", "-c", "exit 7", "--flag")
	if code != 7 || out != "out" || errText != "err" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errText)
	}
	if len(f.created) != 1 || f.created[0].Config.Name != "demo-run-abc123" || f.created[0].ImagePath == "" {
		t.Fatalf("created = %+v", f.created)
	}
	if len(f.started) != 1 || len(f.deleted) != 1 || f.deleted[0] != "demo-run-abc123" || len(f.vms) != 0 {
		t.Fatalf("started=%v deleted=%v vms=%v", f.started, f.deleted, f.vms)
	}
	got := strings.Join(f.execReq.Command, " ")
	if got != "sh -c exit 7 --flag" || f.execReq.Dir != "/tmp" || f.execReq.Env["A"] != "1" {
		t.Fatalf("exec request = %+v", f.execReq)
	}
}

func TestRunJSONAndSuccess(t *testing.T) {
	fixedSuffix(t)
	f := newRunFake()
	f.exec = backend.ExecResult{Stdout: []byte("ok")}
	code, out, errText := execWith(t, f.deps(t), "-c", writeConfig(t, validYAML), "-o", "json", "run", "true")
	var res struct {
		Name     string `json:"name"`
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
	}
	if code != ExitOK || errText != "" || json.Unmarshal([]byte(out), &res) != nil || res.Name != "demo-run-abc123" || res.Stdout != "ok" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errText)
	}
	if len(f.deleted) != 1 {
		t.Fatalf("deleted = %v", f.deleted)
	}
}

func TestRunCleansUpOnFailures(t *testing.T) {
	fixedSuffix(t)
	cfg := writeConfig(t, validYAML)

	f := newRunFake()
	f.startErr = errors.New("boot failed")
	code, _, errText := execWith(t, f.deps(t), "-c", cfg, "run", "true")
	if code != ExitError || !strings.Contains(errText, "boot failed") || len(f.vms) != 0 {
		t.Fatalf("start failure: code=%d err=%q vms=%v", code, errText, f.vms)
	}

	f = newRunFake()
	f.execErr = errors.New("agent gone")
	code, _, errText = execWith(t, f.deps(t), "-c", cfg, "run", "true")
	if code != ExitError || !strings.Contains(errText, "agent gone") || len(f.deleted) != 1 {
		t.Fatalf("exec failure: code=%d err=%q deleted=%v", code, errText, f.deleted)
	}

	// No image in the store: creation fails and there is nothing to delete.
	f = newRunFake()
	d := f.deps(t)
	d.Images = func() (image.Store, error) { return image.Store{Root: t.TempDir()}, nil }
	code, _, errText = execWith(t, d, "-c", cfg, "run", "true")
	if code != ExitError || !strings.Contains(errText, "not found") || len(f.vms) != 0 {
		t.Fatalf("missing image: code=%d err=%q", code, errText)
	}
}

func TestRunCleanupFailure(t *testing.T) {
	fixedSuffix(t)
	cfg := writeConfig(t, validYAML)

	f := newRunFake()
	f.deleteErr = errors.New("stuck")
	code, _, errText := execWith(t, f.deps(t), "-c", cfg, "run", "true")
	if code != ExitError || !strings.Contains(errText, "stuck") || !strings.Contains(errText, "backroom down demo-run-abc123") {
		t.Fatalf("success + cleanup failure: code=%d err=%q", code, errText)
	}

	// A guest exit code wins; the cleanup failure is only a warning.
	f = newRunFake()
	f.deleteErr = errors.New("stuck")
	f.exec = backend.ExecResult{ExitCode: 4}
	code, _, errText = execWith(t, f.deps(t), "-c", cfg, "run", "false")
	if code != 4 || !strings.Contains(errText, "warning:") {
		t.Fatalf("exit + cleanup failure: code=%d err=%q", code, errText)
	}
}

func TestRunKeep(t *testing.T) {
	fixedSuffix(t)
	f := newRunFake()
	code, _, errText := execWith(t, f.deps(t), "-c", writeConfig(t, validYAML), "run", "--keep", "true")
	if code != ExitOK || len(f.deleted) != 0 || f.vms["demo-run-abc123"] != backend.StateRunning || !strings.Contains(errText, "kept demo-run-abc123") {
		t.Fatalf("code=%d err=%q vms=%v", code, errText, f.vms)
	}
}

func TestRunUsageErrors(t *testing.T) {
	f := newRunFake()
	cfg := writeConfig(t, validYAML)
	d := f.deps(t)
	for _, args := range [][]string{
		{"-c", cfg, "run"},
		{"-c", cfg, "run", "--"},
		{"-c", cfg, "run", "--env", "bad", "true"},
		{"-c", cfg + ".missing", "run", "true"},
	} {
		if code, _, _ := execWith(t, d, args...); code != ExitError {
			t.Fatalf("%v: code=%d", args, code)
		}
	}
	if len(f.created) != 0 {
		t.Fatalf("created = %+v", f.created)
	}
	d.Backend = func() (backend.Backend, error) { return nil, errors.New("no driver") }
	if code, _, errText := execWith(t, d, "-c", cfg, "run", "true"); code != ExitError || !strings.Contains(errText, "no driver") {
		t.Fatalf("code=%d err=%q", code, errText)
	}
}

func TestRunLongNameIsTrimmed(t *testing.T) {
	fixedSuffix(t)
	name := strings.Repeat("a", 62) + "b"
	f := newRunFake()
	cfg := writeConfig(t, "version: 1\nname: "+name+"\nimage: {name: base, tag: latest}\n")
	if code, _, errText := execWith(t, f.deps(t), "-c", cfg, "run", "true"); code != ExitOK {
		t.Fatalf("code=%d err=%q", code, errText)
	}
	got := f.created[0].Config.Name
	if len(got) > 63 || !strings.HasSuffix(got, "-run-abc123") {
		t.Fatalf("name = %q", got)
	}
}

func TestRunSuffixIsRandom(t *testing.T) {
	a, err := runSuffix()
	b, _ := runSuffix()
	if err != nil || a == b || len(a) != runSuffixLen {
		t.Fatalf("a=%q b=%q err=%v", a, b, err)
	}
}
