//go:build windows && wsl2_integration

package cli

import (
	"bytes"
	"encoding/json"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/wsl"
)

// Environment for the WSL2 end-to-end test.
const (
	// envWSL2Image is the path to a bundle with a rootfs disk, as built by
	// images/wsl2/build.sh; see docs/backends/wsl2.md.
	envWSL2Image = "BACKROOM_E2E_WSL2_IMAGE"
	// envWSL2Require turns "cannot run here" skips into failures, for CI.
	envWSL2Require = "BACKROOM_E2E_REQUIRE"
)

// TestE2EWSL2GuestLifecycle drives the real CLI against a real WSL 2 distro:
// image import, up, status, list, exec (output, exit code), provision, cp both
// ways, snapshot, restore, branch, screenshot and input (not supported), down.
// It needs WSL 2 and skips, or fails when BACKROOM_E2E_REQUIRE is set, if the
// image or WSL is missing. The build tag keeps it out of ordinary runs.
func TestE2EWSL2GuestLifecycle(t *testing.T) {
	unavailable := func(format string, args ...any) {
		t.Helper()
		if os.Getenv(envWSL2Require) != "" {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}
	img := os.Getenv(envWSL2Image)
	if img == "" {
		unavailable("%s not set; build a bundle with images/wsl2/build.sh", envWSL2Image)
	}
	if out, err := osexec.Command("wsl.exe", "--status").CombinedOutput(); err != nil {
		unavailable("WSL is not usable here: %v: %s", err, wsl.Decode(out))
	}

	home, err := os.MkdirTemp("", "brk")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKROOM_HOME", home)
	t.Setenv(backend.EnvBootTimeout, "5m")
	cfg := filepath.Join(home, "backroom.yaml")
	const name = "e2e-wsl2"
	yaml := "version: 1\nname: " + name + "\nbackend: wsl2\nimage: {name: e2e-wsl2, tag: test}\nresources: {cpus: 2, memory: 2GiB, disk: 4GiB}\n" +
		"provision:\n  - name: marker\n    run: echo provisioned > /root/marker\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		Execute([]string{"-c", cfg, "down"}, &bytes.Buffer{}, &bytes.Buffer{})
		Execute([]string{"-c", cfg, "down", name + "-b"}, &bytes.Buffer{}, &bytes.Buffer{})
		_ = os.RemoveAll(home)
	})

	run := func(args ...string) (code int, out, errOut string) {
		t.Helper()
		var o, e bytes.Buffer
		code = Execute(append([]string{"-c", cfg}, args...), &o, &e)
		t.Logf("backroom %s -> %d\n%s%s", strings.Join(args, " "), code, o.String(), e.String())
		return code, o.String(), e.String()
	}

	if code, _, _ := run("image", "import", img, "e2e-wsl2:test"); code != ExitOK {
		t.Fatal("image import failed")
	}
	if code, out, _ := run("-o", "json", "up"); code != ExitOK || !strings.Contains(out, `"running"`) {
		t.Fatal("up failed")
	}
	code, out, _ := run("-o", "json", "status")
	var st backend.Status
	if code != ExitOK || json.Unmarshal([]byte(out), &st) != nil || st.State != backend.StateRunning || st.VM.Name != name {
		t.Fatalf("status: %q", out)
	}
	if code, out, _ := run("list"); code != ExitOK || !strings.Contains(out, name) || !strings.Contains(out, "running") {
		t.Fatalf("list: %q", out)
	}

	if code, out, _ := run("exec", name, "--", "echo", "hello from the guest"); code != ExitOK || strings.TrimSpace(out) != "hello from the guest" {
		t.Fatalf("exec echo: code=%d out=%q", code, out)
	}
	if code, _, errOut := run("exec", name, "--", "sh", "-c", "echo oops >&2; exit 3"); code != 3 || !strings.Contains(errOut, "oops") {
		t.Fatalf("exec exit code: code=%d err=%q", code, errOut)
	}
	if code, out, _ := run("exec", name, "--", "cat", "/root/marker"); code != ExitOK || strings.TrimSpace(out) != "provisioned" {
		t.Fatalf("provision: code=%d out=%q", code, out)
	}

	// cp both ways.
	local := filepath.Join(home, "hello.txt")
	if err := os.WriteFile(local, []byte("from the host"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := run("cp", local, name+":/tmp/hello.txt"); code != ExitOK {
		t.Fatal("cp to guest failed")
	}
	if code, out, _ := run("exec", name, "--", "cat", "/tmp/hello.txt"); code != ExitOK || out != "from the host" {
		t.Fatalf("cp to guest: code=%d out=%q", code, out)
	}
	back := filepath.Join(home, "back.txt")
	if code, _, _ := run("cp", name+":/tmp/hello.txt", back); code != ExitOK {
		t.Fatal("cp from guest failed")
	}
	if got, err := os.ReadFile(back); err != nil || string(got) != "from the host" { //nolint:gosec // test path
		t.Fatalf("cp from guest: %q, %v", got, err)
	}

	// No display: screenshot and input say so, with the not_supported code.
	if code, _, errOut := run("-o", "json", "screenshot", name, "--file", filepath.Join(home, "s.png")); code != ExitError || !strings.Contains(errOut, `"not_supported"`) {
		t.Errorf("screenshot: code=%d err=%q", code, errOut)
	}
	if code, _, errOut := run("-o", "json", "input", "type", name, "x"); code != ExitError || !strings.Contains(errOut, `"not_supported"`) {
		t.Errorf("input: code=%d err=%q", code, errOut)
	}

	// snapshot, restore and branch need the VM stopped; --stop does it.
	if code, _, _ := run("snapshot", "create", "clean", "--stop"); code != ExitOK {
		t.Fatal("snapshot failed")
	}
	if code, out, _ := run("snapshot", "ls"); code != ExitOK || !strings.Contains(out, "clean") {
		t.Fatalf("snapshot ls: %q", out)
	}
	if code, _, _ := run("up"); code != ExitOK {
		t.Fatal("up after snapshot failed")
	}
	if code, _, _ := run("exec", name, "--", "touch", "/root/after-snapshot"); code != ExitOK {
		t.Fatal("touch failed")
	}
	if code, _, _ := run("snapshot", "restore", "clean", "--stop"); code != ExitOK {
		t.Fatal("restore failed")
	}
	if code, _, _ := run("up"); code != ExitOK {
		t.Fatal("up after restore failed")
	}
	if code, _, _ := run("exec", name, "--", "test", "!", "-e", "/root/after-snapshot"); code != ExitOK {
		t.Fatal("restore kept a file written after the snapshot")
	}
	branch := name + "-b"
	if code, _, _ := run("branch", branch, "--stop"); code != ExitOK {
		t.Fatal("branch failed")
	}
	if code, _, _ := run("up", branch); code != ExitOK {
		t.Fatal("up of the branch failed")
	}
	if code, out, _ := run("exec", branch, "--", "cat", "/tmp/hello.txt"); code != ExitOK || out != "from the host" {
		t.Fatalf("branch lost the source's files: code=%d out=%q", code, out)
	}
	if code, _, _ := run("down", branch); code != ExitOK {
		t.Fatal("down of the branch failed")
	}
	if code, _, _ := run("snapshot", "rm", "clean"); code != ExitOK {
		t.Fatal("snapshot rm failed")
	}

	if code, _, _ := run("down"); code != ExitOK {
		t.Fatal("final down failed")
	}
	out2, err := osexec.Command("wsl.exe", "--list", "--quiet").CombinedOutput()
	if err != nil || strings.Contains(wsl.Decode(out2), "backroom-"+name) {
		t.Errorf("distro still registered after down: %q, %v", wsl.Decode(out2), err)
	}
}
