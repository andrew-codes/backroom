package backend

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/paths"
)

func TestDarwinSysPIDAlive(t *testing.T) {
	s := darwinSys{}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKROOM_VZHOST", self)
	if !s.PIDAlive(os.Getpid()) {
		t.Error("own pid must be alive")
	}
	if s.PIDAlive(os.Getppid()) {
		t.Error("a process that is not the host binary must not count as alive")
	}
	if s.PIDAlive(1 << 22) {
		t.Error("absurd pid must not be alive")
	}
}

func TestDarwinSysHostBinary(t *testing.T) {
	s := darwinSys{}
	t.Setenv("BACKROOM_VZHOST", "/x/host")
	if p, err := s.HostBinary(); err != nil || p != "/x/host" {
		t.Errorf("env override: %q %v", p, err)
	}
	t.Setenv("BACKROOM_VZHOST", "")
	t.Setenv("PATH", t.TempDir())
	// Neither next to the test binary nor on PATH.
	if _, err := s.HostBinary(); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("want not found, got %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "backroom-vzhost"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if p, err := s.HostBinary(); err != nil || filepath.Base(p) != "backroom-vzhost" {
		t.Errorf("PATH lookup: %q %v", p, err)
	}
}

func TestDarwinSysClone(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := os.WriteFile(src, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (darwinSys{}).Clone(src, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "data" {
		t.Errorf("clone content %q", b)
	}
	if err := (darwinSys{}).Clone(src, dst); err == nil {
		t.Error("clone onto an existing file must fail")
	}
	if err := (darwinSys{}).Clone(filepath.Join(dir, "missing"), filepath.Join(dir, "c")); err == nil {
		t.Error("clone of a missing file must fail")
	}
}

func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "host")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDarwinSysRun(t *testing.T) {
	var lines []string
	host := script(t, "echo out; echo e1 >&2; echo e2 >&2")
	out, err := (darwinSys{}).Run(context.Background(), host, nil, func(l string) { lines = append(lines, l) })
	if err != nil || strings.TrimSpace(string(out)) != "out" || strings.Join(lines, ",") != "e1,e2" {
		t.Fatalf("out=%q lines=%v err=%v", out, lines, err)
	}
	fail := script(t, "echo bad >&2; exit 3")
	if _, err := (darwinSys{}).Run(context.Background(), fail, nil, nil); err == nil || !strings.Contains(err.Error(), "bad") {
		t.Errorf("failing run: %v", err)
	}
	if _, err := (darwinSys{}).Run(context.Background(), "/nonexistent/host", nil, nil); err == nil {
		t.Error("missing binary must fail")
	}
}

func TestDarwinSysSpawn(t *testing.T) {
	log, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	exited, err := (darwinSys{}).Spawn(script(t, "echo started \"$@\"; exit 4"), t.TempDir(), "", log)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err == nil {
			t.Error("want a non-zero exit status")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("process did not exit")
	}
	if b, _ := os.ReadFile(log.Name()); !strings.Contains(string(b), "started run --dir") {
		t.Errorf("log = %q", b)
	}
	exited, err = (darwinSys{}).Spawn(script(t, "echo started \"$@\""), t.TempDir(), "/vm/saved/state", log)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-exited; err != nil {
		t.Errorf("restore spawn exit: %v", err)
	}
	if b, _ := os.ReadFile(log.Name()); !strings.Contains(string(b), "--restore /vm/saved/state") {
		t.Errorf("a restore must reach the host process as --restore: %q", b)
	}
	if _, err := (darwinSys{}).Spawn("/nonexistent/host", t.TempDir(), "", log); err == nil {
		t.Error("spawn of a missing binary must fail")
	}
}

func TestDefaultUsesDarwinSys(t *testing.T) {
	t.Setenv("BACKROOM_HOME", t.TempDir())
	b, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.(*vz); !ok || b.Name() != "vz" {
		t.Errorf("Default() = %T", b)
	}
	if list, err := b.List(context.Background()); err != nil || len(list) != 0 {
		t.Errorf("fresh store list: %v %v", list, err)
	}
}

func TestBundleStoreHas(t *testing.T) {
	home := t.TempDir()
	t.Setenv(paths.EnvHome, home)
	ref := config.ImageRef{Name: "linux", Tag: "arm64"}
	if bundleStoreHas(ref) {
		t.Error("an empty store has no image")
	}
	digest := strings.Repeat("ab", 32)
	images := paths.Images(home)
	for dir, file := range map[string]string{filepath.Join(images, "refs", "linux"): "arm64"} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), []byte("sha256:"+digest+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if bundleStoreHas(ref) {
		t.Error("a tag whose bundle is missing is not an image")
	}
	if err := os.MkdirAll(filepath.Join(images, "blobs", digest), 0o700); err != nil {
		t.Fatal(err)
	}
	if !bundleStoreHas(ref) {
		t.Error("a tagged bundle must be found")
	}
}

func TestDefaultWiresBundleStore(t *testing.T) {
	t.Setenv(paths.EnvHome, t.TempDir())
	b, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := b.(*vz); !ok || v.hasBundle == nil {
		t.Errorf("Default must give the driver access to the bundle store: %T", b)
	}
}
