//go:build windows && hyperv_integration

package cli

import (
	"bytes"
	"net"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
)

// TestE2EHyperVLinuxMountsProvisionPorts drives mounts (share and copy),
// provision (shell and user) and a port range against a real Linux guest on
// Hyper-V. It needs an elevated session: SMB shares, a local user, a firewall
// rule and netsh port proxies are all admin-only. The image must have the
// cifs kernel module and the Hyper-V integration services, and busybox nc.
// It skips unless BACKROOM_E2E_HYPERV_IMAGE is set and the guest is Linux.
func TestE2EHyperVLinuxMountsProvisionPorts(t *testing.T) {
	img := os.Getenv(envHyperVImage)
	if img == "" || os.Getenv(envHyperVGuest) == "windows" {
		t.Skipf("needs %s and a Linux guest", envHyperVImage)
	}
	// IsInRole with a string looks up a group of that name, and there is no
	// group called Administrator, so the check must use the built-in role.
	if out, err := osexec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command",
		"if (-not ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'not elevated' }").CombinedOutput(); err != nil {
		t.Skipf("mounts and ports need an elevated session: %v: %s", err, out)
	}

	home := t.TempDir()
	t.Setenv("BACKROOM_HOME", home)
	t.Setenv(backend.EnvBootTimeout, "5m")
	shared, copied := filepath.Join(home, "shared"), filepath.Join(home, "copied")
	for _, d := range []string{shared, copied} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(shared, "from-host.txt"), []byte("host says hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copied, "seed.txt"), []byte("copied seed"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(home, "backroom.yaml")
	const name = "e2e-hyperv-setup"
	yaml := "version: 1\nname: " + name + "\nimage: {name: e2e-hyperv, tag: test}\nresources: {cpus: 2, memory: 2GiB, disk: 1GiB}\n" +
		"mounts:\n" +
		"  - {source: '" + shared + "', target: /mnt/shared}\n" +
		"  - {source: '" + copied + "', target: /opt/copied, mode: copy}\n" +
		"ports:\n  - {host: 18080-18081, guest: 18080-18081}\n" +
		"provision:\n  - {name: marker, run: 'id -un > /root/provisioned', shell: bash}\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Execute([]string{"-c", cfg, "down"}, &bytes.Buffer{}, &bytes.Buffer{}) })

	run := func(args ...string) (int, string) {
		t.Helper()
		var o, e bytes.Buffer
		code := Execute(append([]string{"-c", cfg}, args...), &o, &e)
		t.Logf("backroom %s -> %d\n%s%s", strings.Join(args, " "), code, o.String(), e.String())
		return code, o.String()
	}
	guest := func(script string) string {
		t.Helper()
		code, out := run("exec", name, "--", "sh", "-c", script)
		if code != ExitOK {
			t.Fatalf("guest command %q failed with %d", script, code)
		}
		return strings.TrimSpace(out)
	}

	if code, _ := run("image", "import", img, "e2e-hyperv:test"); code != ExitOK {
		t.Fatal("image import failed")
	}
	if code, _ := run("up"); code != ExitOK {
		t.Fatal("up failed")
	}
	if got := guest("cat /mnt/shared/from-host.txt"); got != "host says hi" {
		t.Errorf("share read = %q", got)
	}
	guest("echo guest says hi > /mnt/shared/from-guest.txt")
	if data, err := os.ReadFile(filepath.Join(shared, "from-guest.txt")); err != nil || strings.TrimSpace(string(data)) != "guest says hi" {
		t.Errorf("share write reached the host as %q, %v", data, err)
	}
	if got := guest("cat /opt/copied/seed.txt"); got != "copied seed" {
		t.Errorf("copy = %q", got)
	}
	if got := guest("cat /root/provisioned"); got != "root" {
		t.Errorf("provision marker = %q", got)
	}

	guest("(echo hello-from-guest | nc -l -p 18081 >/dev/null 2>&1 &)")
	var got string
	for range 20 {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:18081", 2*time.Second)
		if err == nil {
			buf := make([]byte, 64)
			n, _ := conn.Read(buf)
			_ = conn.Close()
			got = strings.TrimSpace(string(buf[:n]))
			break
		}
		time.Sleep(time.Second)
	}
	if got != "hello-from-guest" {
		t.Errorf("forwarded port read %q", got)
	}

	if code, _ := run("down"); code != ExitOK {
		t.Fatal("down failed")
	}
	out, err := osexec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command",
		"(Get-SmbShare -Name 'brm-*' -ErrorAction SilentlyContinue | Measure-Object).Count; (Get-LocalUser -Name 'brm-*' -ErrorAction SilentlyContinue | Measure-Object).Count; (netsh interface portproxy show v4tov4 | Select-String 18081 | Measure-Object).Count").Output()
	if err != nil || strings.Join(strings.Fields(string(out)), " ") != "0 0 0" {
		t.Errorf("host objects left after down (shares, users, proxies): %q, %v", out, err)
	}
}
