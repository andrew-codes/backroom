package backend

import (
	"context"
	"errors"
	"runtime"
	"testing"
)

func TestDefaultMatchesGOOS(t *testing.T) {
	want := map[string]string{"darwin": "vz", "windows": "hyperv", "linux": "qemu"}[runtime.GOOS]
	b, err := Default()
	if want == "" {
		if !errors.Is(err, ErrUnsupportedPlatform) {
			t.Fatalf("want ErrUnsupportedPlatform, got %v", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	if b.Name() != want {
		t.Errorf("Name() = %q, want %q", b.Name(), want)
	}
}

func TestStubReturnsNotImplemented(t *testing.T) {
	ctx := context.Background()
	var b Backend = stub{name: "test"}
	calls := map[string]func() error{
		"create":     func() error { _, err := b.Create(ctx, CreateSpec{}); return err },
		"start":      func() error { return b.Start(ctx, "id") },
		"stop":       func() error { return b.Stop(ctx, "id") },
		"delete":     func() error { return b.Delete(ctx, "id") },
		"exec":       func() error { _, err := b.Exec(ctx, "id", ExecRequest{}); return err },
		"execstream": func() error { _, err := b.ExecStream(ctx, "id", ExecRequest{}, nil, nil); return err },
		"copy":       func() error { return b.Copy(ctx, "id", CopyRequest{}) },
		"snapshot":   func() error { _, err := b.Snapshot(ctx, "id", "s"); return err },
		"snapshots":  func() error { _, err := b.Snapshots(ctx, "id"); return err },
		"restore":    func() error { return b.Restore(ctx, "id", "s") },
		"delsnap":    func() error { return b.DeleteSnapshot(ctx, "id", "s") },
		"clone":      func() error { _, err := b.Clone(ctx, "id", "c"); return err },
		"status":     func() error { _, err := b.Status(ctx, "id"); return err },
		"list":       func() error { _, err := b.List(ctx); return err },
		"screenshot": func() error { _, err := b.Screenshot(ctx, "id"); return err },
		"input":      func() error { return b.Input(ctx, "id", InputEvent{}) },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrNotImplemented) {
			t.Errorf("%s: want ErrNotImplemented, got %v", name, err)
		}
	}
}

func TestNewStubNamesItself(t *testing.T) {
	if got := NewStub("probe").Name(); got != "probe" {
		t.Errorf("Name() = %q", got)
	}
}
