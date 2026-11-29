package cli

import (
	"bytes"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
)

// Environment for the disk-backed arm64 Linux end-to-end test.
const envE2EArm64DiskImage = "BACKROOM_E2E_ARM64_DISK_IMAGE"

// TestE2EArm64DiskImageStateOnQEMU drives the real CLI against the disk-backed
// image from images/linux-arm64-disk/build.sh and checks the point of that
// image: a file written before a snapshot is there after restore and in a
// branch, and writes made after the snapshot are not. It also checks that the
// display stack came up. Run it with `make e2e-arm64-disk`.
func TestE2EArm64DiskImageStateOnQEMU(t *testing.T) {
	img := os.Getenv(envE2EArm64DiskImage)
	if img == "" {
		t.Skipf("%s not set; build one with images/linux-arm64-disk/build.sh", envE2EArm64DiskImage)
	}
	for _, bin := range []string{"qemu-system-aarch64", "qemu-img"} {
		if _, err := osexec.LookPath(bin); err != nil {
			t.Skipf("%s not on PATH", bin)
		}
	}
	home, err := os.MkdirTemp("", "brd")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKROOM_HOME", home)
	t.Setenv(backend.EnvBootTimeout, "5m")
	cfg := filepath.Join(home, "backroom.yaml")
	const name = "e2e-disk"
	yaml := "version: 1\nname: " + name + "\nbackend: qemu\nimage: {name: e2e-disk, tag: test}\nresources: {cpus: 2, memory: 2GiB, disk: 6GiB}\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, n := range []string{name + "-branch", name} {
			Execute([]string{"-c", cfg, "down", n}, &bytes.Buffer{}, &bytes.Buffer{})
		}
		_ = os.RemoveAll(home)
	})
	run := func(args ...string) (int, string) {
		t.Helper()
		var o, e bytes.Buffer
		code := Execute(append([]string{"-c", cfg}, args...), &o, &e)
		t.Logf("backroom %s -> %d\n%s%s", strings.Join(args, " "), code, o.String(), e.String())
		return code, o.String()
	}
	guest := func(vm, script string) string {
		t.Helper()
		code, out := run("exec", vm, "--", "sh", "-c", script)
		if code != ExitOK {
			t.Fatalf("exec %q on %s failed with %d", script, vm, code)
		}
		return strings.TrimSpace(out)
	}
	mustRun := func(args ...string) {
		t.Helper()
		if code, _ := run(args...); code != ExitOK {
			t.Fatalf("backroom %s failed with %d", strings.Join(args, " "), code)
		}
	}

	mustRun("image", "import", img, "e2e-disk:test")
	mustRun("up")
	if got := guest(name, "findmnt -n -o SOURCE /"); got != "/dev/vda2" {
		t.Fatalf("root device: %q", got)
	}
	deadline := time.Now().Add(60 * time.Second)
	for guest(name, "pgrep -x Xorg >/dev/null && echo up || echo down") != "up" {
		if time.Now().After(deadline) {
			t.Fatal("Xorg did not start")
		}
		time.Sleep(time.Second)
	}

	guest(name, "echo before-snapshot > /root/state.txt; sync")
	mustRun("snapshot", "create", "--stop", "s1", name)
	mustRun("up")
	guest(name, "echo changed > /root/state.txt; echo late > /root/late.txt; sync")
	mustRun("restore", "--stop", "s1", name)
	mustRun("up")
	if got := guest(name, "cat /root/state.txt; test -e /root/late.txt && echo LATE || true"); got != "before-snapshot" {
		t.Fatalf("after restore: %q, want the snapshot's file and no later write", got)
	}
	mustRun("branch", "--stop", name+"-branch", name)
	mustRun("up", name+"-branch")
	if got := guest(name+"-branch", "cat /root/state.txt"); got != "before-snapshot" {
		t.Fatalf("branch: %q, want before-snapshot", got)
	}
	mustRun("down", name+"-branch")
	mustRun("down")
}
