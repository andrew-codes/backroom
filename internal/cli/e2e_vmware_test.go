//go:build !windows

package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/comtest"
)

// The vmware driver runs through the real CLI, without VMware. As in
// e2e_desktop_test.go the test binary plays the tool and the guest: a fake vmrun
// that knows a VM is running by its guest's process, and a guest that serves the
// real agent behind a stand-in for VMware's serial port.
const (
	envFakeVmrun       = "BACKROOM_FAKE_VMRUN"
	envFakeVMwareGuest = "BACKROOM_FAKE_VMWARE_GUEST"
)

// vmwareGuestSilence is how long the guest leaves its serial port unread. It is
// longer than the 2 seconds after which `up` used to hang up and dial again.
const vmwareGuestSilence = 3 * time.Second

func init() {
	switch {
	case os.Getenv(envFakeVMwareGuest) != "":
		os.Exit(fakeVMwareGuestMain(os.Getenv(envFakeVMwareGuest)))
	case os.Getenv(envFakeVmrun) != "":
		os.Exit(fakeVmrunMain(os.Args[1:]))
	}
}

func fakeVMwareGuestMain(sock string) int {
	port := comtest.NewVMware()
	port.FirmwareDone()
	time.AfterFunc(vmwareGuestSilence, func() { _ = agent.Serve(context.Background(), port.Open()) })
	return fakeFail("%v", port.Listen(sock))
}

// fakeVmrunMain implements the vmrun commands the test needs: -T <product>
// followed by start, stop, list or deleteVM.
func fakeVmrunMain(args []string) int {
	pidFile := func(vmx string) string { return vmx + ".pid" }
	switch args[2] {
	case "start":
		vmx := args[3]
		data, err := os.ReadFile(vmx) //nolint:gosec // a test path
		if err != nil {
			return fakeFail("%v", err)
		}
		keys := map[string]string{}
		for line := range strings.Lines(string(data)) {
			k, v, _ := strings.Cut(strings.TrimSpace(line), " = ")
			keys[k], _ = strconv.Unquote(v)
		}
		if keys["serial0.tryNoRxLoss"] != "TRUE" {
			return fakeFail("the stand-in port is the one VMware has with serial0.tryNoRxLoss on")
		}
		self, _ := os.Executable()
		cmd := osexec.Command(self) //nolint:gosec // the test binary
		cmd.Env = append(os.Environ(), envFakeVMwareGuest+"="+keys["serial0.fileName"])
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return fakeFail("%v", err)
		}
		_ = os.WriteFile(pidFile(vmx), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	case "stop":
		data, err := os.ReadFile(pidFile(args[3]))
		if err != nil {
			return fakeFail("Error: The virtual machine is not powered on: %s", args[3])
		}
		pid, _ := strconv.Atoi(string(data))
		_ = syscall.Kill(pid, syscall.SIGKILL)
		_ = os.Remove(pidFile(args[3]))
	case "list":
		running, _ := filepath.Glob(filepath.Join(os.Getenv("BACKROOM_HOME"), "vmware", "*", "*.vmx.pid"))
		fmt.Printf("Total running VMs: %d\n", len(running))
		for _, p := range running {
			fmt.Println(strings.TrimSuffix(p, ".pid"))
		}
	case "deleteVM":
		_ = os.Remove(args[3])
	default:
		return fakeFail("unsupported command %s", args[2])
	}
	return 0
}

// Intent: `up` on vmware reaches a guest that starts to read its serial port
// only after backroom's first connection, also when VMware never notices that a
// client left while nothing read the port. The copy mount, command and copy that
// follow at once find the port again (decision 0087).
func TestE2EVMwareUpReachesAGuestThatReadsItsPortLate(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.MkdirTemp("", "bkw") // t.TempDir can pass the length limit of a socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	write := func(name, body string, mode os.FileMode) string {
		t.Helper()
		p := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Setenv("BACKROOM_HOME", home)
	t.Setenv("BACKROOM_BOOT_TIMEOUT", "10s")
	t.Setenv("BACKROOM_VMRUN", write("vmrun", "#!/bin/sh\nexec "+strconv.Quote(self)+" \"$@\"\n", 0o700))
	t.Setenv(envFakeVmrun, "1")
	// A binary built with -race sleeps for a second when it exits.
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")

	var image bytes.Buffer
	tw := tar.NewWriter(&image)
	for name, body := range map[string]string{
		"manifest.json": `{"schema":1,"arch":"` + runtime.GOARCH + `","disk":"base.vmdk","disk_format":"vmdk"}`,
		"base.vmdk":     "disk",
	} {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	archive := write("img.tar", image.String(), 0o600)
	seed := write("shared/seed.txt", "seed", 0o600)
	mounted := filepath.Join(home, "mounted")
	cfg := write("backroom.yaml", "version: 1\nname: web\nbackend: vmware\nimage: {name: vm, tag: test}\n"+
		"mounts:\n  - {source: "+filepath.Dir(seed)+", target: "+mounted+", mode: copy}\n", 0o600)

	run := func(args ...string) (int, string) {
		t.Helper()
		var o, e bytes.Buffer
		start := time.Now()
		code := Execute(append([]string{"-c", cfg}, args...), &o, &e)
		t.Logf("$ backroom %s\n%s%s[exit %d after %.1fs]", strings.Join(args, " "), o.String(), e.String(), code, time.Since(start).Seconds())
		return code, o.String()
	}
	if code, _ := run("image", "import", archive, "vm:test"); code != ExitOK {
		t.Fatal("image import failed")
	}
	t.Cleanup(func() { run("down") })
	if code, out := run("-o", "json", "up"); code != ExitOK || !strings.Contains(out, `"running"`) {
		t.Fatal("up did not reach the guest")
	}
	if got, err := os.ReadFile(filepath.Join(mounted, "seed.txt")); string(got) != "seed" {
		t.Errorf("the copy mount holds %q, %v", got, err)
	}
	if code, out := run("exec", "web", "--", "echo", "hello"); code != ExitOK || out != "hello\n" {
		t.Error("exec right after up failed")
	}
	copied := filepath.Join(home, "copied.txt")
	if code, _ := run("cp", seed, "web:"+copied); code != ExitOK {
		t.Error("cp right after exec failed")
	}
	if got, err := os.ReadFile(copied); string(got) != "seed" {
		t.Errorf("cp left %q, %v", got, err)
	}
	if code, _ := run("down"); code != ExitOK {
		t.Error("down failed")
	}
	if _, err := os.Stat(filepath.Join(home, "vmware", "web")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the VM's directory is still there: %v", err)
	}
}
