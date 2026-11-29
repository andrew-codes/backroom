package cli

import (
	"bytes"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
)

// Environment for the amd64 Linux disk image end-to-end test.
const envE2EAmd64DiskImage = "BACKROOM_E2E_AMD64_DISK_IMAGE"

// TestE2EAmd64DiskImageOnQEMU drives the real CLI against the bundle from
// images/linux-amd64-disk/build.sh on the local qemu driver, the same disk and
// the same agent channel (the guest's first serial port) the remote drivers
// use. It checks what makes the image fit them: the guest boots from its disk
// through BIOS, the agent answers on ttyS0 while the kernel console stays off
// that port, the root grew to the VM's disk, and a file written before a
// snapshot is there after restore and in a branch. On a Mac there is no x86
// hardware acceleration, so this boots under software emulation and is slow.
// Run it with `make e2e-amd64-disk`.
func TestE2EAmd64DiskImageOnQEMU(t *testing.T) {
	img := os.Getenv(envE2EAmd64DiskImage)
	if img == "" {
		t.Skipf("%s not set; build one with images/linux-amd64-disk/build.sh", envE2EAmd64DiskImage)
	}
	for _, bin := range []string{"qemu-system-x86_64", "qemu-img"} {
		if _, err := osexec.LookPath(bin); err != nil {
			t.Skipf("%s not on PATH", bin)
		}
	}
	home, err := os.MkdirTemp("", "bra")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKROOM_HOME", home)
	t.Setenv(backend.EnvBootTimeout, "10m")
	cfg := filepath.Join(home, "backroom.yaml")
	const name = "e2e-amd"
	yaml := "version: 1\nname: " + name + "\nbackend: qemu\nimage: {name: e2e-amd, tag: test}\nresources: {cpus: 2, memory: 1GiB, disk: 6GiB}\n"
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

	mustRun("image", "import", img, "e2e-amd:test")
	mustRun("up")
	if got := guest(name, "findmnt -n -o SOURCE /"); got != "/dev/vda3" {
		t.Fatalf("root device: %q, want /dev/vda3 (BIOS boot, ESP, root)", got)
	}
	if cmdline := guest(name, "cat /proc/cmdline"); strings.Contains(cmdline, "ttyS") {
		t.Fatalf("the kernel console is on a serial port, which the agent owns: %q", cmdline)
	}
	if got := guest(name, "systemctl is-active backroom-agent.service"); got != "active" {
		t.Fatalf("backroom-agent.service is %q", got)
	}
	// The root grew from the 4 GiB image to the VM's 6 GiB disk (ext4 overhead
	// leaves a little under; 5 GiB is well past the image's own size).
	kb, err := strconv.Atoi(guest(name, "df -k --output=size / | tail -n 1 | tr -d ' '"))
	if err != nil || kb < 5<<20 {
		t.Fatalf("root filesystem is %d KiB (%v); it should have grown to the 6 GiB disk", kb, err)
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
