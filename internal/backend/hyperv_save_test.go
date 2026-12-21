package backend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/savedstate"
)

func startedHyperV(t *testing.T, name string) (*hypervBackend, *fakeHyperV) {
	t.Helper()
	b, ctl := newTestHyperV(t, agentDial)
	ctx := context.Background()
	if _, err := b.Create(ctx, hvSpec(t, name)); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, name); err != nil {
		t.Fatal(err)
	}
	return b, ctl
}

func TestHyperVSaveAndRestore(t *testing.T) {
	ctx := context.Background()
	b, ctl := startedHyperV(t, "web")
	if err := b.SaveState(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if ctl.state("web") != "Saved" || ctl.count("save web") != 1 {
		t.Fatalf("host state %q, calls %v", ctl.state("web"), ctl.calls)
	}
	st, err := b.Status(ctx, "web")
	if err != nil || st.State != StateSaved {
		t.Fatalf("status = %v, %v", st.State, err)
	}
	if got, _ := b.List(ctx); len(got) != 1 || got[0].State != StateSaved {
		t.Errorf("List = %+v", got)
	}
	m, ok, err := savedstate.Read(b.savedDir(b.vmDir("web")))
	if err != nil || !ok || m.Driver != "hyperv" || len(m.Files) != 2 {
		t.Fatalf("manifest %+v %v %v", m, ok, err)
	}
	// Saving again changes nothing.
	if err := b.SaveState(ctx, "web"); err != nil || ctl.count("save web") != 1 {
		t.Errorf("second save: %v calls %d", err, ctl.count("save web"))
	}
	// What needs a running guest, or changes the disk, says the VM is saved.
	if _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"true"}}); !errors.Is(err, ErrSaved) {
		t.Errorf("exec: %v", err)
	}
	if _, err := b.Screenshot(ctx, "web"); !errors.Is(err, ErrSaved) {
		t.Errorf("screenshot: %v", err)
	}
	if _, err := b.Snapshot(ctx, "web", "s"); !errors.Is(err, ErrSaved) {
		t.Errorf("snapshot: %v", err)
	}
	if err := b.Restore(ctx, "web", "s"); !errors.Is(err, ErrSaved) {
		t.Errorf("restore: %v", err)
	}
	if _, err := b.Clone(ctx, "web", "b"); !errors.Is(err, ErrSaved) {
		t.Errorf("clone: %v", err)
	}

	if err := b.Start(ctx, "web"); err != nil {
		t.Fatalf("start from saved state: %v", err)
	}
	if st, _ := b.Status(ctx, "web"); st.State != StateRunning {
		t.Errorf("state after restore = %v", st.State)
	}
	if savedstate.Has(b.savedDir(b.vmDir("web"))) {
		t.Error("the manifest must go once the guest runs again")
	}
	if ctl.count("discard web") != 0 {
		t.Error("a restore must not discard the state")
	}
}

func TestHyperVSaveOfAPausedVMAndRefusals(t *testing.T) {
	ctx := context.Background()
	b, ctl := startedHyperV(t, "web")
	if err := b.SaveState(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm: %v", err)
	}
	if err := b.Pause(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.SaveState(ctx, "web"); err != nil || ctl.state("web") != "Saved" {
		t.Fatalf("save of a paused vm: %v, host %q", err, ctl.state("web"))
	}
	if _, err := b.Create(ctx, hvSpec(t, "off")); err != nil {
		t.Fatal(err)
	}
	if err := b.SaveState(ctx, "off"); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("off vm: %v", err)
	}
	ctl.set("web", "")
	if err := b.SaveState(ctx, "web"); err == nil || !strings.Contains(err.Error(), "missing from Hyper-V") {
		t.Errorf("vm gone from hyper-v: %v", err)
	}
}

func TestHyperVSaveRefusesSharedFolders(t *testing.T) {
	ctx := context.Background()
	b, ctl := newTestHyperV(t, agentDial)
	sp := hvSpec(t, "web")
	sp.ImagePath = vhdxImage(t, `{"schema":1,"arch":"amd64","os":"linux","disk":"base.vhdx","disk_format":"vhdx"}`)
	sp.Config.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/work"}}
	if _, err := b.Create(ctx, sp); err != nil {
		t.Fatal(err)
	}
	ctl.set("web", "Running") // booted; the in-process guest agent cannot mount shares here
	err := b.SaveState(ctx, "web")
	if !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "shared folders") {
		t.Fatalf("got %v", err)
	}
	if ctl.count("save web") != 0 || ctl.state("web") != "Running" {
		t.Error("a refused save must leave the VM running")
	}
}

func TestHyperVStaleSavedStateIsRefused(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		change func(t *testing.T, b *hypervBackend, dir string)
		want   string
	}{
		"disk written": {func(t *testing.T, _ *hypervBackend, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "disk.vhdx"), []byte("different disk"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "disk.vhdx changed"},
		"base image replaced": {func(t *testing.T, b *hypervBackend, dir string) {
			rec, _, _ := b.load("web")
			future := time.Now().Add(time.Hour)
			if err := os.Chtimes(filepath.Join(rec.ImagePath, "base.vhdx"), future, future); err != nil {
				t.Fatal(err)
			}
		}, "base.vhdx changed"},
		"machine changed": {func(t *testing.T, b *hypervBackend, dir string) {
			rec, _, _ := b.load("web")
			rec.MemoryMiB *= 2
			if err := b.save(dir, rec); err != nil {
				t.Fatal(err)
			}
		}, "machine settings"},
		"manifest missing": {func(t *testing.T, b *hypervBackend, dir string) {
			if err := savedstate.Discard(b.savedDir(dir)); err != nil {
				t.Fatal(err)
			}
		}, "not saved by `backroom pause --save`"},
		"manifest damaged": {func(t *testing.T, b *hypervBackend, dir string) {
			if err := os.WriteFile(filepath.Join(b.savedDir(dir), savedstate.ManifestFile), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "unreadable"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			b, ctl := startedHyperV(t, "web")
			if err := b.SaveState(ctx, "web"); err != nil {
				t.Fatal(err)
			}
			dir := b.vmDir("web")
			c.change(t, b, dir)
			starts := ctl.count("start web")
			err := b.Start(ctx, "web")
			if !errors.Is(err, ErrSavedStale) || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "up --fresh web") {
				t.Fatalf("start = %v, want ErrSavedStale mentioning %q", err, c.want)
			}
			if ctl.count("start web") != starts || ctl.state("web") != "Saved" {
				t.Error("a stale state must not start the VM nor be discarded")
			}
			// Stop is the discard: the VM is Off afterwards and boots from its disk.
			if err := b.Stop(ctx, "web"); err != nil {
				t.Fatal(err)
			}
			if ctl.count("discard web") != 1 || ctl.state("web") != "Off" {
				t.Errorf("discard calls %d, host %q", ctl.count("discard web"), ctl.state("web"))
			}
			if err := b.Start(ctx, "web"); err != nil {
				t.Errorf("fresh start: %v", err)
			}
		})
	}
}

func TestHyperVSaveFailureAndRecordingFailure(t *testing.T) {
	ctx := context.Background()
	b, ctl := startedHyperV(t, "web")
	ctl.setFail("save", errors.New("not enough disk space"))
	if err := b.SaveState(ctx, "web"); err == nil || !strings.Contains(err.Error(), "not enough disk space") {
		t.Fatalf("got %v", err)
	}
	if ctl.state("web") != "Running" || savedstate.Has(b.savedDir(b.vmDir("web"))) {
		t.Error("a failed Save-VM leaves the VM running with no manifest")
	}
	ctl.setFail("save", nil)

	// A manifest that cannot be written discards the Hyper-V state again, so no
	// Saved VM is left that nothing can vouch for.
	if err := os.WriteFile(b.savedDir(b.vmDir("web")), []byte("a file where the directory goes"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := b.SaveState(ctx, "web")
	if err == nil || !strings.Contains(err.Error(), "could not be recorded") {
		t.Fatalf("got %v", err)
	}
	if ctl.count("discard web") != 1 || ctl.state("web") != "Off" {
		t.Errorf("discard calls %d, host %q", ctl.count("discard web"), ctl.state("web"))
	}
}

func TestHyperVRestoreFailureKeepsTheSavedState(t *testing.T) {
	ctx := context.Background()
	b, ctl := startedHyperV(t, "web")
	if err := b.SaveState(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	ctl.setFail("start", errors.New("the saved state is incompatible"))
	err := b.Start(ctx, "web")
	if err == nil || !strings.Contains(err.Error(), "from its saved state") || !strings.Contains(err.Error(), "up --fresh web") {
		t.Fatalf("got %v", err)
	}
	if !savedstate.Has(b.savedDir(b.vmDir("web"))) || ctl.state("web") != "Saved" {
		t.Error("a failed restore keeps the saved state")
	}
}

func TestHyperVRestoreRemakesPortForwards(t *testing.T) {
	ctx := context.Background()
	b, ctl := newTestHyperV(t, agentDial)
	sp := hvSpec(t, "web")
	sp.Config.Ports = []config.Port{{Host: config.Single(8080), Guest: config.Single(80)}}
	if _, err := b.Create(ctx, sp); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if len(ctl.forwarded) == 0 {
		t.Fatal("setup did not forward")
	}
	ctl.forwarded = nil
	if err := b.SaveState(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if len(ctl.unfwd) == 0 {
		t.Error("a saved VM must give up its host side port forwards")
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if len(ctl.forwarded) != 1 || ctl.forwarded[0].Host != 8080 || ctl.forwarded[0].Guest != 80 {
		t.Errorf("forwards after restore: %+v", ctl.forwarded)
	}
	// A failing forward stops the VM again, like a failed setup.
	if err := b.SaveState(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	ctl.setFail("guestaddr", errors.New("no address"))
	if err := b.Start(ctx, "web"); err == nil {
		t.Error("a restore whose forwards cannot be made must fail")
	}
}

func TestHyperVLeftoverManifestOfAnOffVMIsSwept(t *testing.T) {
	ctx := context.Background()
	b, _ := newTestHyperV(t, agentDial)
	if _, err := b.Create(ctx, hvSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	dir := b.vmDir("web")
	if err := savedstate.Write(b.savedDir(dir), savedstate.Manifest{Driver: "hyperv"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if savedstate.Has(b.savedDir(dir)) {
		t.Error("a manifest beside a VM that is not Saved is stale and must be removed")
	}
}

// A restored guest has its clock stepped; a plain boot does not, and a clock
// that cannot be set warns without failing the start.
func TestHyperVRestoreStepsTheGuestClock(t *testing.T) {
	ctx := context.Background()
	failingClockCommand(t)
	warns := clockWarnings(t)
	b, _ := startedHyperV(t, "web")
	if len(*warns) != 0 {
		t.Fatalf("a boot must not step the clock: %v", *warns)
	}
	if err := b.SaveState(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatalf("a clock that cannot be set must not fail the start: %v", err)
	}
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "web") || !strings.Contains((*warns)[0], "no permission") {
		t.Errorf("warnings = %v", *warns)
	}
	if st, _ := b.Status(ctx, "web"); st.State != StateRunning {
		t.Errorf("state = %v", st.State)
	}
}

// A Windows 11 guest restored on a Hyper-V PC was at most 0.34 seconds behind
// with no step, and the step timed out in 2 of 3 restores.
func TestHyperVRestoreLeavesAWindowsGuestClockToHyperV(t *testing.T) {
	ctx := context.Background()
	failingClockCommand(t)
	warns := clockWarnings(t)
	b, _ := newTestHyperV(t, agentDial)
	spec := hvSpec(t, "win")
	spec.ImagePath = vhdxImage(t, `{"schema":1,"arch":"amd64","os":"windows","disk":"base.vhdx","disk_format":"vhdx"}`)
	hvCreate(t, b, spec)
	if err := b.Start(ctx, "win"); err != nil {
		t.Fatal(err)
	}
	if err := b.SaveState(ctx, "win"); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "win"); err != nil {
		t.Fatal(err)
	}
	if len(*warns) != 0 {
		t.Errorf("the restore ran the clock step: %v", *warns)
	}
}

func TestHyperVRestoreWithAWorkingClockStepDoesNotWarn(t *testing.T) {
	ctx := context.Background()
	warns := clockWarnings(t)
	b, _ := startedHyperV(t, "web")
	if err := b.SaveState(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if len(*warns) != 0 {
		t.Errorf("warnings = %v", *warns)
	}
}
