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
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
)

// Environment for the end-to-end test.
const (
	// envE2EImage is the path to a bundle built by images/minimal/build.sh.
	envE2EImage = "BACKROOM_E2E_IMAGE"
	// envE2ERequire turns "cannot run here" skips into failures, for CI.
	envE2ERequire = "BACKROOM_E2E_REQUIRE"
)

// minimalImage returns the path to the bundle of images/minimal/build.sh, and
// logs which accelerator its guest gets. Without the bundle or QEMU the test
// skips, or fails when BACKROOM_E2E_REQUIRE is set.
func minimalImage(t *testing.T) string {
	t.Helper()
	unavailable := func(format string, args ...any) {
		t.Helper()
		if os.Getenv(envE2ERequire) != "" {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}
	img := os.Getenv(envE2EImage)
	if img == "" {
		unavailable("%s not set; build one with images/minimal/build.sh", envE2EImage)
	}
	for _, bin := range []string{"qemu-system-x86_64", "qemu-img"} {
		if _, err := osexec.LookPath(bin); err != nil {
			unavailable("%s not on PATH", bin)
		}
	}
	if f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0); err == nil {
		_ = f.Close()
		t.Log("accelerator: kvm")
	} else {
		t.Logf("accelerator: tcg (/dev/kvm: %v)", err)
	}
	return img
}

// TestE2EGuestLifecycle drives the real CLI against a real QEMU guest:
// image import, up, status, list, exec, screenshot, down. It uses KVM when
// /dev/kvm is usable and falls back to TCG, and skips when the image or QEMU
// is missing (fails instead when BACKROOM_E2E_REQUIRE is set).
func TestE2EGuestLifecycle(t *testing.T) {
	img := minimalImage(t)

	// Unix socket paths are length limited, so keep the state dir short.
	home, err := os.MkdirTemp("", "brk")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKROOM_HOME", home)
	t.Setenv(backend.EnvBootTimeout, "4m")
	cfg := filepath.Join(home, "backroom.yaml")
	const name = "e2e-guest"
	port := freePorts(t)
	writeShares(t, home)
	if err := os.WriteFile(cfg, []byte(featureYAML(name, "e2e-minimal", "", port, home)), 0o600); err != nil {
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

	if code, _, _ := run("image", "import", img, "e2e-minimal:test"); code != ExitOK {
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

	if code, out, _ := run("exec", name, "--", "echo", "hello from the guest"); code != ExitOK || out != "hello from the guest\n" {
		t.Fatalf("exec echo: code=%d out=%q", code, out)
	}
	if code, out, _ := run("exec", name, "--", "uname", "-s"); code != ExitOK || out != "Linux\n" {
		t.Fatalf("exec uname: code=%d out=%q", code, out)
	}
	if code, out, errOut := run("exec", name, "--", "sh", "-c", "echo oops >&2; exit 3"); code != 3 || out != "" || errOut != "oops\n" {
		t.Fatalf("exec exit code: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, out, _ := run("exec", "--env", "GREETING=hi", name, "--", "sh", "-c", "echo $GREETING"); code != ExitOK || out != "hi\n" {
		t.Fatalf("exec env: code=%d out=%q", code, out)
	}

	checkGuestFeatures(t, name, home, port, run)
	checkLinuxClockAfterPause(t, run, name, 8*time.Second)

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
	b := pic.Bounds()
	if b.Dx() < 320 || b.Dy() < 200 {
		t.Errorf("screenshot is %dx%d", b.Dx(), b.Dy())
	}
	// The console shows boot text, so the picture must not be one flat colour.
	first := [4]uint32{}
	first[0], first[1], first[2], first[3] = pic.At(0, 0).RGBA()
	varied := false
	for y := 0; y < b.Dy() && !varied; y++ {
		for x := 0; x < b.Dx(); x++ {
			r, g, bl, a := pic.At(x, y).RGBA()
			if [4]uint32{r, g, bl, a} != first {
				varied = true
				break
			}
		}
	}
	if !varied {
		t.Error("screenshot is a single flat colour; the guest console should show text")
	}

	if code, _, _ := run("down"); code != ExitOK {
		t.Fatal("down failed")
	}
	if code, _, errOut := run("status"); code != ExitError || !strings.Contains(errOut, "not found") {
		t.Fatalf("status after down: code=%d err=%q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(home, "vms", name)); !os.IsNotExist(err) {
		t.Errorf("vm directory survived down: %v", err)
	}
}

// TestE2EGuestGetsTheWholeImageDisk boots the minimal guest from a bundle that
// also ships a 24 GiB disk, which is bigger than the 20 GiB a definition gets by
// default. With no resources.disk the guest has to see all 24 GiB: a shorter disk
// loses the end of the image, where Linux keeps the backup partition table and
// Windows its files. A written size below the image's is refused by doctor and
// by up in the same words, before a VM exists. The reason is in
// agent-docs/decisions/0065-qemu-never-cuts-the-image-disk.md.
func TestE2EGuestGetsTheWholeImageDisk(t *testing.T) {
	img := minimalImage(t)
	home, err := os.MkdirTemp("", "brk")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKROOM_HOME", home)
	t.Setenv(backend.EnvBootTimeout, "4m")
	const name = "e2e-disk"
	cfg := filepath.Join(home, "backroom.yaml")
	t.Cleanup(func() {
		Execute([]string{"-c", cfg, "down"}, &bytes.Buffer{}, &bytes.Buffer{})
		_ = os.RemoveAll(home)
	})
	define := func(disk string) {
		t.Helper()
		yaml := "version: 1\nname: " + name + "\nbackend: qemu\nimage: {name: e2e-big, tag: test}\nresources: {cpus: 1, memory: 512MiB" + disk + "}\n"
		if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (code int, all string) {
		t.Helper()
		var o, e bytes.Buffer
		code = Execute(append([]string{"-c", cfg}, args...), &o, &e)
		t.Logf("backroom %s -> %d\n%s%s", strings.Join(args, " "), code, o.String(), e.String())
		return code, o.String() + e.String()
	}

	define("")
	if code, _ := run("image", "import", withDisk(t, img, "24G"), "e2e-big:test"); code != ExitOK {
		t.Fatal("image import failed")
	}
	if _, out := run("doctor"); !strings.Contains(out, "a 24GiB disk (the image's own size)") {
		t.Error("doctor does not report the size of the image's disk")
	}
	if code, _ := run("up"); code != ExitOK {
		t.Fatal("up failed")
	}
	// 24 GiB in the 512 byte sectors the kernel counts in.
	if code, out := run("exec", name, "--", "cat", "/sys/class/block/vda/size"); code != ExitOK || out != "50331648\n" {
		t.Errorf("the guest's disk has %q sectors (exit %d), want 50331648", out, code)
	}
	if code, _ := run("down"); code != ExitOK {
		t.Fatal("down failed")
	}

	define(", disk: 20GiB")
	const refusal = "resources.disk 20GiB is smaller than the image's disk (24GiB)"
	for _, command := range []string{"doctor", "up"} {
		if code, out := run(command); code != ExitError || !strings.Contains(out, refusal) {
			t.Errorf("%s: exit %d, want %d and %q", command, code, ExitError, refusal)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "vms", name)); !os.IsNotExist(err) {
		t.Errorf("the refused up left a VM directory: %v", err)
	}
}

// withDisk repacks a bundle that boots its own kernel with an empty qcow2 disk
// of the given size beside it, and returns the new bundle's path.
func withDisk(t *testing.T, img, size string) string {
	t.Helper()
	dir := t.TempDir()
	tool := func(name string, args ...string) {
		t.Helper()
		if out, err := osexec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
		}
	}
	tool("tar", "-C", dir, "-xzf", img)
	tool("qemu-img", "create", "-f", "qcow2", filepath.Join(dir, "disk.qcow2"), size)
	path := filepath.Join(dir, "manifest.json")
	var manifest map[string]any
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["disk"], manifest["disk_format"] = "disk.qcow2", "qcow2"
	if data, err = json.Marshal(manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "bundle.tar.gz")
	tool("tar", "-C", dir, "-czf", out, ".")
	return out
}
