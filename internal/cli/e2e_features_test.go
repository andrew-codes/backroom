//go:build linux || darwin

package cli

import (
	"bytes"
	"fmt"
	"net"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
)

// freePort returns a TCP port nothing listens on right now.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// freePorts returns the first of three consecutive TCP ports nothing listens on.
func freePorts(t *testing.T) int {
	t.Helper()
	for range 50 {
		first := freePort(t)
		ok := first < 65000
		for i := 1; ok && i < 3; i++ {
			l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", first+i))
			if err != nil {
				ok = false
				continue
			}
			_ = l.Close()
		}
		if ok {
			return first
		}
	}
	t.Fatal("no three consecutive free ports")
	return 0
}

// featureYAML is a definition that uses mounts, a forwarded port and
// provisioning, with the shared directory share under home.
//
// The copy mount's source is $BACKROOM_E2E_COPY, set by the test, so the run
// also covers $VAR expansion. The port range is hostPort+1 and hostPort+2.
func featureYAML(name, imageRef, extra string, hostPort int, home string) string {
	return fmt.Sprintf(`version: 1
name: %s
%simage: {name: %s, tag: test}
resources: {cpus: 1, memory: 512MiB, disk: 1GiB}
mounts:
  - {source: %s, target: /mnt/share}
  - {source: %s, target: /mnt/ro, readonly: true}
  - {source: $BACKROOM_E2E_COPY, target: /mnt/copy, mode: copy}
ports:
  - {host: %d, guest: 8080}
  - {host: %d-%d, guest: 8100-8101}
provision:
  - name: marker
    run: echo provisioned > /tmp/marker && cat /mnt/share/from-host >> /tmp/marker
  - name: as-builder
    shell: sh
    user: builder
    run: id -u > /tmp/builder-id && cat /mnt/copy/seed >> /tmp/builder-id
  - name: cleanup
    run: |
      trap 'trap "" TERM; kill 0' EXIT
      sleep 300 &
      echo $PPID > /tmp/agent
`, name, extra, imageRef, filepath.Join(home, "share"), filepath.Join(home, "ro"), hostPort, hostPort+1, hostPort+2)
}

// checkGuestFeatures runs the commands that need mounts, provisioning, port
// forwarding and file copy against a VM that is up. run executes a backroom
// command line; home holds share/ and ro/ as given to featureYAML.
func checkGuestFeatures(t *testing.T, name, home string, hostPort int, run func(args ...string) (int, string, string)) {
	t.Helper()
	// Provisioning ran once, after the mounts were in place.
	if code, out, _ := run("exec", name, "--", "cat", "/tmp/marker"); code != ExitOK || out != "provisioned\nhost data\n" {
		t.Fatalf("provision marker: code=%d out=%q", code, out)
	}
	// A provision step with a shell and a user ran as that user and saw the
	// copy mount, which was copied in before provisioning.
	if code, out, _ := run("exec", name, "--", "cat", "/tmp/builder-id"); code != ExitOK || out != "1000\ncopied data\n" {
		t.Fatalf("user step: code=%d out=%q", code, out)
	}
	// A step that ended with kill 0 ended the process it had started, and the
	// agent that ran it goes on (decision 0085).
	if code, out, _ := run("exec", name, "--", "sh", "-c", `[ "$(cat /tmp/agent)" = $PPID ] && ! ps | grep "[s]leep 300"`); code != ExitOK {
		t.Errorf("after a step that ran kill 0 the agent is another one, or this is left of the step: %q", out)
	}
	// The copy is the guest's own: a guest write does not reach the host, and
	// the host's later changes do not reach the guest.
	if code, _, _ := run("exec", name, "--", "sh", "-c", "echo guest-only > /mnt/copy/guest-file"); code != ExitOK {
		t.Fatal("guest write to the copy failed")
	}
	if _, err := os.Stat(filepath.Join(home, "copy", "guest-file")); err == nil {
		t.Error("a copy mount wrote through to the host")
	}
	// A guest write to a writable mount lands on the host; a read-only mount refuses it.
	if code, _, _ := run("exec", name, "--", "sh", "-c", "echo from-guest > /mnt/share/from-guest"); code != ExitOK {
		t.Fatal("guest write to the mount failed")
	}
	if got, err := os.ReadFile(filepath.Join(home, "share", "from-guest")); err != nil || string(got) != "from-guest\n" {
		t.Errorf("host sees %q, %v", got, err)
	}
	if code, out, _ := run("exec", name, "--", "cat", "/mnt/ro/ro-file"); code != ExitOK || out != "readonly data\n" {
		t.Errorf("read-only mount: code=%d out=%q", code, out)
	}
	if code, _, _ := run("exec", name, "--", "sh", "-c", "echo x > /mnt/ro/new"); code == ExitOK {
		t.Error("a read-only mount accepted a write")
	}

	// cp, both ways, with a file bigger than one transfer chunk.
	payload := bytes.Repeat([]byte("0123456789abcdef"), 40000) // 640 KB
	src := filepath.Join(home, "payload.bin")
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := run("cp", src, name+":/tmp/payload.bin"); code != ExitOK {
		t.Fatal("cp to the guest failed")
	}
	if code, out, _ := run("exec", name, "--", "wc", "-c", "/tmp/payload.bin"); code != ExitOK || !strings.HasPrefix(strings.TrimSpace(out), "640000") {
		t.Fatalf("guest copy: code=%d out=%q", code, out)
	}
	back := filepath.Join(home, "back.bin")
	if code, _, _ := run("cp", name+":/tmp/payload.bin", back); code != ExitOK {
		t.Fatal("cp from the guest failed")
	}
	if got, err := os.ReadFile(back); err != nil || !bytes.Equal(got, payload) {
		t.Errorf("round trip differs (len %d, %v)", len(got), err)
	}
	if code, _, errOut := run("cp", name+":/no/such/file", filepath.Join(home, "x")); code != ExitError || !strings.Contains(errOut, "no such file") {
		t.Errorf("cp of a missing file: code=%d err=%q", code, errOut)
	}

	// Port forwarding: a listener in the guest answers on the host's port.
	if code, _, _ := run("exec", name, "--", "sh", "-c", "echo hello-from-the-guest | nc -l -p 8080 >/dev/null 2>&1 &"); code != ExitOK {
		t.Fatal("cannot start the guest listener")
	}
	addr := fmt.Sprintf("127.0.0.1:%d", hostPort)
	var got string
	for i := 0; i < 20 && got == ""; i++ {
		if c, err := net.DialTimeout("tcp", addr, 2*time.Second); err == nil {
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			buf := make([]byte, 64)
			n, _ := c.Read(buf)
			got = string(buf[:n])
			_ = c.Close()
		}
		if got == "" {
			time.Sleep(500 * time.Millisecond)
		}
	}
	if got != "hello-from-the-guest\n" {
		t.Errorf("forwarded port %s returned %q", addr, got)
	}
	// A port range forwards each host port to the guest port at its offset.
	for i := range 2 {
		if code, _, _ := run("exec", name, "--", "sh", "-c", fmt.Sprintf("echo range-%d | nc -l -p %d >/dev/null 2>&1 &", i, 8100+i)); code != ExitOK {
			t.Fatal("cannot start a guest listener for the range")
		}
		raddr := fmt.Sprintf("127.0.0.1:%d", hostPort+1+i)
		var rgot string
		for j := 0; j < 20 && rgot == ""; j++ {
			if c, err := net.DialTimeout("tcp", raddr, 2*time.Second); err == nil {
				_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
				buf := make([]byte, 64)
				n, _ := c.Read(buf)
				rgot = string(buf[:n])
				_ = c.Close()
			}
			if rgot == "" {
				time.Sleep(500 * time.Millisecond)
			}
		}
		if rgot != fmt.Sprintf("range-%d\n", i) {
			t.Errorf("range port %s returned %q", raddr, rgot)
		}
	}

	// The listeners outlived the shells that started them and have now ended, so
	// they leave the process table (decision 0084).
	var ended string
	for range 20 {
		if _, ended, _ = run("exec", name, "--", "sh", "-c", `grep -h -A 5 "^State:.Z" /proc/[0-9]*/status 2>/dev/null; true`); ended == "" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if ended != "" {
		t.Errorf("processes that have ended stay in the guest's process table:\n%s", ended)
	}
}

// writeShares creates the host directories featureYAML mounts.
func writeShares(t *testing.T, home string) {
	t.Helper()
	t.Setenv("BACKROOM_E2E_COPY", filepath.Join(home, "copy"))
	for p, body := range map[string]string{
		filepath.Join(home, "share", "from-host"): "host data\n",
		filepath.Join(home, "ro", "ro-file"):      "readonly data\n",
		filepath.Join(home, "copy", "seed"):       "copied data\n",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		// A copy keeps file modes and the files are root's in the guest, so
		// the unprivileged provision step can only read what is world-readable.
		if err := os.Chmod(p, 0o644); err != nil { //nolint:gosec // test fixture
			t.Fatal(err)
		}
	}
}

// Environment for the arm64 Linux end-to-end test.
const envE2EArm64Image = "BACKROOM_E2E_ARM64_IMAGE"

// TestE2EArm64LinuxGuestOnQEMU drives the real CLI against an arm64 Linux guest
// under QEMU (backend: qemu), the way an Apple silicon Mac runs it with hvf or
// an arm64 Linux host with kvm: up with mounts, provisioning and a forwarded
// port, then exec, cp and down. The image is built by images/linux-arm64/build.sh.
func TestE2EArm64LinuxGuestOnQEMU(t *testing.T) {
	unavailable := func(format string, args ...any) {
		t.Helper()
		if os.Getenv("BACKROOM_E2E_REQUIRE") != "" {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}
	// Unlike the amd64 test this one has no CI runner, so a missing image is
	// always a skip, even with BACKROOM_E2E_REQUIRE set for the amd64 test.
	img := os.Getenv(envE2EArm64Image)
	if img == "" {
		t.Skipf("%s not set; build one with images/linux-arm64/build.sh", envE2EArm64Image)
	}
	for _, bin := range []string{"qemu-system-aarch64", "qemu-img"} {
		if _, err := osexec.LookPath(bin); err != nil {
			unavailable("%s not on PATH", bin)
		}
	}
	home, err := os.MkdirTemp("", "brk")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKROOM_HOME", home)
	t.Setenv(backend.EnvBootTimeout, "5m")
	cfg := filepath.Join(home, "backroom.yaml")
	const name = "e2e-arm64"
	port := freePorts(t)
	writeShares(t, home)
	if err := os.WriteFile(cfg, []byte(featureYAML(name, "e2e-arm64", "backend: qemu\n", port, home)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		Execute([]string{"-c", cfg, "down"}, &bytes.Buffer{}, &bytes.Buffer{})
		_ = os.RemoveAll(home)
	})
	run := func(args ...string) (int, string, string) {
		t.Helper()
		var o, e bytes.Buffer
		code := Execute(append([]string{"-c", cfg}, args...), &o, &e)
		t.Logf("backroom %s -> %d\n%s%s", strings.Join(args, " "), code, o.String(), e.String())
		return code, o.String(), e.String()
	}
	if code, _, _ := run("image", "import", img, "e2e-arm64:test"); code != ExitOK {
		t.Fatal("image import failed")
	}
	if code, out, _ := run("up"); code != ExitOK || !strings.Contains(out, "running") {
		t.Fatal("up failed")
	}
	if code, out, _ := run("exec", name, "--", "uname", "-m"); code != ExitOK || out != "aarch64\n" {
		t.Fatalf("uname -m: code=%d out=%q", code, out)
	}
	checkGuestFeatures(t, name, home, port, run)
	if code, _, _ := run("down"); code != ExitOK {
		t.Fatal("down failed")
	}
}
