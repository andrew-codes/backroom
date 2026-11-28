package vzhost

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/vzstore"
)

func touch(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPlanLinuxDirectBoot(t *testing.T) {
	dir := t.TempDir()
	touch(t, dir, vzstore.KernelFile, vzstore.InitrdFile)
	b, err := PlanLinux(dir, vzstore.Spec{Kernel: vzstore.KernelFile, Initrd: vzstore.InitrdFile, Cmdline: "quiet"})
	if err != nil {
		t.Fatal(err)
	}
	if !b.Direct() || b.Kernel != filepath.Join(dir, "kernel") || b.Initrd != filepath.Join(dir, "initrd") || b.Cmdline != "quiet" {
		t.Errorf("%+v", b)
	}
	if b.Disk != "" || b.EFIVars != "" {
		t.Errorf("a diskless direct boot has no disk and no EFI variables: %+v", b)
	}
	if b.Console != filepath.Join(dir, vzstore.ConsoleFile) {
		t.Errorf("console: %q", b.Console)
	}
}

func TestPlanLinuxDirectBootDefaultsAndDisk(t *testing.T) {
	dir := t.TempDir()
	touch(t, dir, vzstore.KernelFile, vzstore.DiskFile)
	b, err := PlanLinux(dir, vzstore.Spec{Kernel: vzstore.KernelFile})
	if err != nil {
		t.Fatal(err)
	}
	if b.Cmdline != DefaultCmdline || b.Initrd != "" || b.Disk != filepath.Join(dir, vzstore.DiskFile) {
		t.Errorf("%+v", b)
	}
}

func TestPlanLinuxEFIBoot(t *testing.T) {
	dir := t.TempDir()
	touch(t, dir, vzstore.DiskFile)
	b, err := PlanLinux(dir, vzstore.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	if b.Direct() || b.EFIVars != filepath.Join(dir, vzstore.EFIVarsFile) || b.Disk == "" {
		t.Errorf("%+v", b)
	}
}

func TestPlanLinuxErrors(t *testing.T) {
	empty := t.TempDir()
	if _, err := PlanLinux(empty, vzstore.Spec{}); err == nil || !strings.Contains(err.Error(), "neither a kernel nor a disk") {
		t.Errorf("nothing to boot: %v", err)
	}
	if _, err := PlanLinux(empty, vzstore.Spec{Kernel: "kernel"}); err == nil || !strings.Contains(err.Error(), "kernel kernel is missing") {
		t.Errorf("missing kernel: %v", err)
	}
	dir := t.TempDir()
	touch(t, dir, vzstore.KernelFile)
	if _, err := PlanLinux(dir, vzstore.Spec{Kernel: "kernel", Initrd: "initrd"}); err == nil || !strings.Contains(err.Error(), "initramfs initrd is missing") {
		t.Errorf("missing initrd: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "initrd"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanLinux(dir, vzstore.Spec{Kernel: "kernel", Initrd: "initrd"}); err == nil {
		t.Error("a directory is not an initramfs")
	}
}

func TestShares(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	got, err := Shares([]vzstore.Mount{{Source: a, ReadOnly: true}, {Source: b}})
	if err != nil || len(got) != 2 || !got[filepath.Base(a)].ReadOnly || got[filepath.Base(b)].ReadOnly {
		t.Fatalf("%+v, %v", got, err)
	}
	if got, err := Shares(nil); err != nil || len(got) != 0 {
		t.Errorf("no mounts: %+v, %v", got, err)
	}
	if _, err := Shares([]vzstore.Mount{{Source: filepath.Join(a, "nope")}}); err == nil || !strings.Contains(err.Error(), "mount source") {
		t.Errorf("missing source: %v", err)
	}
	dup := filepath.Join(b, "x")
	other := filepath.Join(a, "x")
	for _, d := range []string{dup, other} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Shares([]vzstore.Mount{{Source: dup}, {Source: other}}); err == nil || !strings.Contains(err.Error(), "share the directory name") {
		t.Errorf("duplicate names: %v", err)
	}
}

func TestGraceFor(t *testing.T) {
	mac, lin := vzstore.Spec{}, vzstore.Spec{GuestOS: vzstore.GuestLinux}
	if g := graceFor(mac, time.Minute); g != time.Minute {
		t.Errorf("a macOS guest keeps the full grace: %v", g)
	}
	if g := graceFor(lin, time.Minute); g != LinuxGrace {
		t.Errorf("a Linux guest is capped: %v", g)
	}
	if g := graceFor(lin, time.Second); g != time.Second {
		t.Errorf("a shorter configured grace is kept: %v", g)
	}
}
