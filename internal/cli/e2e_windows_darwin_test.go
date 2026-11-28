//go:build darwin && arm64

package cli

import (
	"bytes"
	"encoding/json"
	"image/png"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
)

// envE2EWindowsImage is the path to a Windows 11 ARM64 image bundle (a tar or
// tar.gz with manifest.json, see docs/images/windows-arm64.md). backroom does
// not ship Windows: the tester supplies a licensed image. The test never runs
// where the variable is unset, which includes every fork PR.
const envE2EWindowsImage = "BACKROOM_E2E_WINDOWS_IMAGE"

// envE2EWindowsRequire turns "cannot run here" skips into failures.
const envE2EWindowsRequire = "BACKROOM_E2E_REQUIRE"

// TestE2EWindowsGuestOnMac drives the real CLI against a real Windows 11 ARM64
// guest under QEMU with the hvf accelerator: image import, up, status, list,
// exec, screenshot and down, headless. BACKROOM_E2E_REQUIRE turns a missing
// image or tool into a failure instead of a skip.
func TestE2EWindowsGuestOnMac(t *testing.T) {
	unavailable := func(format string, args ...any) {
		t.Helper()
		if os.Getenv(envE2EWindowsRequire) != "" {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}
	img := os.Getenv(envE2EWindowsImage)
	if img == "" {
		unavailable("%s not set; register a licensed Windows 11 ARM64 image, see docs/images/windows-arm64.md", envE2EWindowsImage)
	}
	for _, bin := range []string{"qemu-system-aarch64", "qemu-img", "swtpm"} {
		if _, err := osexec.LookPath(bin); err != nil {
			unavailable("%s not on PATH; brew install qemu swtpm", bin)
		}
	}

	// Unix socket paths are length limited, so keep the state dir short.
	home, err := os.MkdirTemp("", "brw")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKROOM_HOME", home)
	t.Setenv(backend.EnvBootTimeout, "15m")
	cfg := filepath.Join(home, "backroom.yaml")
	const name = "e2e-windows"
	yaml := "version: 1\nname: " + name + "\nbackend: qemu\nimage: {name: e2e-windows, tag: test}\nresources: {cpus: 4, memory: 4GiB, disk: 64GiB}\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		Execute([]string{"-c", cfg, "down"}, &bytes.Buffer{}, &bytes.Buffer{})
		_ = os.RemoveAll(home)
	})

	run := func(args ...string) (code int, out, errOut string) {
		t.Helper()
		var o, e bytes.Buffer
		code = Execute(append([]string{"-c", cfg}, args...), &o, &e)
		t.Logf("backroom %s -> %d\n%s%s", strings.Join(args, " "), code, o.String(), e.String())
		return code, o.String(), e.String()
	}

	if code, _, _ := run("image", "import", img, "e2e-windows:test"); code != ExitOK {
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

	if code, out, _ := run("exec", name, "--", "cmd", "/c", "echo hello from windows"); code != ExitOK || strings.TrimSpace(out) != "hello from windows" {
		t.Fatalf("exec echo: code=%d out=%q", code, out)
	}
	if code, _, _ := run("exec", name, "--", "cmd", "/c", "exit 3"); code != 3 {
		t.Fatalf("exec exit code: code=%d", code)
	}

	shot := filepath.Join(home, "screen.png")
	if code, _, _ := run("screenshot", name, "--file", shot); code != ExitOK {
		t.Fatal("screenshot failed")
	}
	data, err := os.ReadFile(shot)
	if err != nil {
		t.Fatal(err)
	}
	pic, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("screenshot is not a PNG: %v", err)
	}
	if b := pic.Bounds(); b.Dx() < 640 || b.Dy() < 480 {
		t.Errorf("screenshot is %dx%d", b.Dx(), b.Dy())
	}

	if code, _, _ := run("down"); code != ExitOK {
		t.Fatal("down failed")
	}
	if code, _, errOut := run("status"); code != ExitError || !strings.Contains(errOut, "not found") {
		t.Fatalf("status after down: code=%d err=%q", code, errOut)
	}
}
