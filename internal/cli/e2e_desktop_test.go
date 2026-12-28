//go:build !windows

package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/backend"
)

// This is an end-to-end test of the virtualbox driver through the real CLI,
// without VirtualBox. The test binary plays two parts when re-run with the
// variables below: a fake VBoxManage that keeps VM state in files, and a fake
// guest that serves the real backroom agent on the unix socket a VM's serial
// port would be wired to. Everything between them is the real code: the CLI,
// the router, the driver, the record, the agent client and the agent.
const (
	envFakeVBox  = "BACKROOM_FAKE_VBOXMANAGE"
	envFakeGuest = "BACKROOM_FAKE_GUEST_SOCKET"
	envFakeState = "BACKROOM_FAKE_VBOX_STATE"
)

func init() {
	switch {
	case os.Getenv(envFakeGuest) != "":
		fakeGuestMain(os.Getenv(envFakeGuest))
		os.Exit(0)
	case os.Getenv(envFakeVBox) != "":
		os.Exit(fakeVBoxMain(os.Args[1:]))
	}
}

// fakeGuestMain serves the agent as VirtualBox serves a guest's serial port: it
// closes a new connection at once while it holds another, and notices only a
// moment later that its client left.
func fakeGuestMain(sock string) {
	l, err := net.Listen("unix", sock)
	if err != nil {
		os.Exit(1)
	}
	var held atomic.Bool
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		if !held.CompareAndSwap(false, true) {
			_ = c.Close()
			continue
		}
		go func() {
			_ = agent.Serve(context.Background(), c)
			time.Sleep(5 * time.Millisecond)
			_ = c.Close()
			held.Store(false)
		}()
	}
}

type fakeVM struct {
	State     string
	Sock      string
	Pid       int
	Snaps     map[string][]byte // snapshot name to the saved marker
	Marker    string
	Registers bool
}

func fakeLoad(name string) (*fakeVM, string) {
	p := filepath.Join(os.Getenv(envFakeState), name+".json")
	var vm fakeVM
	data, err := os.ReadFile(p) //nolint:gosec // a test path
	if err != nil {
		return nil, p
	}
	_ = json.Unmarshal(data, &vm)
	return &vm, p
}

func (v *fakeVM) save(p string) {
	data, _ := json.Marshal(v)
	_ = os.WriteFile(p, data, 0o600)
}

func fakeFail(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, format+"\n", a...)
	return 1
}

// fakeVBoxMain implements the VBoxManage subcommands the driver uses.
func fakeVBoxMain(args []string) int {
	if len(args) == 0 {
		return fakeFail("no command")
	}
	var vmName string
	if len(args) > 1 {
		vmName = args[1]
	}
	switch args[0] {
	case "--version":
		fmt.Println("7.1.0r000000")
	case "createvm":
		name := args[2]
		if vm, _ := fakeLoad(name); vm != nil {
			return fakeFail("already exists")
		}
		_, p := fakeLoad(name)
		(&fakeVM{State: "poweroff", Snaps: map[string][]byte{}}).save(p)
	case "modifyvm":
		vm, p := fakeLoad(vmName)
		for i, a := range args {
			if a == "--uartmode1" {
				vm.Sock = args[i+2]
			}
		}
		vm.save(p)
	case "storagectl", "storageattach":
	case "clonemedium":
		data, err := os.ReadFile(args[2]) //nolint:gosec // a test path
		if err != nil {
			return fakeFail("%v", err)
		}
		_ = os.WriteFile(args[3], data, 0o600)
	case "startvm":
		vm, p := fakeLoad(vmName)
		if vm == nil {
			return fakeFail("Could not find a registered machine named '%s'", vmName)
		}
		self, _ := os.Executable()
		cmd := osexec.Command(self) //nolint:gosec // the test binary
		cmd.Env = append(os.Environ(), envFakeGuest+"="+vm.Sock)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return fakeFail("%v", err)
		}
		vm.State, vm.Pid = "running", cmd.Process.Pid
		vm.save(p)
	case "controlvm":
		vm, p := fakeLoad(vmName)
		switch args[2] {
		case "poweroff", "acpipowerbutton":
			if vm.State != "running" {
				return fakeFail("Machine '%s' is not currently running", vmName)
			}
			_ = syscall.Kill(vm.Pid, syscall.SIGKILL)
			_ = os.Remove(vm.Sock)
			vm.State = "poweroff"
			vm.save(p)
		case "screenshotpng":
			var buf bytes.Buffer
			_ = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 3)))
			_ = os.WriteFile(args[3], buf.Bytes(), 0o600)
		case "keyboardputscancode":
			f, _ := os.OpenFile(filepath.Join(os.Getenv(envFakeState), "keys.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // a test path
			_, _ = fmt.Fprintln(f, strings.Join(args[3:], " "))
			_ = f.Close()
		}
	case "list":
		entries, _ := os.ReadDir(os.Getenv(envFakeState))
		for _, e := range entries {
			name, ok := strings.CutSuffix(e.Name(), ".json")
			if !ok {
				continue
			}
			vm, _ := fakeLoad(name)
			if args[1] == "vms" || vm.State == "running" {
				fmt.Printf("%q {00000000-0000-0000-0000-000000000000}\n", name)
			}
		}
	case "showvminfo":
		vm, _ := fakeLoad(vmName)
		fmt.Printf("name=%q\nVMState=%q\n", vmName, vm.State)
	case "unregistervm":
		vm, p := fakeLoad(vmName)
		if vm == nil {
			return fakeFail("Could not find a registered machine named '%s'", vmName)
		}
		if vm.State == "running" {
			return fakeFail("cannot unregister a running machine")
		}
		_ = os.Remove(p)
	case "snapshot":
		vm, p := fakeLoad(vmName)
		switch args[2] {
		case "take":
			vm.Snaps[args[3]] = []byte(vm.Marker)
		case "restore":
			vm.Marker = string(vm.Snaps[args[3]])
		case "delete":
			delete(vm.Snaps, args[3])
		}
		vm.save(p)
	case "clonevm":
		src, _ := fakeLoad(vmName)
		_, p := fakeLoad(args[3])
		dup := *src
		dup.State, dup.Snaps = "poweroff", map[string][]byte{}
		dup.save(p)
	default:
		return fakeFail("unsupported command %s", args[0])
	}
	return 0
}

func TestE2EVirtualBoxDriverWithFakeTool(t *testing.T) {
	if _, err := osexec.LookPath("go"); err != nil {
		t.Skip("go not on PATH")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Unix socket paths are length limited, so keep the state dir short.
	home, err := os.MkdirTemp("", "bkv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	state := filepath.Join(home, "fake")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(home, "VBoxManage")
	script := "#!/bin/sh\nexec " + strconv.Quote(self) + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil { //nolint:gosec // an executable test script
		t.Fatal(err)
	}
	t.Setenv("BACKROOM_HOME", home)
	t.Setenv("BACKROOM_VBOXMANAGE", wrapper)
	t.Setenv(envFakeVBox, "1")
	t.Setenv(envFakeState, state)
	// A binary built with -race sleeps for a second when it exits, and this test
	// starts the fake tool well over a hundred times. The race runtime takes the
	// last value of an option, so the caller's own GORACE options stay in force.
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range map[string]string{
		"manifest.json": `{"schema":1,"arch":"` + runtime.GOARCH + `","disk":"base.vmdk","disk_format":"vmdk"}`,
		"base.vmdk":     "disk",
	} {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	archive := filepath.Join(home, "img.tar")
	if err := os.WriteFile(archive, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(home, "backroom.yaml")
	shared := filepath.Join(home, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "seed.txt"), []byte("seed"), 0o600); err != nil {
		t.Fatal(err)
	}
	yaml := "version: 1\nname: web\nbackend: virtualbox\nimage: {name: vb, tag: test}\nresources: {cpus: 1, memory: 512MiB, disk: 1GiB}\n" +
		"ports:\n  - {host: 18080, guest: 80}\n" +
		"mounts:\n  - {source: " + shared + ", target: " + filepath.Join(home, "mounted") + ", mode: copy}\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string, string) {
		t.Helper()
		// The fake mode variables are inherited by the tool process only: the
		// CLI itself runs here, in the test process.
		var o, e bytes.Buffer
		code := Execute(append([]string{"-c", cfg}, args...), &o, &e)
		t.Logf("backroom %s -> %d\n%s%s", strings.Join(args, " "), code, o.String(), e.String())
		return code, o.String(), e.String()
	}
	t.Cleanup(func() { run("down") })

	if code, _, _ := run("image", "import", archive, "vb:test"); code != ExitOK {
		t.Fatal("image import failed")
	}
	if code, out, _ := run("doctor", "--config", cfg); !strings.Contains(out, "VBoxManage") || code != ExitOK {
		t.Errorf("doctor --config: code=%d out=%s", code, out)
	}
	if code, out, _ := run("-o", "json", "up"); code != ExitOK || !strings.Contains(out, `"running"`) {
		t.Fatalf("up: code=%d out=%q", code, out)
	}
	if got, err := os.ReadFile(filepath.Join(home, "mounted", "seed.txt")); string(got) != "seed" {
		t.Errorf("copy mount = %q, %v", got, err)
	}
	code, out, _ := run("-o", "json", "status")
	var st backend.Status
	if code != ExitOK || json.Unmarshal([]byte(out), &st) != nil || st.State != backend.StateRunning {
		t.Fatalf("status: %q", out)
	}
	if code, out, _ := run("ls"); code != ExitOK || !strings.Contains(out, "web") || !strings.Contains(out, "running") {
		t.Fatalf("ls: %q", out)
	}
	if code, out, _ := run("exec", "web", "--", "echo", "hello"); code != ExitOK || out != "hello\n" {
		t.Fatalf("exec: code=%d out=%q", code, out)
	}
	if code, out, errOut := run("exec", "web", "--", "sh", "-c", "echo oops >&2; exit 3"); code != 3 || out != "" || errOut != "oops\n" {
		t.Fatalf("exec exit code: code=%d out=%q err=%q", code, out, errOut)
	}

	src := filepath.Join(home, "payload.txt")
	payload := bytes.Repeat([]byte("payload "), 3*agent.ChunkSize/8) // each piece is a connection of its own
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	guestFile := filepath.Join(home, "guest-payload.txt")
	if code, _, _ := run("cp", src, "web:"+guestFile); code != ExitOK {
		t.Fatal("cp to the guest failed")
	}
	back := filepath.Join(home, "back.txt")
	if code, _, _ := run("cp", "web:"+guestFile, back); code != ExitOK {
		t.Fatal("cp from the guest failed")
	}
	if got, _ := os.ReadFile(back); !bytes.Equal(got, payload) {
		t.Errorf("cp round trip gave %d bytes that differ from the %d sent", len(got), len(payload))
	}

	shot := filepath.Join(home, "shot.png")
	if code, _, _ := run("screenshot", "web", "--file", shot); code != ExitOK {
		t.Fatal("screenshot failed")
	}
	if data, _ := os.ReadFile(shot); !bytes.HasPrefix(data, []byte("\x89PNG")) {
		t.Error("screenshot is not a PNG")
	}
	if code, _, _ := run("input", "key", "web", "ctrl+c"); code != ExitOK {
		t.Fatal("input key failed")
	}
	if keys, _ := os.ReadFile(filepath.Join(state, "keys.log")); string(keys) != "1d 2e ae 9d\n" {
		t.Errorf("scan codes sent = %q", keys)
	}
	// A pointer click has no VBoxManage command: typed error, exit code 2.
	if code, out, errOut := run("-o", "json", "input", "click", "web", "1", "1"); code != ExitError || out != "" || !strings.Contains(errOut, `"not_supported"`) {
		t.Errorf("click: code=%d out=%q err=%q", code, out, errOut)
	}

	if code, _, _ := run("snapshot", "create", "--stop", "clean", "web"); code != ExitOK {
		t.Fatal("snapshot create failed")
	}
	if code, out, _ := run("snapshot", "ls", "web"); code != ExitOK || !strings.Contains(out, "clean") {
		t.Errorf("snapshot ls: %q", out)
	}
	if code, _, _ := run("restore", "clean", "web"); code != ExitOK {
		t.Fatal("restore failed")
	}
	if code, _, _ := run("branch", "kid", "web"); code != ExitOK {
		t.Fatal("branch failed")
	}
	if code, out, _ := run("ls"); code != ExitOK || !strings.Contains(out, "kid") {
		t.Errorf("ls after branch: %q", out)
	}
	if code, _, _ := run("up"); code != ExitOK {
		t.Fatal("second up failed")
	}
	if code, out, _ := run("exec", "web", "--", "echo", "again"); code != ExitOK || out != "again\n" {
		t.Fatalf("exec after restart: code=%d out=%q", code, out)
	}
	if code, _, _ := run("down", "kid"); code != ExitOK {
		t.Errorf("down kid failed")
	}
	if code, _, _ := run("down"); code != ExitOK {
		t.Fatal("down failed")
	}
	if code, _, errOut := run("status"); code != ExitError || !strings.Contains(errOut, "not found") {
		t.Fatalf("status after down: code=%d err=%q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(home, "virtualbox", "web")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("vm directory survived down: %v", err)
	}
}
