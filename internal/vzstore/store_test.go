package vzstore

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/paths"
)

func newStore(t *testing.T) *Store { return &Store{Root: t.TempDir()} }

func mkVM(t *testing.T, s *Store, id string, pid int) {
	t.Helper()
	dir := s.VMDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSON(filepath.Join(dir, SpecFile), Spec{ID: id, Name: id}); err != nil {
		t.Fatal(err)
	}
	if pid > 0 {
		if err := os.WriteFile(filepath.Join(dir, PIDFile), []byte(strconv.Itoa(pid)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGuestLimit(t *testing.T) {
	s := newStore(t)
	alive := func(pid int) bool { return pid != 999 }
	mkVM(t, s, "a", 100)
	mkVM(t, s, "b", 101)
	mkVM(t, s, "dead", 999)
	mkVM(t, s, "c", 0)

	if err := s.CheckGuestLimit("c", alive); !errors.Is(err, ErrGuestLimit) {
		t.Fatalf("third guest: want ErrGuestLimit, got %v", err)
	}
	// A running VM does not count against itself.
	if err := s.CheckGuestLimit("a", alive); err != nil {
		t.Errorf("restart of running vm: %v", err)
	}
	// Stale pid files do not count.
	alive2 := func(pid int) bool { return pid == 100 }
	if err := s.CheckGuestLimit("c", alive2); err != nil {
		t.Errorf("one live guest: %v", err)
	}
}

func TestGuestLimitIgnoresLinuxGuests(t *testing.T) {
	s := newStore(t)
	alive := func(int) bool { return true }
	mkVM(t, s, "mac1", 100)
	mkVM(t, s, "mac2", 101)
	for i, id := range []string{"lin1", "lin2", "lin3"} {
		mkVM(t, s, id, 200+i)
		if err := WriteJSON(filepath.Join(s.VMDir(id), SpecFile), Spec{ID: id, Name: id, GuestOS: GuestLinux}); err != nil {
			t.Fatal(err)
		}
	}
	err := s.CheckGuestLimit("mac3", alive)
	if !errors.Is(err, ErrGuestLimit) {
		t.Fatalf("two macOS guests running: want ErrGuestLimit, got %v", err)
	}
	if got := err.Error(); !strings.Contains(got, "mac1, mac2") || strings.Contains(got, "lin") {
		t.Errorf("only macOS guests are listed: %v", got)
	}
	// With a macOS slot free, the Linux guests do not stand in the way.
	if err := s.CheckGuestLimit("mac3", func(pid int) bool { return pid != 101 }); err != nil {
		t.Errorf("one macOS guest and three Linux guests: %v", err)
	}
}

func TestSpecLinux(t *testing.T) {
	if (Spec{}).Linux() || (Spec{GuestOS: GuestMacOS}).Linux() || !(Spec{GuestOS: GuestLinux}).Linux() {
		t.Error("only guest_os linux is a Linux guest; empty means macOS")
	}
}

func TestSpecAndList(t *testing.T) {
	s := newStore(t)
	if ids, err := s.ListIDs(); err != nil || len(ids) != 0 {
		t.Fatalf("empty: %v %v", ids, err)
	}
	mkVM(t, s, "b", 0)
	mkVM(t, s, "a", 0)
	ids, _ := s.ListIDs()
	if len(ids) != 2 || ids[0] != "a" {
		t.Errorf("ids = %v", ids)
	}
	if _, err := s.LoadSpec("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("want ErrNotFound, got %v", err)
	}
}

func TestResolve(t *testing.T) {
	s := newStore(t)
	if _, err := s.Resolve("macos", ""); err == nil {
		t.Fatal("want error for missing image")
	}
	dir := s.ImageDir("macos", "latest")
	_ = os.MkdirAll(dir, 0o700)
	for _, f := range []string{DiskFile, AuxFile, HWModelFile, MachineIDFile} {
		_ = os.WriteFile(filepath.Join(dir, f), nil, 0o600)
	}
	got, err := s.Resolve("macos", "")
	if err != nil || got != dir {
		t.Errorf("Resolve = %q, %v", got, err)
	}
	if _, err := s.Resolve("../x", "latest"); err == nil {
		t.Error("path traversal must be rejected")
	}
}

func TestValidName(t *testing.T) {
	for s, want := range map[string]bool{"ci-1": true, "a.b_c": true, "": false, "../x": false, "-a": false, "a/b": false} {
		if ValidName(s) != want {
			t.Errorf("ValidName(%q) != %v", s, want)
		}
	}
}

func TestOpenUsesSharedHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "bk")
	t.Setenv(paths.EnvHome, home)
	s, err := Open()
	if err != nil || s.Root != filepath.Join(home, "vz") {
		t.Errorf("Open = %+v, %v", s, err)
	}
}

func TestStoreJSONAndSpecErrors(t *testing.T) {
	s := newStore(t)
	if got, want := s.IPSWDir(), filepath.Join(s.Root, "ipsw"); got != want {
		t.Errorf("IPSWDir = %q want %q", got, want)
	}
	if err := WriteJSON(filepath.Join(s.Root, "nodir", "x.json"), 1); err == nil {
		t.Error("write into a missing directory should fail")
	}
	if err := WriteJSON(filepath.Join(s.Root, "bad.json"), make(chan int)); err == nil {
		t.Error("unmarshalable value should fail")
	}
	if err := os.WriteFile(filepath.Join(s.Root, "junk.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := ReadJSON(filepath.Join(s.Root, "junk.json"), &v); err == nil {
		t.Error("malformed JSON should fail")
	}
	mkVM(t, s, "x", 0)
	if err := os.WriteFile(filepath.Join(s.VMDir("x"), SpecFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadSpec("x"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("corrupt spec must be a distinct error, got %v", err)
	}
}
