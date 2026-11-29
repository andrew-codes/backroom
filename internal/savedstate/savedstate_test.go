package savedstate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, root, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func manifest(t *testing.T, root string, names ...string) Manifest {
	t.Helper()
	files, err := Fingerprint(root, names)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Digest(map[string]int{"cpus": 2})
	if err != nil {
		t.Fatal(err)
	}
	return Manifest{Driver: "vz", Created: time.Unix(1, 0).UTC(), Config: cfg, Files: files, State: "state"}
}

func TestDigestIsStable(t *testing.T) {
	a, _ := Digest(map[string]int{"a": 1, "b": 2})
	b, _ := Digest(map[string]int{"b": 2, "a": 1})
	c, _ := Digest(map[string]int{"a": 1, "b": 3})
	if a != b || a == c {
		t.Errorf("digests: %s %s %s", a, b, c)
	}
	if _, err := Digest(make(chan int)); err == nil {
		t.Error("want an error for an unencodable value")
	}
}

func TestWriteReadRoundtrip(t *testing.T) {
	root := t.TempDir()
	write(t, root, "disk.img", "x")
	dir := filepath.Join(root, "saved")
	if Has(dir) {
		t.Fatal("empty dir has a manifest")
	}
	if _, ok, err := Read(dir); ok || err != nil {
		t.Fatalf("read of nothing: %v %v", ok, err)
	}
	m := manifest(t, root, "disk.img", "efi-vars")
	if err := Write(dir, m); err != nil {
		t.Fatal(err)
	}
	got, ok, err := Read(dir)
	if err != nil || !ok {
		t.Fatalf("read: %v %v", ok, err)
	}
	if got.Version != Version || got.Driver != "vz" || got.State != "state" || got.Files["disk.img"].Size != 1 || !got.Files["efi-vars"].Missing {
		t.Errorf("got %+v", got)
	}
	if !Has(dir) {
		t.Error("Has is false after Write")
	}
	if names := got.Names(); len(names) != 2 || names[0] != "disk.img" {
		t.Errorf("names %v", names)
	}
}

func TestReadRejectsDamagedAndForeignManifests(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ManifestFile, "{not json")
	if _, _, err := Read(dir); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Errorf("damaged: %v", err)
	}
	write(t, dir, ManifestFile, `{"version": 99}`)
	if _, _, err := Read(dir); err == nil || !strings.Contains(err.Error(), "version 99") {
		t.Errorf("foreign version: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, ManifestFile+"d"), 0o700); err != nil {
		t.Fatal(err)
	}
	// a directory where the manifest should be is an error, not "no state"
	if err := os.Remove(filepath.Join(dir, ManifestFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, ManifestFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Read(dir); err == nil {
		t.Error("a directory named like the manifest must be an error")
	}
}

func TestVerify(t *testing.T) {
	root := t.TempDir()
	write(t, root, "disk.img", "aaaa")
	m := manifest(t, root, "disk.img", "efi-vars")
	cfg := m.Config

	if why, err := m.Verify("vz", cfg, root); err != nil || why != nil {
		t.Fatalf("unchanged: %v %v", why, err)
	}
	if why, _ := m.Verify("qemu", cfg, root); len(why) != 1 || !strings.Contains(why[0], "vz driver, not qemu") {
		t.Errorf("driver: %v", why)
	}
	if why, _ := m.Verify("vz", "other", root); len(why) != 1 || !strings.Contains(why[0], "machine settings") {
		t.Errorf("config: %v", why)
	}

	write(t, root, "disk.img", "aaaaa") // size change
	if why, _ := m.Verify("vz", cfg, root); len(why) != 1 || !strings.Contains(why[0], "disk.img changed") {
		t.Errorf("size: %v", why)
	}
	write(t, root, "disk.img", "aaaa")
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(root, "disk.img"), future, future); err != nil {
		t.Fatal(err)
	}
	if why, _ := m.Verify("vz", cfg, root); len(why) != 1 || !strings.Contains(why[0], "disk.img changed") {
		t.Errorf("mtime: %v", why)
	}

	write(t, root, "efi-vars", "v") // appeared
	if why, _ := m.Verify("vz", cfg, root); !strings.Contains(Join(why), "efi-vars did not exist") {
		t.Errorf("appeared: %v", why)
	}
	if err := os.Remove(filepath.Join(root, "disk.img")); err != nil {
		t.Fatal(err)
	}
	if why, _ := m.Verify("vz", cfg, root); !strings.Contains(Join(why), "disk.img existed when it was saved and is gone") {
		t.Errorf("gone: %v", why)
	}
}

func TestFingerprintError(t *testing.T) {
	root := t.TempDir()
	// A NUL byte makes os.Stat fail with an invalid argument error on every OS.
	if _, err := Fingerprint(root, []string{"bad\x00name"}); err == nil {
		t.Error("want a stat error that is not 'not exist'")
	}
	m := Manifest{Files: map[string]File{"bad\x00name": {Size: 1}}}
	if _, err := m.Verify("", "", root); err == nil {
		t.Error("Verify must pass the error on")
	}
}

func TestDiscardIsManifestFirstAndIdempotent(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "saved")
	if err := Discard(dir); err != nil {
		t.Fatalf("discard of nothing: %v", err)
	}
	if err := Write(dir, manifest(t, root)); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "state", "memory")
	if err := Discard(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("directory remains: %v", err)
	}
}

func TestFingerprintUsesAbsoluteNamesAsTheyAre(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	write(t, other, "base.img", "12345")
	abs := filepath.Join(other, "base.img")
	got, err := Fingerprint(root, []string{abs})
	if err != nil || got[abs].Size != 5 || got[abs].Missing {
		t.Fatalf("got %+v, %v", got, err)
	}
	m := Manifest{Driver: "d", Config: "c", Files: got}
	if why, err := m.Verify("d", "c", root); err != nil || why != nil {
		t.Fatalf("verify: %v %v", why, err)
	}
	write(t, other, "base.img", "123456")
	if why, _ := m.Verify("d", "c", root); len(why) != 1 || !strings.Contains(why[0], "base.img changed") {
		t.Errorf("a replaced image file must be noticed: %v", why)
	}
}

func TestWriteFailsWhereTheDirectoryCannotBeMade(t *testing.T) {
	root := t.TempDir()
	write(t, root, "saved", "a file in the way")
	if err := Write(filepath.Join(root, "saved"), Manifest{}); err == nil {
		t.Error("want an error when the directory path is a file")
	}
	if err := Write(root, Manifest{Files: map[string]File{"x": {}}, Extra: map[string]string{"k": "v"}}); err != nil {
		t.Fatal(err)
	}
	m, ok, err := Read(root)
	if err != nil || !ok || m.Extra["k"] != "v" {
		t.Errorf("extra detail must roundtrip: %+v %v %v", m, ok, err)
	}
}
