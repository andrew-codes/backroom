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
)

func hvVM(t *testing.T, b *hypervBackend, name string) {
	t.Helper()
	if _, err := b.Create(context.Background(), hvSpec(t, name)); err != nil {
		t.Fatal(err)
	}
}

func TestHyperVSnapshotRestoreDelete(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestHyperV(t, deadDial)
	hvVM(t, b, "web")
	disk := filepath.Join(b.vmDir("web"), "disk.vhdx")

	if err := os.WriteFile(disk, []byte("state one"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := b.Snapshot(ctx, "web", "clean")
	if err != nil || snap.Name != "clean" {
		t.Fatalf("Snapshot = %+v, %v", snap, err)
	}
	rec, _, _ := b.load("web")
	if got := readFile(t, b.layers().file(rec.Base)); got != "state one" {
		t.Errorf("frozen layer = %q", got)
	}
	// The differencing disk is created with the .vhdx extension Hyper-V requires.
	if n := fake.count("newdisk disk.new.vhdx parent=" + rec.Base + ".vhdx"); n != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
	if _, err := b.Snapshot(ctx, "web", "clean"); !errors.Is(err, ErrSnapshotExists) {
		t.Errorf("duplicate: %v", err)
	}
	if ss, err := b.Snapshots(ctx, "web"); err != nil || len(ss) != 1 || ss[0].Name != "clean" {
		t.Errorf("Snapshots = %v, %v", ss, err)
	}
	if err := os.WriteFile(disk, []byte("scribbles"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := b.Restore(ctx, "web", "clean"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, disk); got != "diff" {
		t.Errorf("restored disk = %q, want a fresh differencing disk", got)
	}
	if err := b.Restore(ctx, "web", "nope"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("restore unknown: %v", err)
	}
	if err := b.DeleteSnapshot(ctx, "web", "clean"); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteSnapshot(ctx, "web", "clean"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("delete twice: %v", err)
	}
}

func TestHyperVSnapshotRequiresOff(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestHyperV(t, deadDial)
	hvVM(t, b, "web")
	fake.set("web", "Running")
	if _, err := b.Snapshot(ctx, "web", "s"); !errors.Is(err, ErrRunning) {
		t.Errorf("Snapshot: %v", err)
	}
	if err := b.Restore(ctx, "web", "s"); !errors.Is(err, ErrRunning) {
		t.Errorf("Restore: %v", err)
	}
	if _, err := b.Clone(ctx, "web", "kid"); !errors.Is(err, ErrRunning) {
		t.Errorf("Clone: %v", err)
	}
	fake.set("web", "Saved")
	if _, err := b.Snapshot(ctx, "web", "s"); !errors.Is(err, ErrSaved) || !strings.Contains(err.Error(), "backroom resume web") {
		t.Errorf("saved VM: %v", err)
	}
	delete(fake.states, "web")
	if _, err := b.Snapshot(ctx, "web", "s"); err == nil || !strings.Contains(err.Error(), "missing from Hyper-V") {
		t.Errorf("vm gone from Hyper-V: %v", err)
	}
}

func TestHyperVSnapshotUnknownVM(t *testing.T) {
	b, _ := newTestHyperV(t, deadDial)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"snapshot":  func() error { _, err := b.Snapshot(ctx, "nope", "s"); return err },
		"snapshots": func() error { _, err := b.Snapshots(ctx, "nope"); return err },
		"restore":   func() error { return b.Restore(ctx, "nope", "s") },
		"delete":    func() error { return b.DeleteSnapshot(ctx, "nope", "s") },
		"clone":     func() error { _, err := b.Clone(ctx, "nope", "kid"); return err },
	} {
		if err := call(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestHyperVBranch(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestHyperV(t, deadDial)
	hvVM(t, b, "src")
	withRec, _, err := b.load("src")
	if err != nil {
		t.Fatal(err)
	}
	withRec.Ports = []config.Port{{Host: config.PortRange{Start: 8080, End: 8080}, Guest: config.PortRange{Start: 80, End: 80}}}
	if err := b.save(b.vmDir("src"), withRec); err != nil {
		t.Fatal(err)
	}
	vm, err := b.Clone(ctx, "src", "kid")
	if err != nil || vm.ID != "kid" {
		t.Fatalf("Clone = %+v, %v", vm, err)
	}
	src, _, _ := b.load("src")
	kid, _, err := b.load("kid")
	if err != nil {
		t.Fatal(err)
	}
	if src.Base == "" || kid.Base != src.Base || kid.State != StateCreated || kid.CPUs != 2 || len(kid.Snapshots) != 0 || len(kid.Ports) != 0 || len(src.Ports) != 1 {
		t.Errorf("src = %+v kid = %+v", src, kid)
	}
	if fake.state("kid") != "Off" || fake.count("create kid") != 1 {
		t.Errorf("hyper-v calls = %v", fake.calls)
	}
	if _, err := os.Stat(filepath.Join(b.vmDir("kid"), "disk.vhdx")); err != nil {
		t.Error(err)
	}

	if _, err := b.Clone(ctx, "src", "kid"); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate: %v", err)
	}
	fake.set("taken", "Off") // a Hyper-V VM of that name without a backroom directory
	if _, err := b.Clone(ctx, "src", "taken"); !errors.Is(err, ErrExists) {
		t.Errorf("name taken in Hyper-V: %v", err)
	}
	if err := os.MkdirAll(b.vmDir("stale"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Clone(ctx, "src", "stale"); !errors.Is(err, ErrExists) {
		t.Errorf("directory in use: %v", err)
	}
	if _, err := b.Clone(ctx, "src", "BAD NAME"); err == nil {
		t.Error("invalid name accepted")
	}

	// Deleting the source keeps the branch's layers; deleting both frees them.
	if err := b.Delete(ctx, "src"); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * layerGrace)
	ageLayers(t, b.layers().dir, old)
	b.collectLayers()
	if _, err := os.Stat(b.layers().file(kid.Base)); err != nil {
		t.Errorf("branch's layer collected: %v", err)
	}
	if err := b.Delete(ctx, "kid"); err != nil {
		t.Fatal(err)
	}
	ageLayers(t, b.layers().dir, old)
	b.collectLayers()
	if entries, _ := os.ReadDir(b.layers().dir); len(entries) != 0 {
		t.Errorf("layers left: %v", entries)
	}
}

func ageLayers(t *testing.T, dir string, when time.Time) {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		_ = os.Chtimes(filepath.Join(dir, e.Name()), when, when)
	}
}

func TestHyperVBranchFailures(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestHyperV(t, deadDial)
	hvVM(t, b, "src")

	fake.setFail("create", errors.New("no room"))
	if _, err := b.Clone(ctx, "src", "kid"); err == nil || !strings.Contains(err.Error(), "no room") {
		t.Fatalf("create failure: %v", err)
	}
	if _, err := os.Stat(b.vmDir("kid")); !os.IsNotExist(err) {
		t.Error("failed branch left its directory")
	}
	fake.setFail("create", nil)
	// The disk was frozen before the VM could not be created; that is a valid state.
	before, _, _ := b.load("src")

	fake.setFail("newdisk", errors.New("disk full"))
	if _, err := b.Clone(ctx, "src", "kid"); err == nil {
		t.Fatal("differencing disk failure should fail the branch")
	}
	rec, _, _ := b.load("src")
	if rec.Base != before.Base {
		t.Errorf("failed freeze changed the source: %+v", rec)
	}
	fake.setFail("newdisk", nil)

	fake.setFail("states", errors.New("hyper-v down"))
	if _, err := b.Clone(ctx, "src", "kid"); err == nil {
		t.Error("state failure should fail the branch")
	}
}
