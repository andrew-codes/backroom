package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
)

// probeBackend answers the ready probe from a script of results.
type probeBackend struct {
	*fakeBackend
	results []probeResult
	calls   int
	graces  []time.Duration
	// skipSecrets records SkipSecrets of every probe attempt.
	skipSecrets []bool
}

type probeResult struct {
	code   int
	stderr string
	err    error
	hang   bool
}

func (p *probeBackend) Exec(ctx context.Context, _ string, req backend.ExecRequest) (backend.ExecResult, error) {
	p.skipSecrets = append(p.skipSecrets, req.SkipSecrets)
	r := probeResult{}
	if p.calls < len(p.results) {
		r = p.results[p.calls]
	} else if len(p.results) > 0 {
		r = p.results[len(p.results)-1]
	}
	p.calls++
	if r.hang {
		<-ctx.Done()
		return backend.ExecResult{}, ctx.Err()
	}
	return backend.ExecResult{ExitCode: r.code, Stderr: []byte(r.stderr)}, r.err
}

func (p *probeBackend) StopGraceful(_ context.Context, id string, grace time.Duration) error {
	p.graces = append(p.graces, grace)
	return nil
}

func noSleep(t *testing.T) *[]time.Duration {
	t.Helper()
	var slept []time.Duration
	old := readySleep
	readySleep = func(ctx context.Context, d time.Duration) error {
		slept = append(slept, d)
		return ctx.Err()
	}
	t.Cleanup(func() { readySleep = old })
	return &slept
}

const readyYAML = validYAML + "ready: {command: [check], interval: 3s, timeout: 50ms, retries: 3}\n"

func upDeps(t *testing.T, p backend.Backend) Deps {
	t.Helper()
	store := image.Store{Root: t.TempDir()}
	if _, err := store.ImportFile(context.Background(), bundle(t), "base", "latest", ""); err != nil {
		t.Fatal(err)
	}
	return Deps{
		Backend: func() (backend.Backend, error) { return p, nil },
		Images:  func() (image.Store, error) { return store, nil },
	}
}

func TestUpWaitRunsProbeUntilReady(t *testing.T) {
	slept := noSleep(t)
	p := &probeBackend{fakeBackend: newFake(), results: []probeResult{{code: 1, stderr: "booting"}, {err: errors.New("agent hiccup")}, {}}}
	d := upDeps(t, p)
	cfg := writeConfig(t, readyYAML)

	code, out, errText := execWith(t, d, "--config", cfg, "up", "--wait")
	if code != ExitOK || !strings.Contains(out, "ready after 3 attempt(s)") || p.calls != 3 {
		t.Fatalf("code=%d out=%q err=%q calls=%d", code, out, errText, p.calls)
	}
	if len(*slept) != 2 || (*slept)[0] != 3*time.Second {
		t.Errorf("slept %v, want the configured interval twice", *slept)
	}

	// JSON carries the status plus the ready result.
	p.calls = 0
	code, out, _ = execWith(t, d, "--config", cfg, "-o", "json", "up", "--wait")
	var got map[string]any
	if code != ExitOK || json.Unmarshal([]byte(out), &got) != nil || got["ready"] != true || got["state"] != "running" || got["attempts"] != float64(3) {
		t.Errorf("json out=%q", out)
	}
}

func TestUpWaitWithoutProbeIsImmediatelyReady(t *testing.T) {
	p := &probeBackend{fakeBackend: newFake()}
	code, out, errText := execWith(t, upDeps(t, p), "--config", writeConfig(t, validYAML), "up", "--wait")
	if code != ExitOK || !strings.Contains(out, "demo: running, ready") || p.calls != 0 {
		t.Fatalf("code=%d out=%q err=%q calls=%d", code, out, errText, p.calls)
	}
}

func TestUpWithoutWaitSkipsProbe(t *testing.T) {
	p := &probeBackend{fakeBackend: newFake(), results: []probeResult{{code: 1}}}
	code, out, _ := execWith(t, upDeps(t, p), "--config", writeConfig(t, readyYAML), "up")
	if code != ExitOK || strings.Contains(out, "ready") || p.calls != 0 {
		t.Fatalf("code=%d out=%q calls=%d", code, out, p.calls)
	}
}

func TestUpWaitFailsWhenRetriesRunOut(t *testing.T) {
	noSleep(t)
	p := &probeBackend{fakeBackend: newFake(), results: []probeResult{{code: 3, stderr: "not yet"}}}
	code, _, errText := execWith(t, upDeps(t, p), "--config", writeConfig(t, readyYAML), "up", "--wait")
	if code != ExitError || p.calls != 3 {
		t.Fatalf("code=%d calls=%d err=%q", code, p.calls, errText)
	}
	for _, want := range []string{`vm "demo" was not ready`, `probe "check" failed 3 times`, "exit code 3: not yet"} {
		if !strings.Contains(errText, want) {
			t.Errorf("error lacks %q: %s", want, errText)
		}
	}
}

func TestUpWaitHungProbeTimesOutPerAttempt(t *testing.T) {
	noSleep(t)
	p := &probeBackend{fakeBackend: newFake(), results: []probeResult{{hang: true}}}
	code, _, errText := execWith(t, upDeps(t, p), "--config", writeConfig(t, readyYAML), "up", "--wait")
	if code != ExitError || p.calls != 3 || !strings.Contains(errText, "no answer within 50ms") {
		t.Fatalf("code=%d calls=%d err=%q", code, p.calls, errText)
	}
}

func TestWaitReadyStopsWhenContextEnds(t *testing.T) {
	p := &probeBackend{fakeBackend: newFake(), results: []probeResult{{code: 1}}}
	ctx, cancel := context.WithCancel(context.Background())
	old := readySleep
	readySleep = func(ctx context.Context, _ time.Duration) error { cancel(); return ctx.Err() }
	t.Cleanup(func() { readySleep = old })
	r := &config.Ready{Command: []string{"x"}, Interval: config.Duration(time.Second), Timeout: config.Duration(time.Second), Retries: 5}
	if _, err := waitReady(ctx, p, "demo", r); !errors.Is(err, context.Canceled) || p.calls != 1 {
		t.Errorf("err=%v calls=%d", err, p.calls)
	}
	// An already-ended context never reports success.
	p.results = []probeResult{{}}
	if _, err := waitReady(ctx, p, "demo", r); !errors.Is(err, context.Canceled) {
		t.Errorf("err=%v", err)
	}
}

func TestReadySleepHonoursContext(t *testing.T) {
	if err := readySleep(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := readySleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestDownHonoursStopTimeout(t *testing.T) {
	p := &probeBackend{fakeBackend: newFake()}
	p.vms["demo"] = backend.StateRunning
	d := upDeps(t, p)
	cfg := writeConfig(t, validYAML+"stop_timeout: 45s\n")

	if code, out, errText := execWith(t, d, "--config", cfg, "down"); code != ExitOK || !strings.Contains(out, "deleted") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errText)
	}
	if len(p.graces) != 1 || p.graces[0] != 45*time.Second {
		t.Errorf("graces = %v", p.graces)
	}

	// A named VM that is not the definition's gets no stop_timeout.
	p.vms["other"] = backend.StateRunning
	if code, _, errText := execWith(t, d, "--config", cfg, "down", "other"); code != ExitOK {
		t.Fatalf("code=%d err=%q", code, errText)
	}
	if len(p.graces) != 1 {
		t.Errorf("graces = %v, want none for another vm", p.graces)
	}

	// Without a definition file, down still works with a name.
	p.vms["demo"] = backend.StateRunning
	if code, _, errText := execWith(t, d, "--config", "/nonexistent/backroom.yaml", "down", "demo"); code != ExitOK {
		t.Fatalf("code=%d err=%q", code, errText)
	}
	if len(p.graces) != 1 {
		t.Errorf("graces = %v", p.graces)
	}
}

func TestDownStopTimeoutUnsupportedDriverFails(t *testing.T) {
	f := newFake()
	f.vms["demo"] = backend.StateRunning
	d := f.deps(t, image.Store{Root: t.TempDir()})
	code, _, errText := execWith(t, d, "--config", writeConfig(t, validYAML+"stop_timeout: 10s\n"), "down")
	if code != ExitNotImplemented || !strings.Contains(errText, "stop_timeout") {
		t.Fatalf("code=%d err=%q", code, errText)
	}
	if _, ok := f.vms["demo"]; !ok {
		t.Error("the VM must not be deleted when stop_timeout cannot be honoured")
	}
}

func TestUpWaitProbeSkipsSecrets(t *testing.T) {
	p := &probeBackend{fakeBackend: newFake()}
	cfg := writeConfig(t, readyYAML)
	if code, out, errText := execWith(t, upDeps(t, p), "--config", cfg, "up", "--wait"); code != ExitOK {
		t.Fatalf("code=%d out=%q err=%q", code, out, errText)
	}
	if len(p.skipSecrets) != 1 || !p.skipSecrets[0] {
		t.Errorf("probe must skip secrets, got %v", p.skipSecrets)
	}
}

func TestUpOnRunningVMIsIdempotent(t *testing.T) {
	p := &probeBackend{fakeBackend: newFake()}
	d := upDeps(t, p)
	cfg := writeConfig(t, readyYAML)
	if code, _, errText := execWith(t, d, "--config", cfg, "up"); code != ExitOK {
		t.Fatalf("first up: %d %q", code, errText)
	}
	code, out, errText := execWith(t, d, "--config", cfg, "up")
	if code != ExitOK || out != "demo: running (already running, left alone)\n" {
		t.Fatalf("second up: %d %q %q", code, out, errText)
	}
	code, out, _ = execWith(t, d, "--config", cfg, "up", "--wait")
	if code != ExitOK || !strings.Contains(out, "demo: running (already running, left alone), ready after 1 attempt(s)") {
		t.Fatalf("up --wait: %d %q", code, out)
	}
	code, out, _ = execWith(t, d, "--config", cfg, "-o", "json", "up")
	var got map[string]any
	if code != ExitOK || json.Unmarshal([]byte(out), &got) != nil || got["state"] != "running" {
		t.Errorf("json up: %d %q", code, out)
	}
	if code, out, _ = execWith(t, d, "--config", cfg, "up", "demo"); code != ExitOK || !strings.Contains(out, "already running") {
		t.Errorf("up by name: %d %q", code, out)
	}
}

// reconcileBackend is a fake backend that also restores host-side helpers.
type reconcileBackend struct {
	*probeBackend
	reconciled []string
	err        error
}

func (r *reconcileBackend) Reconcile(_ context.Context, id string) error {
	r.reconciled = append(r.reconciled, id)
	return r.err
}

// `up` on a running VM lets a driver with a host-side helper bring it back, so
// forwards that died with the host are restored by repeating it.
func TestUpOnRunningVMReconciles(t *testing.T) {
	r := &reconcileBackend{probeBackend: &probeBackend{fakeBackend: newFake()}}
	d := upDeps(t, r)
	cfg := writeConfig(t, readyYAML)
	if code, _, errText := execWith(t, d, "--config", cfg, "up"); code != ExitOK {
		t.Fatalf("first up: %d %q", code, errText)
	}
	if len(r.reconciled) != 0 {
		t.Fatalf("a fresh start must not reconcile: %v", r.reconciled)
	}
	if code, _, errText := execWith(t, d, "--config", cfg, "up"); code != ExitOK || len(r.reconciled) != 1 || r.reconciled[0] != "demo" {
		t.Fatalf("second up: %d %q reconciled=%v", code, errText, r.reconciled)
	}
	if code, _, _ := execWith(t, d, "--config", cfg, "up", "demo"); code != ExitOK || len(r.reconciled) != 2 {
		t.Errorf("up by name: reconciled=%v", r.reconciled)
	}
	r.err = errors.New("port forwards: address already in use")
	if code, _, errText := execWith(t, d, "--config", cfg, "up"); code == ExitOK || !strings.Contains(errText, "address already in use") {
		t.Errorf("a failed reconcile must fail up: %d %q", code, errText)
	}
}

// preflightBackend refuses every start in PreflightStart, like a full vz host.
type preflightBackend struct {
	*probeBackend
	err error
}

func (p *preflightBackend) PreflightStart(context.Context, backend.CreateSpec) error { return p.err }

// A start refused by the driver's preflight must not create the VM, and an
// existing created VM must still be started.
func TestUpRefusedByPreflightCreatesNothing(t *testing.T) {
	refused := errors.New("macOS guest limit reached")
	p := &preflightBackend{probeBackend: &probeBackend{fakeBackend: newFake()}, err: refused}
	d := upDeps(t, p)
	cfg := writeConfig(t, validYAML)
	code, _, errText := execWith(t, d, "--config", cfg, "up")
	if code != ExitError || !strings.Contains(errText, "guest limit reached") {
		t.Fatalf("code=%d err=%q", code, errText)
	}
	if len(p.created) != 0 || len(p.vms) != 0 {
		t.Fatalf("refused up left a VM: created=%v vms=%v", p.created, p.vms)
	}

	// The VM exists already (created earlier): up starts it, preflight is not consulted.
	p.vms["demo"] = backend.StateCreated
	if code, out, errText := execWith(t, d, "--config", cfg, "up"); code != ExitOK || !strings.Contains(out, "demo: running") {
		t.Fatalf("up on existing created vm: %d %q %q", code, out, errText)
	}
	if len(p.created) != 0 {
		t.Errorf("existing vm was recreated: %v", p.created)
	}
}
