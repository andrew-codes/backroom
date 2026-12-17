package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/portfwd"
)

// Environment for the Firecracker end-to-end test.
const (
	// envE2EFirecrackerImage is a bundle built by images/firecracker/build.sh.
	envE2EFirecrackerImage = "BACKROOM_E2E_FIRECRACKER_IMAGE"
	// envE2EFirecrackerMaxBoot is the longest accepted boot_ms; default 1000.
	envE2EFirecrackerMaxBoot = "BACKROOM_E2E_FIRECRACKER_MAX_BOOT_MS"
)

// The firecracker driver serves port forwards from its own executable, re-run
// as the hidden helper command. Under go test that executable is this test
// binary, which would otherwise read the helper's arguments as its own and run
// the tests instead, so up fails when the helper never binds.
func init() {
	if len(os.Args) > 1 && os.Args[1] == portfwd.HelperCommand {
		os.Exit(Execute(os.Args[1:], os.Stdout, os.Stderr))
	}
}

// TestE2EFirecrackerGuest drives the real CLI against a real Firecracker
// microVM: image import, up, the boot time, exec, cp, a forwarded port, a
// snapshot, restore and branch, the typed not-supported errors of screenshot
// and input, and down. It needs a Linux host with /dev/kvm, firecracker on
// PATH, and root or passwordless sudo for the tap device. It skips otherwise
// (fails when BACKROOM_E2E_REQUIRE is set).
func TestE2EFirecrackerGuest(t *testing.T) {
	unavailable := func(format string, args ...any) {
		t.Helper()
		if os.Getenv(envE2ERequire) != "" {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}
	img := os.Getenv(envE2EFirecrackerImage)
	if img == "" {
		// No CI runner builds this image, so a missing one is always a skip,
		// even with BACKROOM_E2E_REQUIRE set for the qemu test.
		t.Skipf("%s not set; build one with images/firecracker/build.sh", envE2EFirecrackerImage)
	}
	if _, err := osexec.LookPath("firecracker"); err != nil && os.Getenv("BACKROOM_FIRECRACKER_BIN") == "" {
		unavailable("firecracker not on PATH")
	}
	if f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0); err != nil {
		unavailable("/dev/kvm: %v", err)
	} else {
		_ = f.Close()
	}
	if os.Geteuid() != 0 {
		if err := osexec.Command("sudo", "-n", "true").Run(); err != nil {
			unavailable("the tap device needs root or passwordless sudo")
		}
	}
	maxBoot := int64(1000)
	if v := os.Getenv(envE2EFirecrackerMaxBoot); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatalf("%s: %v", envE2EFirecrackerMaxBoot, err)
		}
		maxBoot = n
	}

	home, err := os.MkdirTemp("", "brf")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKROOM_HOME", home)
	cfg := filepath.Join(home, "backroom.yaml")
	const name = "e2e-fc"
	port := freePort(t)
	seed := filepath.Join(home, "seed")
	if err := os.MkdirAll(seed, 0o755); err != nil { //nolint:gosec // test fixture
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "hello"), []byte("copied data\n"), 0o644); err != nil { //nolint:gosec // test fixture
		t.Fatal(err)
	}
	yaml := `version: 1
name: ` + name + `
backend: firecracker
image: {name: e2e-firecracker, tag: test}
resources: {cpus: 1, memory: 256MiB, disk: 1GiB}
mounts:
  - {source: ` + seed + `, target: /seed, mode: copy}
ports:
  - {host: ` + strconv.Itoa(port) + `, guest: 8080}
provision:
  - name: marker
    run: cat /seed/hello > /tmp/marker
`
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

	if code, _, _ := run("image", "import", img, "e2e-firecracker:test"); code != ExitOK {
		t.Fatal("image import failed")
	}
	start := time.Now()
	if code, _, _ := run("up"); code != ExitOK {
		t.Fatal("up failed")
	}
	t.Logf("backroom up took %s end to end", time.Since(start))
	vmJSON := filepath.Join(home, "firecracker", "vms", name, "vm.json")
	data, err := os.ReadFile(vmJSON) //nolint:gosec // test path
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		BootMillis int64 `json:"boot_ms"`
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	t.Logf("boot_ms = %d (firecracker launched to guest agent answering)", rec.BootMillis)
	if rec.BootMillis <= 0 || rec.BootMillis > maxBoot {
		t.Errorf("boot_ms = %d, want 1..%d", rec.BootMillis, maxBoot)
	}

	if code, out, _ := run("exec", name, "--", "uname", "-s"); code != ExitOK || out != "Linux\n" {
		t.Fatalf("exec: code=%d out=%q", code, out)
	}
	if code, out, _ := run("exec", name, "--", "cat", "/tmp/marker"); code != ExitOK || out != "copied data\n" {
		t.Fatalf("provision or copy mount did not run: code=%d out=%q", code, out)
	}
	if code, out, errOut := run("exec", name, "--", "sh", "-c", "echo oops >&2; exit 3"); code != 3 || out != "" || errOut != "oops\n" {
		t.Fatalf("exit code: code=%d out=%q err=%q", code, out, errOut)
	}
	// cp both ways.
	src := filepath.Join(home, "up.txt")
	_ = os.WriteFile(src, []byte("host to guest\n"), 0o600)
	if code, _, _ := run("cp", src, name+":/tmp/up.txt"); code != ExitOK {
		t.Fatal("cp to the guest failed")
	}
	back := filepath.Join(home, "back.txt")
	if code, _, _ := run("cp", name+":/tmp/up.txt", back); code != ExitOK {
		t.Fatal("cp from the guest failed")
	}
	if got, _ := os.ReadFile(back); string(got) != "host to guest\n" { //nolint:gosec // test path
		t.Errorf("round trip = %q", got)
	}

	// A forwarded port reaches a listener in the guest.
	if code, _, _ := run("exec", name, "--", "sh", "-c", `setsid sh -c 'while :; do echo pong | nc -l -p 8080; done' >/dev/null 2>&1 &`); code != ExitOK {
		t.Fatal("could not start the guest listener")
	}
	var pong string
	for range 30 {
		if c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second); err == nil {
			b, _ := io.ReadAll(io.LimitReader(c, 16))
			_ = c.Close()
			if pong = strings.TrimSpace(string(b)); pong != "" {
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if pong != "pong" {
		t.Errorf("forwarded port answered %q, want pong", pong)
	}

	// No display: the typed error, not a crash and not "not implemented".
	code, _, errOut := run("-o", "json", "screenshot", name, "--file", filepath.Join(home, "x.png"))
	if code != ExitError || !strings.Contains(errOut, `"code":"not_supported"`) {
		t.Errorf("screenshot: code=%d err=%q", code, errOut)
	}
	code, _, errOut = run("-o", "json", "input", "key", name, "a")
	if code != ExitError || !strings.Contains(errOut, `"code":"not_supported"`) {
		t.Errorf("input: code=%d err=%q", code, errOut)
	}

	// Snapshot, change, restore, branch.
	if code, _, _ := run("snapshot", "create", "clean", "--stop"); code != ExitOK {
		t.Fatal("snapshot failed")
	}
	if code, _, _ := run("up"); code != ExitOK {
		t.Fatal("up after snapshot failed")
	}
	if code, _, _ := run("exec", name, "--", "sh", "-c", "echo dirty > /tmp/dirty"); code != ExitOK {
		t.Fatal("exec failed")
	}
	if code, _, _ := run("restore", "clean", "--stop"); code != ExitOK {
		t.Fatal("restore failed")
	}
	if code, _, _ := run("branch", name+"-b", "--stop"); code != ExitOK {
		t.Fatal("branch failed")
	}
	if code, _, _ := run("down", name+"-b"); code != ExitOK {
		t.Fatal("down of the branch failed")
	}
	if code, _, _ := run("down"); code != ExitOK {
		t.Fatal("down failed")
	}
	if code, _, errOut := run("status"); code != ExitError || !strings.Contains(errOut, "not found") {
		t.Fatalf("status after down: code=%d err=%q", code, errOut)
	}
}
