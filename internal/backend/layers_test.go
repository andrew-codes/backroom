package backend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// textOverlay is a layerStore overlay whose "disk" is a text file naming its parent.
func textStore(t *testing.T) (layerStore, string) {
	t.Helper()
	root := t.TempDir()
	return layerStore{dir: filepath.Join(root, "layers"), ext: ".img", overlay: func(_ context.Context, path, parent string) error {
		if !strings.HasSuffix(path, ".img") {
			return errors.New("overlay path lost its extension: " + path)
		}
		return os.WriteFile(path, []byte("overlay of "+filepath.Base(parent)), 0o600)
	}}, filepath.Join(root, "disk.img")
}

func writeDisk(t *testing.T, disk, content string) {
	t.Helper()
	if err := os.WriteFile(disk, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLayersSnapshotRestore(t *testing.T) {
	ctx := context.Background()
	s, disk := textStore(t)
	writeDisk(t, disk, "state one")
	var c diskChain
	now := time.Now()

	snap, err := s.snapshot(ctx, &c, disk, "one", firstBoot{Provisioned: true, Copied: true}, now)
	if err != nil || snap.Name != "one" || snap.ID != "one" {
		t.Fatalf("snapshot = %+v, %v", snap, err)
	}
	if got := readFile(t, s.file(c.Base)); got != "state one" {
		t.Errorf("frozen layer = %q", got)
	}
	if got := readFile(t, disk); got != "overlay of "+c.Base+".img" {
		t.Errorf("active disk = %q", got)
	}
	if fi, _ := os.Stat(s.file(c.Base)); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o400 {
		t.Errorf("layer mode = %v, want read-only", fi.Mode())
	}
	if p, err := s.parentOf(c.Base); err != nil || p != "" {
		t.Errorf("first layer parent = %q, %v", p, err)
	}

	writeDisk(t, disk, "state two")
	if _, err := s.snapshot(ctx, &c, disk, "two", firstBoot{}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.parentOf(c.Base); p != c.Snapshots[0].Layer {
		t.Errorf("second layer parent = %q, want %q", p, c.Snapshots[0].Layer)
	}
	if got := c.list(); len(got) != 2 || got[0].Name != "one" || got[1].Name != "two" {
		t.Errorf("list = %+v", got)
	}

	writeDisk(t, disk, "scribbles")
	rec, err := s.restore(ctx, &c, disk, "one")
	if err != nil || !rec.Provisioned || !rec.Copied {
		t.Fatalf("restore = %+v, %v", rec, err)
	}
	if c.Base != c.Snapshots[0].Layer || readFile(t, disk) != "overlay of "+c.Base+".img" {
		t.Errorf("after restore base = %q disk = %q", c.Base, readFile(t, disk))
	}
	if _, err := os.Stat(disk + ".new"); !os.IsNotExist(err) {
		t.Error("temporary overlay left behind")
	}
}

func TestLayersSnapshotErrors(t *testing.T) {
	ctx := context.Background()
	s, disk := textStore(t)
	writeDisk(t, disk, "x")
	var c diskChain
	for _, bad := range []string{"", "-a", "a/b", "a b", strings.Repeat("a", 64)} {
		if _, err := s.snapshot(ctx, &c, disk, bad, firstBoot{}, time.Now()); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	if _, err := s.snapshot(ctx, &c, disk, "ok", firstBoot{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.snapshot(ctx, &c, disk, "ok", firstBoot{}, time.Now()); !errors.Is(err, ErrSnapshotExists) {
		t.Errorf("duplicate: %v", err)
	}
	if _, err := s.restore(ctx, &c, disk, "nope"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("restore unknown: %v", err)
	}
	if err := c.remove("nope"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("remove unknown: %v", err)
	}
	if err := os.Remove(s.file(c.Base)); err != nil && !os.IsPermission(err) {
		t.Fatal(err)
	}
	_ = os.Chmod(s.file(c.Base), 0o600)
	_ = os.Remove(s.file(c.Base))
	if _, err := s.restore(ctx, &c, disk, "ok"); err == nil || !strings.Contains(err.Error(), "layer is missing") {
		t.Errorf("restore with missing layer: %v", err)
	}
}

func TestLayersFreezeFailureLeavesDiskAlone(t *testing.T) {
	ctx := context.Background()
	s, disk := textStore(t)
	writeDisk(t, disk, "precious")
	s.overlay = func(context.Context, string, string) error { return errors.New("boom") }
	var c diskChain
	if _, err := s.snapshot(ctx, &c, disk, "s", firstBoot{}, time.Now()); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	if readFile(t, disk) != "precious" || c.Base != "" || len(c.Snapshots) != 0 {
		t.Errorf("disk %q chain %+v", readFile(t, disk), c)
	}
	entries, _ := os.ReadDir(s.dir)
	if len(entries) != 0 {
		t.Errorf("layer store not clean: %v", entries)
	}
	// A restore whose overlay fails keeps the old disk and base too.
	s.overlay = func(_ context.Context, p, _ string) error { return os.WriteFile(p, []byte("o"), 0o600) }
	if _, err := s.snapshot(ctx, &c, disk, "s", firstBoot{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	base := c.Base
	s.overlay = func(context.Context, string, string) error { return errors.New("boom") }
	if _, err := s.restore(ctx, &c, disk, "s"); err == nil {
		t.Fatal("restore should fail")
	}
	if c.Base != base || readFile(t, disk) != "o" {
		t.Error("failed restore changed state")
	}
}

func TestLayersFreezeMissingDisk(t *testing.T) {
	s, disk := textStore(t)
	if _, err := s.freeze(context.Background(), disk, ""); err == nil {
		t.Error("freezing a missing disk should fail")
	}
}

func TestLayersCollect(t *testing.T) {
	ctx := context.Background()
	s, disk := textStore(t)
	writeDisk(t, disk, "d")
	var c diskChain
	for _, n := range []string{"a", "b", "c"} {
		if _, err := s.snapshot(ctx, &c, disk, n, firstBoot{}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	a, b, cc := c.Snapshots[0].Layer, c.Snapshots[1].Layer, c.Snapshots[2].Layer
	later := time.Now().Add(2 * layerGrace)

	// Everything is live while its snapshot exists; c's chain keeps a and b.
	c.Snapshots = c.Snapshots[2:]
	c.Base = cc
	if removed, err := s.collect(c.roots(), later); err != nil || len(removed) != 0 {
		t.Fatalf("collect with live chain: %v, %v", removed, err)
	}
	// Dropping c leaves nothing referenced.
	c.Snapshots, c.Base = nil, ""
	// ... but a young layer is protected.
	if removed, err := s.collect(c.roots(), time.Now()); err != nil || len(removed) != 0 {
		t.Fatalf("collect inside grace: %v, %v", removed, err)
	}
	removed, err := s.collect(c.roots(), later)
	if err != nil || len(removed) != 3 {
		t.Fatalf("collect = %v, %v (layers %s %s %s)", removed, err, a, b, cc)
	}
	if entries, _ := os.ReadDir(s.dir); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
	// An absent store is not an error.
	s.dir = filepath.Join(t.TempDir(), "none")
	if removed, err := s.collect(nil, later); err != nil || removed != nil {
		t.Errorf("no store: %v, %v", removed, err)
	}
}

func TestLayersCollectKeepsEverythingOnBadMeta(t *testing.T) {
	ctx := context.Background()
	s, disk := textStore(t)
	writeDisk(t, disk, "d")
	var c diskChain
	if _, err := s.snapshot(ctx, &c, disk, "a", firstBoot{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.snapshot(ctx, &c, disk, "b", firstBoot{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.meta(c.Base), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * layerGrace)
	if removed, err := s.collect([]string{c.Base}, later); err == nil || len(removed) != 0 {
		t.Errorf("corrupt meta: %v, %v", removed, err)
	}
	if err := os.Remove(s.meta(c.Base)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.collect([]string{c.Base}, later); err == nil {
		t.Error("missing meta must stop the collection")
	}
	if _, err := os.Stat(s.file(c.Snapshots[0].Layer)); err != nil {
		t.Errorf("parent layer was removed: %v", err)
	}
}

func TestLayersCollectIgnoresForeignFiles(t *testing.T) {
	s, _ := textStore(t)
	if err := os.MkdirAll(filepath.Join(s.dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"notes.txt", "lx.img.new", "other.img"} {
		if err := os.WriteFile(filepath.Join(s.dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if removed, err := s.collect(nil, time.Now().Add(2*layerGrace)); err != nil || len(removed) != 0 {
		t.Fatalf("collect = %v, %v", removed, err)
	}
	if entries, _ := os.ReadDir(s.dir); len(entries) != 4 {
		t.Errorf("foreign files touched: %v", entries)
	}
}

func TestNewLayerID(t *testing.T) {
	a, _ := newLayerID()
	b, _ := newLayerID()
	if a == b || !strings.HasPrefix(a, "l") || len(a) != 17 {
		t.Errorf("ids %q %q", a, b)
	}
}
