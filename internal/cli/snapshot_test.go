package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/image"
)

// snapFake adds snapshot support to the in-memory backend.
type snapFake struct {
	*fakeBackend
	snaps   map[string][]backend.Snapshot
	stopped []string
	cloned  [][2]string
}

func newSnapFake() *snapFake {
	return &snapFake{fakeBackend: newFake(), snaps: map[string][]backend.Snapshot{}}
}

func (f *snapFake) deps(t *testing.T) Deps {
	t.Helper()
	d := f.fakeBackend.deps(t, image.Store{Root: t.TempDir()})
	d.Backend = func() (backend.Backend, error) { return f, nil }
	return d
}

func (f *snapFake) Stop(_ context.Context, id string) error {
	f.stopped = append(f.stopped, id)
	f.vms[id] = backend.StateStopped
	return nil
}

func (f *snapFake) stoppedOrErr(id string) error {
	st, ok := f.vms[id]
	if !ok {
		return fmt.Errorf("%w: %q", backend.ErrNotFound, id)
	}
	if st != backend.StateStopped && st != backend.StateCreated {
		return fmt.Errorf("%w: %q must be stopped first", backend.ErrRunning, id)
	}
	return nil
}

func (f *snapFake) Snapshot(_ context.Context, id, name string) (backend.Snapshot, error) {
	if err := f.stoppedOrErr(id); err != nil {
		return backend.Snapshot{}, err
	}
	for _, s := range f.snaps[id] {
		if s.Name == name {
			return backend.Snapshot{}, backend.ErrSnapshotExists
		}
	}
	s := backend.Snapshot{ID: name, Name: name, Created: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	f.snaps[id] = append(f.snaps[id], s)
	return s, nil
}

func (f *snapFake) Snapshots(_ context.Context, id string) ([]backend.Snapshot, error) {
	if _, ok := f.vms[id]; !ok {
		return nil, backend.ErrNotFound
	}
	return f.snaps[id], nil
}

func (f *snapFake) Restore(_ context.Context, id, name string) error {
	if err := f.stoppedOrErr(id); err != nil {
		return err
	}
	for _, s := range f.snaps[id] {
		if s.Name == name {
			return nil
		}
	}
	return backend.ErrSnapshotNotFound
}

func (f *snapFake) DeleteSnapshot(_ context.Context, id, name string) error {
	for i, s := range f.snaps[id] {
		if s.Name == name {
			f.snaps[id] = append(f.snaps[id][:i], f.snaps[id][i+1:]...)
			return nil
		}
	}
	return backend.ErrSnapshotNotFound
}

func (f *snapFake) Clone(_ context.Context, id, name string) (backend.VM, error) {
	if err := f.stoppedOrErr(id); err != nil {
		return backend.VM{}, err
	}
	if _, ok := f.vms[name]; ok {
		return backend.VM{}, backend.ErrExists
	}
	f.vms[name] = backend.StateCreated
	f.cloned = append(f.cloned, [2]string{id, name})
	return backend.VM{ID: name, Name: name}, nil
}

func TestSnapshotCommands(t *testing.T) {
	f := newSnapFake()
	f.vms["web"] = backend.StateStopped
	d := f.deps(t)

	code, out, errText := execWith(t, d, "snapshot", "create", "clean", "web")
	if code != ExitOK || out != "web: snapshot clean created\n" {
		t.Fatalf("create: %d %q %q", code, out, errText)
	}
	code, out, _ = execWith(t, d, "-o", "json", "snapshot", "create", "two", "web")
	var created struct {
		VM       string
		Snapshot backend.Snapshot
	}
	if code != ExitOK || json.Unmarshal([]byte(out), &created) != nil || created.VM != "web" || created.Snapshot.Name != "two" {
		t.Fatalf("create json: %d %q", code, out)
	}

	code, out, _ = execWith(t, d, "snapshot", "ls", "web")
	if code != ExitOK || !strings.Contains(out, "NAME") || !strings.Contains(out, "clean") || !strings.Contains(out, "two") {
		t.Errorf("ls: %d %q", code, out)
	}
	code, out, _ = execWith(t, d, "-o", "json", "snapshot", "ls", "web")
	var list struct{ Snapshots []backend.Snapshot }
	if code != ExitOK || json.Unmarshal([]byte(out), &list) != nil || len(list.Snapshots) != 2 {
		t.Errorf("ls json: %d %q", code, out)
	}

	code, out, _ = execWith(t, d, "restore", "clean", "web")
	if code != ExitOK || out != "web: restored to snapshot clean\n" {
		t.Errorf("restore: %d %q", code, out)
	}
	code, out, _ = execWith(t, d, "-o", "json", "restore", "clean", "web")
	if code != ExitOK || !strings.Contains(out, `"restored": true`) {
		t.Errorf("restore json: %d %q", code, out)
	}

	code, out, _ = execWith(t, d, "snapshot", "rm", "clean", "web")
	if code != ExitOK || out != "web: snapshot clean deleted\n" {
		t.Errorf("rm: %d %q", code, out)
	}
	code, out, _ = execWith(t, d, "-o", "json", "snapshot", "rm", "two", "web")
	if code != ExitOK || !strings.Contains(out, `"deleted": true`) {
		t.Errorf("rm json: %d %q", code, out)
	}
	code, _, errText = execWith(t, d, "-o", "json", "snapshot", "rm", "two", "web")
	var body errorBody
	if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != codeNotFound {
		t.Errorf("rm unknown: %d %q", code, errText)
	}
}

func TestSnapshotDuplicateAndUnknown(t *testing.T) {
	f := newSnapFake()
	f.vms["web"] = backend.StateStopped
	d := f.deps(t)
	execWith(t, d, "snapshot", "create", "s", "web")
	code, _, errText := execWith(t, d, "-o", "json", "snapshot", "create", "s", "web")
	var body errorBody
	if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != codeExists {
		t.Errorf("duplicate: %d %q", code, errText)
	}
	code, _, errText = execWith(t, d, "-o", "json", "restore", "nope", "web")
	if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != codeNotFound {
		t.Errorf("restore unknown: %d %q", code, errText)
	}
	code, _, errText = execWith(t, d, "snapshot", "ls", "ghost")
	if code != ExitError || !strings.Contains(errText, "not found") {
		t.Errorf("ls unknown vm: %d %q", code, errText)
	}
}

// Intent: the error that asks for --stop names a step that works, on a paused
// VM too. Drivers refuse a paused VM like a running one (decision 0029), and utm
// reports a guest paused in UTM's own window as unknown.
func TestUnstoppedVMNeedsStop(t *testing.T) {
	for _, state := range []backend.State{backend.StateRunning, backend.StatePaused, backend.StateUnknown} {
		for _, tc := range []struct {
			args []string
			out  string
		}{
			{[]string{"snapshot", "create", "fresh", "web"}, "web: snapshot fresh created\n"},
			{[]string{"restore", "s", "web"}, "web: restored to snapshot s\n"},
			{[]string{"branch", "kid", "web"}, "kid: branched from web\n"},
		} {
			f := newSnapFake()
			f.vms["web"] = state
			f.snaps["web"] = []backend.Snapshot{{Name: "s"}}
			d := f.deps(t)

			code, _, errText := execWith(t, d, append([]string{"-o", "json"}, tc.args...)...)
			var body errorBody
			if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != codeRunning ||
				!strings.Contains(body.Error.Message, "--stop") || len(f.stopped) != 0 {
				t.Errorf("%s: %v without --stop: %d %q (stopped %v)", state, tc.args, code, errText, f.stopped)
			}

			code, out, errText := execWith(t, d, append(append([]string{}, tc.args...), "--stop")...)
			if code != ExitOK || out != tc.out || len(f.stopped) != 1 || f.stopped[0] != "web" {
				t.Errorf("%s: %v --stop: %d %q %q (stopped %v)", state, tc.args, code, out, errText, f.stopped)
			}
		}
	}
}

func TestStopFlagLeavesStoppedVMAlone(t *testing.T) {
	f := newSnapFake()
	f.vms["web"] = backend.StateStopped
	d := f.deps(t)
	if code, _, e := execWith(t, d, "snapshot", "create", "s", "web", "--stop"); code != ExitOK || len(f.stopped) != 0 {
		t.Errorf("code %d %q stopped %v", code, e, f.stopped)
	}
	if code, _, _ := execWith(t, d, "snapshot", "create", "s2", "ghost", "--stop"); code != ExitError {
		t.Errorf("unknown vm with --stop: %d", code)
	}
}

func TestBranchCommand(t *testing.T) {
	f := newSnapFake()
	f.vms["web"] = backend.StateStopped
	d := f.deps(t)
	code, out, errText := execWith(t, d, "branch", "kid", "web")
	if code != ExitOK || out != "kid: branched from web\n" || len(f.cloned) != 1 || f.cloned[0] != [2]string{"web", "kid"} {
		t.Fatalf("branch: %d %q %q %v", code, out, errText, f.cloned)
	}
	code, out, _ = execWith(t, d, "-o", "json", "branch", "kid2", "web")
	var res struct {
		VM     backend.VM
		Source string
	}
	if code != ExitOK || json.Unmarshal([]byte(out), &res) != nil || res.VM.Name != "kid2" || res.Source != "web" {
		t.Errorf("branch json: %d %q", code, out)
	}
	code, _, errText = execWith(t, d, "-o", "json", "branch", "kid", "web")
	var body errorBody
	if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != codeExists {
		t.Errorf("duplicate branch: %d %q", code, errText)
	}
}

func TestSnapshotDefaultsToConfigVM(t *testing.T) {
	f := newSnapFake()
	f.vms["demo"] = backend.StateStopped // validYAML names the VM demo
	cfg := writeConfig(t, validYAML)
	d := f.deps(t)
	if code, out, e := execWith(t, d, "--config", cfg, "snapshot", "create", "s"); code != ExitOK || !strings.HasPrefix(out, "demo:") {
		t.Errorf("create: %d %q %q", code, out, e)
	}
	if code, out, e := execWith(t, d, "--config", cfg, "restore", "s"); code != ExitOK || !strings.HasPrefix(out, "demo:") {
		t.Errorf("restore: %d %q %q", code, out, e)
	}
	if code, _, e := execWith(t, d, "--config", cfg, "branch", "kid"); code != ExitOK || f.cloned[0][0] != "demo" {
		t.Errorf("branch: %d %q %v", code, e, f.cloned)
	}
	if code, out, e := execWith(t, d, "--config", cfg, "snapshot", "ls"); code != ExitOK || !strings.Contains(out, "s") {
		t.Errorf("ls: %d %q %q", code, out, e)
	}
	if code, _, _ := execWith(t, d, "--config", cfg, "snapshot", "rm", "s"); code != ExitOK {
		t.Error("rm")
	}
}

func TestUpStartsExistingVMByName(t *testing.T) {
	f := newSnapFake()
	f.vms["kid"] = backend.StateStopped
	d := f.deps(t)
	// No definition file is needed, and nothing is created.
	code, out, errText := execWith(t, d, "--config", "/nonexistent/backroom.yaml", "up", "kid")
	if code != ExitOK || out != "kid: running\n" || len(f.created) != 0 {
		t.Fatalf("up kid: %d %q %q", code, out, errText)
	}
	code, _, errText = execWith(t, d, "-o", "json", "up", "ghost")
	var body errorBody
	if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != codeNotFound || len(f.created) != 0 {
		t.Errorf("up ghost: %d %q", code, errText)
	}
}

// With no VM argument and no definition file there is nothing to name, so
// every verb fails instead of guessing a target.
func TestSnapshotVerbsNeedAVMName(t *testing.T) {
	for _, args := range [][]string{
		{"snapshot", "create", "s"},
		{"snapshot", "ls"},
		{"snapshot", "rm", "s"},
		{"restore", "s"},
		{"branch", "kid"},
	} {
		f := newSnapFake()
		d := f.deps(t)
		code, _, errText := execWith(t, d, append([]string{"--config", "/nonexistent/backroom.yaml"}, args...)...)
		if code != ExitError || errText == "" || len(f.cloned) != 0 {
			t.Errorf("%v: %d %q", args, code, errText)
		}
	}
}

// Backend failures on an unknown VM surface as not-found from every verb.
func TestSnapshotVerbsUnknownVM(t *testing.T) {
	for _, args := range [][]string{
		{"snapshot", "create", "s", "ghost"},
		{"snapshot", "rm", "s", "ghost"},
		{"restore", "s", "ghost"},
		{"branch", "kid", "ghost"},
	} {
		d := newSnapFake().deps(t)
		code, _, errText := execWith(t, d, append([]string{"-o", "json"}, args...)...)
		var body errorBody
		if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != codeNotFound {
			t.Errorf("%v: %d %q", args, code, errText)
		}
	}
}

func TestStopFlagUnknownVM(t *testing.T) {
	for _, args := range [][]string{
		{"restore", "s", "ghost", "--stop"},
		{"branch", "kid", "ghost", "--stop"},
	} {
		d := newSnapFake().deps(t)
		if code, _, e := execWith(t, d, args...); code != ExitError {
			t.Errorf("%v: %d %q", args, code, e)
		}
	}
}
