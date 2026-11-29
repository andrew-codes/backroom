package firecracker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestRealFirecrackerAcceptsTheConfiguration runs a real firecracker binary
// (BACKROOM_REAL_FIRECRACKER=/path/to/firecracker) and checks that every
// configuration call of Boot is accepted. The kernel is a dummy file, so the
// start action itself must be the one call that fails: that shows the machine,
// boot source, drive, network and vsock payloads all passed the monitor's own
// validation, on a host with or without KVM. It is skipped without the binary.
func TestRealFirecrackerAcceptsTheConfiguration(t *testing.T) {
	bin := os.Getenv("BACKROOM_REAL_FIRECRACKER")
	if bin == "" {
		t.Skip("set BACKROOM_REAL_FIRECRACKER to a firecracker binary to run this")
	}
	dir := shortDir(t)
	sock := filepath.Join(dir, "api.sock")
	cmd := exec.Command(bin, "--api-sock", sock, "--id", "bkreal") //nolint:gosec // test binary named by the developer
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	for _, f := range []string{"vmlinux", "initrd.img", "disk.img"} {
		if err := os.WriteFile(filepath.Join(dir, f), make([]byte, 4096), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := NewClient(sock)
	if err := c.WaitReady(context.Background(), 10*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	err := c.Boot(context.Background(), Config{
		Kernel: filepath.Join(dir, "vmlinux"), Initrd: filepath.Join(dir, "initrd.img"),
		BootArgs: "console=ttyS0 reboot=k panic=1 pci=off root=/dev/vda rw ip=172.16.0.2::172.16.0.1:255.255.255.252::eth0:off",
		Disk:     filepath.Join(dir, "disk.img"), CPUs: 2, MemoryMiB: 256,
		Net:      &NetDevice{Tap: "bkfc0", MAC: "06:00:ac:10:00:02"},
		VsockUDS: filepath.Join(dir, "vsock.sock"),
	})
	var ae *Error
	if !errors.As(err, &ae) {
		t.Fatalf("Boot returned %v; want the start action to fail on a dummy kernel", err)
	}
	if ae.Path != "/actions" {
		t.Fatalf("firecracker rejected %s: %v", ae.Path, err)
	}
	t.Logf("every configuration call was accepted; the start action said: %v", err)
	st, err := c.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("instance state: %+v", st)
}
