//go:build windows && hyperv_integration

package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/png"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
)

// Environment for the Hyper-V end-to-end test.
const (
	// envHyperVImage is the path to a bundle with a vhdx disk and the backroom
	// agent on COM1; see docs/backends.
	envHyperVImage = "BACKROOM_E2E_HYPERV_IMAGE"
	// envHyperVGuest is "windows" or "linux" (the default); it picks the commands exec runs.
	envHyperVGuest = "BACKROOM_E2E_HYPERV_GUEST"
	// envHyperVRequire turns "cannot run here" skips into failures, for CI.
	envHyperVRequire = "BACKROOM_E2E_REQUIRE"
)

// TestE2EHyperVGuestLifecycle drives the real CLI against a real Hyper-V
// guest: image import, up, status, list, exec, screenshot, down. It needs an
// elevated session (or Hyper-V Administrators) and skips, or fails when
// BACKROOM_E2E_REQUIRE is set, if the image or Hyper-V is missing. The build tag
// keeps it out of ordinary runs; the hosted Linux-guest job in
// .github/workflows/hyperv.yml sets it. Windows guests are run by hand.
func TestE2EHyperVGuestLifecycle(t *testing.T) {
	unavailable := func(format string, args ...any) {
		t.Helper()
		if os.Getenv(envHyperVRequire) != "" {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}
	img := os.Getenv(envHyperVImage)
	if img == "" {
		unavailable("%s not set; see docs/backends for how to build a Hyper-V image", envHyperVImage)
	}
	if out, err := osexec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command",
		"Get-VM | Out-Null").CombinedOutput(); err != nil {
		unavailable("Hyper-V is not usable here (is the role enabled and is this session elevated?): %v: %s", err, out)
	}

	home, err := os.MkdirTemp("", "brk")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKROOM_HOME", home)
	t.Setenv(backend.EnvBootTimeout, "5m")
	cfg := filepath.Join(home, "backroom.yaml")
	const name = "e2e-hyperv"
	yaml := "version: 1\nname: " + name + "\nimage: {name: e2e-hyperv, tag: test}\nresources: {cpus: 2, memory: 2GiB, disk: 1GiB}\n"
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

	if code, _, _ := run("image", "import", img, "e2e-hyperv:test"); code != ExitOK {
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

	echo := []string{"echo", "hello from the guest"}
	fail := []string{"sh", "-c", "echo oops >&2; exit 3"}
	long := []string{"sh", "-c", "seq 1 5000; exit 4"}
	if os.Getenv(envHyperVGuest) == "windows" {
		echo = []string{"cmd", "/c", "echo hello from the guest"}
		fail = []string{"cmd", "/c", "echo oops 1>&2 & exit 3"}
		long = []string{"cmd", "/c", "(for /l %i in (1,1,5000) do @echo %i) & exit /b 4"}
	}
	if code, out, _ := run(append([]string{"exec", name, "--"}, echo...)...); code != ExitOK || strings.TrimSpace(out) != "hello from the guest" {
		t.Fatalf("exec echo: code=%d out=%q", code, out)
	}
	if code, _, errOut := run(append([]string{"exec", name, "--"}, fail...)...); code != 3 || !strings.Contains(errOut, "oops") {
		t.Fatalf("exec exit code: code=%d err=%q", code, errOut)
	}
	// The whole output arrives before the exit code, however long COM1 takes
	// to carry it (decision 0071). COM1 takes over 10 s for these 23,893
	// bytes, so most of them leave the guest after the command exited.
	var lines strings.Builder
	for i := 1; i <= 5000; i++ {
		fmt.Fprintf(&lines, "%d\n", i)
	}
	if code, out, _ := run(append([]string{"exec", name, "--"}, long...)...); code != 4 || strings.ReplaceAll(out, "\r\n", "\n") != lines.String() {
		t.Fatalf("exec of 5000 lines: code=%d, got %d of %d bytes", code, len(strings.ReplaceAll(out, "\r\n", "\n")), lines.Len())
	}
	if os.Getenv(envHyperVGuest) != "windows" {
		agentPortIsPolled(t, run, name)
		typeLongCommandAtConsole(t, run, name)
		checkLinuxClockAfterPause(t, run, name, 8*time.Second)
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
	if b := pic.Bounds(); b.Dx() < 320 || b.Dy() < 200 {
		t.Errorf("screenshot is %dx%d", b.Dx(), b.Dy())
	}

	if code, _, _ := run("down"); code != ExitOK {
		t.Fatal("down failed")
	}
	if out, err := osexec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command",
		"(Get-VM -Name 'backroom-"+name+"' -ErrorAction SilentlyContinue | Measure-Object).Count").Output(); err != nil || strings.TrimSpace(string(out)) != "0" {
		t.Errorf("vm still defined in Hyper-V after down: %q, %v", out, err)
	}
}

// agentPortIsPolled checks that a Linux guest's kernel polls ttyS0, the
// agent's COM1, instead of taking its interrupt. On the interrupt, a long copy
// held a CPU for tens of seconds at a time with soft lockups and RCU stalls,
// and the agent stalled (decision 0074). The kernel shows a polled UART's IRQ
// as 0. A switch made on the descriptor the agent serves on leaves its reads
// failing with EIO, and systemd then starts the agent again on every boot, so
// the check also wants no restart.
func agentPortIsPolled(t *testing.T, run func(...string) (int, string, string), name string) {
	t.Helper()
	if code, out, _ := run("exec", name, "--", "cat", "/sys/class/tty/ttyS0/irq"); code != ExitOK || strings.TrimSpace(out) != "0" {
		t.Errorf("ttyS0's IRQ is %q (exit %d), want 0: the agent's COM1 still takes its interrupt", strings.TrimSpace(out), code)
	}
	if code, out, _ := run("exec", name, "--", "systemctl", "show", "-p", "NRestarts", "--value", "backroom-agent"); code != ExitOK || strings.TrimSpace(out) != "0" {
		t.Errorf("backroom-agent restarted %q times (exit %d), want 0: switching its UART to polling broke the port it serves on", strings.TrimSpace(out), code)
	}
}

// typeLongCommandAtConsole signs in as root at a Linux guest's text console
// with input, types a 373-character command full of capitals and symbols, and
// reads back what it wrote. input type once failed on Hyper-V past about 28
// lowercase letters, because the whole PowerShell script went on one command
// line. The image's root has no password (images/linux-amd64-disk/inside.sh).
func typeLongCommandAtConsole(t *testing.T, run func(...string) (int, string, string), name string) {
	t.Helper()
	const line = `Backroom Typed This: ABCDEFGHIJKLMNOPQRSTUVWXYZ abcdefghijklmnopqrstuvwxyz 0123456789 ~!@#$%^&*()_+{}|:<>? -=[]\;,./` + "`"
	want := line + " " + line + " " + line
	if code, _, _ := run("input", "type", name, "root"); code != ExitOK {
		t.Fatal("input type root failed")
	}
	if code, _, _ := run("input", "key", name, "enter"); code != ExitOK {
		t.Fatal("input key enter failed")
	}
	// Keys typed before the shell starts reach login instead, so wait for bash on tty1.
	poll(t, "root shell on tty1", func() bool {
		_, out, _ := run("exec", name, "--", "ps", "-t", "tty1", "-o", "comm=")
		return strings.Contains(out, "bash")
	})
	if code, _, _ := run("input", "type", name, "echo '"+want+"' > /tmp/typed"); code != ExitOK {
		t.Fatal("input type of a 373-character command failed")
	}
	if code, _, _ := run("input", "key", name, "enter"); code != ExitOK {
		t.Fatal("input key enter failed")
	}
	poll(t, "the typed command's output", func() bool {
		_, out, _ := run("exec", name, "--", "cat", "/tmp/typed")
		return strings.TrimRight(out, "\r\n") == want
	})
}

// poll calls ok once a second until it returns true, for up to a minute.
func poll(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 60 {
		if ok() {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("no %s after a minute", what)
}
