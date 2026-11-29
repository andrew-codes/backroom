//go:build linux || darwin

package backend

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/qemu"
)

// newTestBackend returns a driver over a short temporary state directory.
func newTestBackend(t *testing.T) *qemuBackend {
	t.Helper()
	home, err := os.MkdirTemp("", "brb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	// The fake qemu processes in these tests ignore QMP, so do not wait long
	// for them before the kill.
	old := qemuStopGrace
	qemuStopGrace = 200 * time.Millisecond
	t.Cleanup(func() { qemuStopGrace = old })
	return newQEMU(home)
}

// seed writes a VM record as if Create had run.
func seed(t *testing.T, b *qemuBackend, id string, state State) string {
	t.Helper()
	dir := b.vmDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := b.save(dir, &vmRecord{ID: id, State: state, CPUs: 1, MemoryMiB: 256}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestQEMUIdentity(t *testing.T) {
	b := newTestBackend(t)
	if b.Name() != "qemu" {
		t.Errorf("Name = %q", b.Name())
	}
}

func TestQEMUUnknownVM(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"status":     func() error { _, err := b.Status(ctx, "nope"); return err },
		"start":      func() error { return b.Start(ctx, "nope") },
		"stop":       func() error { return b.Stop(ctx, "nope") },
		"delete":     func() error { return b.Delete(ctx, "nope") },
		"exec":       func() error { _, err := b.Exec(ctx, "nope", ExecRequest{}); return err },
		"copy":       func() error { return b.Copy(ctx, "nope", CopyRequest{}) },
		"execstream": func() error { _, err := b.ExecStream(ctx, "nope", ExecRequest{}, nil, nil); return err },
		"screenshot": func() error { _, err := b.Screenshot(ctx, "nope"); return err },
		"traversal":  func() error { _, err := b.Status(ctx, "../../etc"); return err },
	} {
		if err := call(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", name, err)
		}
	}
	if vms, err := b.List(ctx); err != nil || len(vms) != 0 {
		t.Errorf("List = %v, %v", vms, err)
	}
}

func TestQEMUCreateRejectsBadInput(t *testing.T) {
	b := newTestBackend(t)
	if _, err := b.Create(context.Background(), CreateSpec{Config: config.Config{Name: "BAD NAME"}}); err == nil {
		t.Error("an invalid name must be rejected")
	}
	if _, err := b.Create(context.Background(), CreateSpec{Config: config.Config{Name: "ok"}}); err == nil {
		t.Error("a missing image path must be rejected")
	}
}

func TestQEMUStatusDetectsDeadProcess(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	dir := seed(t, b, "ghost", StateRunning) // recorded running, but no qemu exists
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte("999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := b.Status(ctx, "ghost")
	if err != nil || st.State != StateStopped || st.VM.Name != "ghost" {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "qemu.pid")); !os.IsNotExist(err) {
		t.Error("stale pidfile should be cleaned up")
	}
	var rec vmRecord
	data, _ := os.ReadFile(filepath.Join(dir, "vm.json"))
	if err := json.Unmarshal(data, &rec); err != nil || rec.State != StateStopped {
		t.Errorf("persisted state = %v (%v)", rec.State, err)
	}

	seed(t, b, "fresh", StateCreated)
	vms, err := b.List(ctx)
	if err != nil || len(vms) != 2 || vms[0].VM.Name != "fresh" || vms[1].VM.Name != "ghost" {
		t.Fatalf("List = %+v, %v", vms, err)
	}
	if vms[0].State != StateCreated {
		t.Errorf("fresh state = %s", vms[0].State)
	}
}

func TestQEMUNotRunningErrors(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	seed(t, b, "idle", StateStopped)
	if _, err := b.Exec(ctx, "idle", ExecRequest{Command: []string{"true"}}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("Exec err = %v", err)
	}
	if _, err := b.ExecStream(ctx, "idle", ExecRequest{Command: []string{"true"}}, nil, nil); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("ExecStream err = %v", err)
	}
	if _, err := b.Screenshot(ctx, "idle"); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("Screenshot err = %v", err)
	}
	if err := b.Copy(ctx, "idle", CopyRequest{HostPath: "a", GuestPath: "/b", ToGuest: true}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("Copy err = %v", err)
	}
}

func TestQEMUDeleteRemovesFiles(t *testing.T) {
	b := newTestBackend(t)
	dir := seed(t, b, "gone", StateStopped)
	if err := b.Stop(context.Background(), "gone"); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(context.Background(), "gone"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("vm dir still exists: %v", err)
	}
}

func TestPIDAliveRejectsOtherProcesses(t *testing.T) {
	// This test process exists but is not a qemu for the given directory.
	if pidAlive(os.Getpid(), "/definitely/not/our/vm/dir") {
		t.Error("an unrelated live pid must not count as the vm")
	}
	if pidAlive(999999, "/x") {
		t.Error("a missing pid must not be alive")
	}
}

func TestHelpers(t *testing.T) {
	if a := detectAccel(qemu.ArchAMD64); a != qemu.AccelKVM && a != qemu.AccelHVF && a != qemu.AccelTCG {
		t.Errorf("accel = %q", a)
	}
	if a := detectAccel(""); a != detectAccel(qemu.ArchAMD64) {
		t.Errorf("empty arch accel = %q", a)
	}
	// A guest of the other architecture can only be emulated.
	other := qemu.ArchARM64
	if hostArch() == qemu.ArchARM64 {
		other = qemu.ArchAMD64
	}
	if a := detectAccel(other); a != qemu.AccelTCG {
		t.Errorf("cross-arch accel = %q, want tcg", a)
	}
	win := &image.Manifest{OS: image.OSWindows}
	t.Setenv(EnvBootTimeout, "90s")
	if qemuBootTimeout(nil) != 90*time.Second || qemuBootTimeout(win) != 90*time.Second {
		t.Errorf("override ignored: %v %v", qemuBootTimeout(nil), qemuBootTimeout(win))
	}
	t.Setenv(EnvBootTimeout, "")
	if qemuBootTimeout(nil) != defaultBootTimeout {
		t.Errorf("default = %v", qemuBootTimeout(nil))
	}
	if got := qemuBootTimeout(win); got != defaultWindowsBootTimeout {
		t.Errorf("windows default = %v", got)
	}
	p := filepath.Join(t.TempDir(), "log")
	lines := make([]string, 50)
	for i := range lines {
		lines[i] = "line"
	}
	lines[49] = "last"
	_ = os.WriteFile(p, []byte(strings.Join(lines, "\n")), 0o600)
	got := tail(p)
	if !strings.HasSuffix(got, "last") || strings.Count(got, "\n") != 19 {
		t.Errorf("tail = %q", got)
	}
	if tail(filepath.Join(t.TempDir(), "missing")) != "" {
		t.Error("tail of a missing file should be empty")
	}
}

func TestNewQEMUDefaultUsesHome(t *testing.T) {
	t.Setenv("BACKROOM_HOME", t.TempDir())
	b, err := newQEMUDefault()
	if err != nil || b.Name() != "qemu" {
		t.Fatalf("newQEMUDefault = %v, %v", b, err)
	}
}

// fakeBin installs an executable shell script named name on PATH.
func fakeBin(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// testBundle writes a minimal direct-kernel-boot image bundle.
func testBundle(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	m := `{"schema":1,"arch":"amd64","kernel":"vmlinuz","cmdline":"console=ttyS0"}`
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(m), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vmlinuz"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestQEMUCreateWritesRecord(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	// Stand-in qemu-img: last two args are the disk path and size.
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	spec := CreateSpec{
		Config:    config.Config{Name: "vm1", Resources: config.Resources{CPUs: 2, Memory: 512 * config.MiB, Disk: 1 << 30}},
		ImagePath: testBundle(t),
	}
	vm, err := b.Create(ctx, spec)
	if err != nil || vm.ID != "vm1" {
		t.Fatalf("Create = %+v, %v", vm, err)
	}
	if _, err := os.Stat(filepath.Join(b.vmDir("vm1"), "disk.qcow2")); err != nil {
		t.Errorf("disk not created: %v", err)
	}
	st, err := b.Status(ctx, "vm1")
	if err != nil || st.State != StateCreated {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	if _, err := b.Create(ctx, spec); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate Create err = %v, want ErrExists", err)
	}

	// A failing qemu-img must leave no half-created VM behind.
	fakeBin(t, "qemu-img", `echo boom >&2; exit 1`)
	spec.Config.Name = "vm2"
	if _, err := b.Create(ctx, spec); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("Create err = %v, want qemu-img output", err)
	}
	if _, err := os.Stat(b.vmDir("vm2")); !os.IsNotExist(err) {
		t.Error("failed Create must clean up the VM directory")
	}
}

func TestQEMUStartFailures(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	dir := seed(t, b, "boot", StateCreated)
	rec := &vmRecord{ID: "boot", ImagePath: testBundle(t), CPUs: 1, MemoryMiB: 256, State: StateCreated}
	if err := b.save(dir, rec); err != nil {
		t.Fatal(err)
	}

	fakeBin(t, "qemu-system-x86_64", `echo no-such-device >&2; exit 1`)
	if err := b.Start(ctx, "boot"); err == nil || !strings.Contains(err.Error(), "no-such-device") {
		t.Errorf("Start err = %v, want qemu log in error", err)
	}

	fakeBin(t, "qemu-system-x86_64", `exit 0`) // exits without writing a pidfile
	if err := b.Start(ctx, "boot"); err == nil || !strings.Contains(err.Error(), "exited right after start") {
		t.Errorf("Start err = %v", err)
	}

	// A qemu that stays up but whose guest agent never answers is stopped again.
	t.Setenv(EnvBootTimeout, "1s")
	fakeBin(t, "qemu-system-x86_64", `
while [ $# -gt 0 ]; do
  if [ "$1" = -pidfile ]; then pf=$2; fi
  shift
done
sh -c 'sleep 30; :' "$pf" "`+dir+`" >/dev/null 2>&1 &
echo $! > "$pf"
sleep 0.3 # let the child exec so its cmdline names the vm dir
`)
	err := b.Start(ctx, "boot")
	if err == nil || !strings.Contains(err.Error(), "guest did not become ready") {
		t.Fatalf("Start err = %v", err)
	}
	st, serr := b.Status(ctx, "boot")
	if serr != nil || st.State != StateStopped {
		t.Errorf("after failed boot Status = %+v, %v", st, serr)
	}
}

// TestQEMUExecDefaults runs Exec against a seeded "running" VM whose agent
// socket is served by the real guest agent.
func TestQEMUExecDefaults(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	useSecrets(t, map[string]string{"HOST_TOKEN": "s3cret-value"}, nil)
	dir := b.vmDir("run")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	rec := &vmRecord{ID: "run", State: StateRunning, CPUs: 1, MemoryMiB: 256, Exec: config.ExecDefaults{
		Env: map[string]string{"MODE": "dev"}, Workdir: work,
		Secrets: []config.Secret{{Name: "TOKEN", FromEnv: "HOST_TOKEN"}},
	}}
	if err := b.save(dir, rec); err != nil {
		t.Fatal(err)
	}
	// livePID wants a live process whose command line names the VM directory.
	proc := exec.Command("sh", "-c", "sleep 60; true", dir) // the trailing command stops sh from exec-ing sleep and dropping dir
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proc.Process.Kill(); _ = proc.Wait() })
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(proc.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(dir, "agent.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer func() { _ = c.Close() }(); _ = agent.Serve(context.Background(), c) }()
		}
	}()

	res, err := b.Exec(ctx, "run", ExecRequest{Command: []string{"sh", "-c", "echo $MODE $TOKEN; pwd"}})
	if err != nil || !strings.HasPrefix(string(res.Stdout), "dev s3cret-value\n") {
		t.Fatalf("Exec = %+v, %v", res, err)
	}
	var streamed strings.Builder
	if code, err := b.ExecStream(ctx, "run", ExecRequest{Command: []string{"sh", "-c", "echo $MODE $TOKEN"}}, &streamed, nil); err != nil || code != 0 || streamed.String() != "dev s3cret-value\n" {
		t.Fatalf("ExecStream = %d %q, %v", code, streamed.String(), err)
	}
	var onDisk []byte
	onDisk, _ = os.ReadFile(filepath.Join(dir, "vm.json"))
	if strings.Contains(string(onDisk), "s3cret-value") || !strings.Contains(string(onDisk), "HOST_TOKEN") {
		t.Errorf("vm.json = %s", onDisk)
	}
	useSecrets(t, nil, nil)
	if _, err := b.Exec(ctx, "run", ExecRequest{Command: []string{"true"}}); err == nil || !strings.Contains(err.Error(), "HOST_TOKEN is not set") {
		t.Errorf("missing secret err = %v", err)
	}
	if _, err := b.ExecStream(ctx, "run", ExecRequest{Command: []string{"true"}}, nil, nil); err == nil || !strings.Contains(err.Error(), "HOST_TOKEN is not set") {
		t.Errorf("ExecStream missing secret err = %v", err)
	}
}

// fakeQMP serves the QMP handshake on dir/qmp.sock and calls onCmd for every
// other command; it returns the commands seen.
func fakeQMP(t *testing.T, dir string, onCmd func(cmd string)) (commands func() []string) {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(dir, "qmp.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	var mu sync.Mutex
	seen := []string{}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = c.Write([]byte(`{"QMP":{}}` + "\n"))
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					var m struct {
						Execute string `json:"execute"`
					}
					_ = json.Unmarshal(sc.Bytes(), &m)
					if m.Execute != "qmp_capabilities" {
						mu.Lock()
						seen = append(seen, m.Execute)
						mu.Unlock()
						onCmd(m.Execute)
					}
					_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
				}
			}()
		}
	}()
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// liveFakeQEMU starts a process whose command line names dir, like qemu's,
// and records it as the VM's pid.
func liveFakeQEMU(t *testing.T, dir string) (kill func()) {
	t.Helper()
	cmd := exec.Command("sh", "-c", "sleep 30; :", dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() { _ = cmd.Wait(); close(reaped) }()
	kill = func() { _ = cmd.Process.Kill() }
	t.Cleanup(func() { kill(); <-reaped })
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	return kill
}

func TestQEMUStopGraceful(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	if err := b.StopGraceful(ctx, "nope", time.Second); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown vm: %v", err)
	}
	seed(t, b, "idle", StateStopped)
	if err := b.StopGraceful(ctx, "idle", time.Second); err != nil {
		t.Fatalf("a stopped vm is a no-op: %v", err)
	}

	// A guest that honours the power-down request exits on its own; the
	// forced quit is not needed.
	dir := seed(t, b, "polite", StateRunning)
	kill := liveFakeQEMU(t, dir)
	seen := fakeQMP(t, dir, func(c string) {
		if c == "system_powerdown" {
			kill()
		}
	})
	start := time.Now()
	if err := b.StopGraceful(ctx, "polite", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := seen(); len(got) == 0 || got[0] != "system_powerdown" {
		t.Errorf("commands = %v, want system_powerdown first", got)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("waited %v for a guest that had already shut down", time.Since(start))
	}
	if st, _ := b.Status(ctx, "polite"); st.State != StateStopped {
		t.Errorf("state = %s", st.State)
	}
}

func TestQEMUStopGracefulForcesAfterGrace(t *testing.T) {
	b := newTestBackend(t)
	dir := seed(t, b, "stubborn", StateRunning)
	kill := liveFakeQEMU(t, dir)
	seen := fakeQMP(t, dir, func(c string) {
		if c == "quit" {
			kill()
		}
	})
	start := time.Now()
	if err := b.StopGraceful(context.Background(), "stubborn", 300*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 300*time.Millisecond {
		t.Errorf("forced after %v, before the grace period ended", time.Since(start))
	}
	if got := strings.Join(seen(), ","); got != "system_powerdown,quit" {
		t.Errorf("commands = %s, want system_powerdown then quit", got)
	}
}

// TestQEMUNetworkMode creates VMs with each network mode and checks the
// command line Start hands to qemu: a NAT NIC by default, none for mode none.
func TestQEMUNetworkMode(t *testing.T) {
	ctx := context.Background()
	for mode, wantNIC := range map[string]bool{"": true, "nat": true, "none": false} {
		t.Run("mode="+mode, func(t *testing.T) {
			b := newTestBackend(t)
			fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
			cfg := config.Config{Name: "vm1", Resources: config.Resources{CPUs: 1, Memory: 512 * config.MiB, Disk: 1 << 30}}
			cfg.Network.Mode = mode
			if _, err := b.Create(ctx, CreateSpec{Config: cfg, ImagePath: testBundle(t)}); err != nil {
				t.Fatal(err)
			}
			if rec, _, err := b.load("vm1"); err != nil || rec.Network != mode {
				t.Fatalf("record network = %q, %v", rec.Network, err)
			}
			argsFile := filepath.Join(t.TempDir(), "args")
			fakeBin(t, "qemu-system-x86_64", `echo "$@" > `+argsFile+`; exit 1`)
			_ = b.Start(ctx, "vm1") // fails on purpose: only the arguments matter
			data, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(data), "virtio-net-pci"); got != wantNIC {
				t.Errorf("NIC present = %v, want %v:\n%s", got, wantNIC, data)
			}
		})
	}
}

// fakeQMP serves the QMP handshake on dir/qmp.sock and calls onCmd for every
// other command; it returns the commands seen.
func fakeQMP(t *testing.T, dir string, onCmd func(cmd string)) (commands func() []string) {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(dir, "qmp.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	var mu sync.Mutex
	seen := []string{}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = c.Write([]byte(`{"QMP":{}}` + "\n"))
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					var m struct {
						Execute string `json:"execute"`
					}
					_ = json.Unmarshal(sc.Bytes(), &m)
					if m.Execute != "qmp_capabilities" {
						mu.Lock()
						seen = append(seen, m.Execute)
						mu.Unlock()
						onCmd(m.Execute)
					}
					_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
				}
			}()
		}
	}()
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// liveFakeQEMU starts a process whose command line names dir, like qemu's,
// and records it as the VM's pid.
func liveFakeQEMU(t *testing.T, dir string) (kill func()) {
	t.Helper()
	cmd := exec.Command("sh", "-c", "sleep 30; :", dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() { _ = cmd.Wait(); close(reaped) }()
	kill = func() { _ = cmd.Process.Kill() }
	t.Cleanup(func() { kill(); <-reaped })
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	return kill
}

func TestQEMUStopGraceful(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	if err := b.StopGraceful(ctx, "nope", time.Second); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown vm: %v", err)
	}
	seed(t, b, "idle", StateStopped)
	if err := b.StopGraceful(ctx, "idle", time.Second); err != nil {
		t.Fatalf("a stopped vm is a no-op: %v", err)
	}

	// A guest that honours the power-down request exits on its own; the
	// forced quit is not needed.
	dir := seed(t, b, "polite", StateRunning)
	kill := liveFakeQEMU(t, dir)
	seen := fakeQMP(t, dir, func(c string) {
		if c == "system_powerdown" {
			kill()
		}
	})
	start := time.Now()
	if err := b.StopGraceful(ctx, "polite", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := seen(); len(got) == 0 || got[0] != "system_powerdown" {
		t.Errorf("commands = %v, want system_powerdown first", got)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("waited %v for a guest that had already shut down", time.Since(start))
	}
	if st, _ := b.Status(ctx, "polite"); st.State != StateStopped {
		t.Errorf("state = %s", st.State)
	}
}

func TestQEMUStopGracefulForcesAfterGrace(t *testing.T) {
	b := newTestBackend(t)
	dir := seed(t, b, "stubborn", StateRunning)
	kill := liveFakeQEMU(t, dir)
	seen := fakeQMP(t, dir, func(c string) {
		if c == "quit" {
			kill()
		}
	})
	start := time.Now()
	if err := b.StopGraceful(context.Background(), "stubborn", 300*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 300*time.Millisecond {
		t.Errorf("forced after %v, before the grace period ended", time.Since(start))
	}
	if got := strings.Join(seen(), ","); got != "system_powerdown,quit" {
		t.Errorf("commands = %s, want system_powerdown then quit", got)
	}
}

// TestQEMUNetworkMode creates VMs with each network mode and checks the
// command line Start hands to qemu: a NAT NIC by default, none for mode none.
func TestQEMUNetworkMode(t *testing.T) {
	ctx := context.Background()
	for mode, wantNIC := range map[string]bool{"": true, "nat": true, "none": false} {
		t.Run("mode="+mode, func(t *testing.T) {
			b := newTestBackend(t)
			fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
			cfg := config.Config{Name: "vm1", Resources: config.Resources{CPUs: 1, Memory: 512 * config.MiB, Disk: 1 << 30}}
			cfg.Network.Mode = mode
			if _, err := b.Create(ctx, CreateSpec{Config: cfg, ImagePath: testBundle(t)}); err != nil {
				t.Fatal(err)
			}
			if rec, _, err := b.load("vm1"); err != nil || rec.Network != mode {
				t.Fatalf("record network = %q, %v", rec.Network, err)
			}
			argsFile := filepath.Join(t.TempDir(), "args")
			fakeBin(t, "qemu-system-x86_64", `echo "$@" > `+argsFile+`; exit 1`)
			_ = b.Start(ctx, "vm1") // fails on purpose: only the arguments matter
			data, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(data), "virtio-net-pci"); got != wantNIC {
				t.Errorf("NIC present = %v, want %v:\n%s", got, wantNIC, data)
			}
		})
	}
}
