//go:build linux || darwin

package backend

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
)

// fakeAgentGuest is a stand-in guest agent. It answers every request through
// answer and records what it was asked.
type fakeAgentGuest struct {
	mu     sync.Mutex
	reqs   []agent.Request
	answer func(agent.Request) agent.Response
}

func (g *fakeAgentGuest) requests(op string) []agent.Request {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []agent.Request
	for _, r := range g.reqs {
		if r.Op == op {
			out = append(out, r)
		}
	}
	return out
}

func (g *fakeAgentGuest) serve(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = conn.Close() }()
			sc := bufio.NewScanner(conn)
			sc.Buffer(nil, 1<<24)
			for sc.Scan() {
				var req agent.Request
				if json.Unmarshal(sc.Bytes(), &req) != nil || req.Op == "" {
					continue
				}
				g.mu.Lock()
				g.reqs = append(g.reqs, req)
				g.mu.Unlock()
				resp := agent.Response{ID: req.ID}
				if g.answer != nil && req.Op != agent.OpPing {
					resp = g.answer(req)
					resp.ID = req.ID
				}
				data, _ := json.Marshal(resp)
				_, _ = conn.Write(append(data, '\n'))
			}
		}()
	}
}

// bootFakeAgentGuest makes Start of the VM in dir succeed: the fake qemu writes its
// pidfile, and once it has, this binds the agent socket to the fake guest.
func bootFakeAgentGuest(t *testing.T, dir string, g *fakeAgentGuest) {
	t.Helper()
	fakeBin(t, "qemu-system-x86_64", `
while [ $# -gt 0 ]; do
  if [ "$1" = -pidfile ]; then pf=$2; fi
  if [ "$1" = -append ]; then echo "$2" > "`+dir+`/cmdline"; fi
  shift
done
sh -c 'sleep 60; :' "$pf" "`+dir+`" >/dev/null 2>&1 &
echo $! > "$pf"
sleep 0.3
`)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(20 * time.Millisecond):
			}
			if _, err := os.Stat(filepath.Join(dir, "qemu.pid")); err != nil {
				continue
			}
			ln, err := net.Listen("unix", filepath.Join(dir, "agent.sock"))
			if err != nil {
				continue
			}
			go g.serve(ln)
			go func() { <-done; _ = ln.Close() }()
			return
		}
	}()
}

func startableVM(t *testing.T, b *qemuBackend, rec vmRecord) string {
	t.Helper()
	dir := seed(t, b, rec.ID, StateCreated)
	rec.ImagePath, rec.CPUs, rec.MemoryMiB, rec.State = testBundle(t), 1, 256, StateCreated
	if err := b.save(dir, &rec); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Stop(context.Background(), rec.ID) })
	return dir
}

func loadRec(t *testing.T, b *qemuBackend, id string) *vmRecord {
	t.Helper()
	rec, _, err := b.load(id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestStartMountsEveryBootAndProvisionsOnce(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	t.Setenv(EnvBootTimeout, "10s")
	dir := startableVM(t, b, vmRecord{
		ID: "prov",
		Mounts: []vmMount{
			{Source: "/srv/code", Target: "/work"},
			{Source: "/srv/data", Target: "/data", ReadOnly: true},
		},
		Provision: []config.Provision{
			{Name: "first", Run: "echo one", Env: map[string]string{"A": "1"}},
			{Name: "second", Run: "echo two"},
		},
	})
	g := &fakeAgentGuest{}
	bootFakeAgentGuest(t, dir, g)

	if err := b.Start(ctx, "prov"); err != nil {
		t.Fatal(err)
	}
	mounts := g.requests(agent.OpMount)
	if len(mounts) != 2 {
		t.Fatalf("mount requests = %+v", mounts)
	}
	if m := mounts[0]; m.Source != "backroom0" || m.Path != "/work" || m.FSType != "9p" || m.ReadOnly || !strings.Contains(m.Options, "trans=virtio") {
		t.Errorf("first mount = %+v", m)
	}
	if m := mounts[1]; m.Source != "backroom1" || m.Path != "/data" || !m.ReadOnly {
		t.Errorf("second mount = %+v", m)
	}
	execs := g.requests(agent.OpExec)
	if len(execs) != 2 || strings.Join(execs[0].Command, " ") != "/bin/sh -c echo one" || execs[0].Env["A"] != "1" || execs[1].Command[2] != "echo two" {
		t.Fatalf("exec requests = %+v", execs)
	}
	if rec := loadRec(t, b, "prov"); !rec.Provisioned || rec.State != StateRunning {
		t.Errorf("record = %+v", rec)
	}

	// A reboot mounts again but does not provision again.
	if err := b.Stop(ctx, "prov"); err != nil {
		t.Fatal(err)
	}
	bootFakeAgentGuest(t, dir, g)
	if err := b.Start(ctx, "prov"); err != nil {
		t.Fatal(err)
	}
	if n := len(g.requests(agent.OpMount)); n != 4 {
		t.Errorf("mount requests after reboot = %d, want 4", n)
	}
	if n := len(g.requests(agent.OpExec)); n != 2 {
		t.Errorf("exec requests after reboot = %d, want 2 (provisioning must run once)", n)
	}
}

func TestStartProvisionFailureStopsVMAndRetries(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	t.Setenv(EnvBootTimeout, "10s")
	dir := startableVM(t, b, vmRecord{
		ID: "bad",
		Provision: []config.Provision{
			{Name: "ok", Run: "true"},
			{Name: "breaks", Run: "exit 3"},
			{Name: "never", Run: "true"},
		},
	})
	fail := true
	g := &fakeAgentGuest{}
	g.answer = func(r agent.Request) agent.Response {
		if r.Command[2] == "exit 3" && fail {
			return agent.Response{ExitCode: 3, Stdout: []byte("partial\n"), Stderr: []byte("boom\n")}
		}
		return agent.Response{}
	}
	bootFakeAgentGuest(t, dir, g)

	err := b.Start(ctx, "bad")
	if err == nil || !strings.Contains(err.Error(), `provision step "breaks" failed with exit code 3`) || !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "partial") {
		t.Fatalf("Start err = %v", err)
	}
	if n := len(g.requests(agent.OpExec)); n != 2 {
		t.Errorf("steps run = %d, want 2 (the step after the failure must not run)", n)
	}
	if rec := loadRec(t, b, "bad"); rec.Provisioned || rec.State != StateStopped {
		t.Errorf("record = %+v, want stopped and not provisioned", rec)
	}
	if _, running := b.livePID(dir); running {
		t.Error("a VM whose provisioning failed must not be left running")
	}

	// After the step is fixed, Start provisions from the first step again.
	fail = false
	bootFakeAgentGuest(t, dir, g)
	if err := b.Start(ctx, "bad"); err != nil {
		t.Fatal(err)
	}
	if rec := loadRec(t, b, "bad"); !rec.Provisioned || rec.State != StateRunning {
		t.Errorf("record = %+v", rec)
	}
}

func TestStartProvisionTimeoutAndMountFailure(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	t.Setenv(EnvBootTimeout, "10s")
	dir := startableVM(t, b, vmRecord{
		ID:        "slow",
		Provision: []config.Provision{{Name: "hangs", Run: "sleep 1000", Timeout: config.Duration(200 * time.Millisecond)}},
	})
	g := &fakeAgentGuest{answer: func(agent.Request) agent.Response { time.Sleep(3 * time.Second); return agent.Response{} }}
	bootFakeAgentGuest(t, dir, g)
	if err := b.Start(ctx, "slow"); err == nil || !strings.Contains(err.Error(), `provision step "hangs" timed out after 200ms`) {
		t.Fatalf("Start err = %v", err)
	}

	dir = startableVM(t, b, vmRecord{ID: "nomnt", Mounts: []vmMount{{Source: "/srv", Target: "/work"}}})
	g = &fakeAgentGuest{answer: func(r agent.Request) agent.Response {
		return agent.Response{Error: "no such filesystem"}
	}}
	bootFakeAgentGuest(t, dir, g)
	if err := b.Start(ctx, "nomnt"); err == nil || !strings.Contains(err.Error(), "mount /srv on /work") || !strings.Contains(err.Error(), "no such filesystem") {
		t.Fatalf("Start err = %v", err)
	}
	if rec := loadRec(t, b, "nomnt"); rec.State != StateStopped {
		t.Errorf("state = %s", rec.State)
	}
}

func TestProvisionCommand(t *testing.T) {
	if got := strings.Join(provisionCommand(image.OSLinux, "echo hi"), "|"); got != "/bin/sh|-c|echo hi" {
		t.Errorf("linux = %q", got)
	}
	got := provisionCommand(image.OSWindows, "Get-Date")
	if got[0] != "powershell.exe" || got[len(got)-1] != "Get-Date" || got[len(got)-2] != "-Command" {
		t.Errorf("windows = %v", got)
	}
}

func TestStepOutputKeepsTheTail(t *testing.T) {
	long := agent.Response{Stderr: []byte(strings.Repeat("x", 5000) + "END")}
	out := stepOutput(long)
	if !strings.HasPrefix(out, "...") || !strings.HasSuffix(out, "END") || len(out) > 2100 {
		t.Errorf("len=%d out=%q", len(out), out[:20])
	}
}

func TestCreateRecordsMountsAndProvision(t *testing.T) {
	b := newTestBackend(t)
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	abs, _ := filepath.Abs("share")
	_, err := b.Create(context.Background(), CreateSpec{
		Config: config.Config{
			Name:      "m1",
			Resources: config.Resources{CPUs: 1, Memory: 512 * config.MiB, Disk: config.GiB},
			Mounts:    []config.Mount{{Source: "share", Target: "/work", ReadOnly: true}},
			Provision: []config.Provision{{Name: "p", Run: "true"}},
		},
		ImagePath: testBundle(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := loadRec(t, b, "m1")
	if len(rec.Mounts) != 1 || rec.Mounts[0] != (vmMount{Source: abs, Target: "/work", ReadOnly: true}) {
		t.Errorf("mounts = %+v", rec.Mounts)
	}
	if len(rec.Provision) != 1 || rec.Provision[0].Name != "p" || rec.Provisioned {
		t.Errorf("provision = %+v", rec.Provision)
	}
}

func TestCreateRejectsMountsOnWindows(t *testing.T) {
	b := newTestBackend(t)
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	_, err := b.Create(context.Background(), CreateSpec{
		Config: config.Config{
			Name:      "w1",
			Resources: config.Resources{CPUs: 2, Memory: 4 * config.GiB, Disk: 64 * config.GiB},
			Mounts:    []config.Mount{{Source: ".", Target: "/work"}},
		},
		ImagePath: windowsBundle(t, false),
	})
	if err == nil || !strings.Contains(err.Error(), "mounts need a Linux guest") {
		t.Errorf("err = %v", err)
	}
}

func TestStartArm64LinuxDirectBoot(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	t.Setenv(EnvBootTimeout, "10s")
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	img := bundle(t, `{"schema":1,"arch":"arm64","os":"linux","kernel":"Image","initrd":"initrd.img","cmdline":"console=tty0 rdinit=/init"}`,
		map[string]string{"Image": "K", "initrd.img": "I"})
	if _, err := b.Create(ctx, CreateSpec{
		Config:    config.Config{Name: "a64", Resources: config.Resources{CPUs: 1, Memory: 512 * config.MiB, Disk: config.GiB}},
		ImagePath: img,
	}); err != nil {
		t.Fatal(err)
	}
	// A kernel boot needs no UEFI variable store.
	if _, err := os.Stat(filepath.Join(b.vmDir("a64"), uefiVarsFile)); !os.IsNotExist(err) {
		t.Errorf("vars.fd exists for a direct kernel boot: %v", err)
	}
	dir := b.vmDir("a64")
	g := &fakeAgentGuest{}
	bootFakeAgentGuest(t, dir, g)
	// The fake only answers as qemu-system-x86_64; install the aarch64 name too.
	fakeBin(t, "qemu-system-aarch64", `
while [ $# -gt 0 ]; do
  if [ "$1" = -pidfile ]; then pf=$2; fi
  if [ "$1" = -append ]; then echo "$2" > "`+dir+`/cmdline"; fi
  if [ "$1" = -machine ]; then echo "$2" > "`+dir+`/machine"; fi
  shift
done
sh -c 'sleep 60; :' "$pf" "`+dir+`" >/dev/null 2>&1 &
echo $! > "$pf"
sleep 0.3
`)
	t.Cleanup(func() { _ = b.Stop(context.Background(), "a64") })
	if err := b.Start(ctx, "a64"); err != nil {
		t.Fatal(err)
	}
	cmdline, _ := os.ReadFile(filepath.Join(dir, "cmdline"))
	if got := strings.TrimSpace(string(cmdline)); got != "console=tty0 rdinit=/init backroom.agent=virtio-serial" {
		t.Errorf("cmdline = %q", got)
	}
	if machine, _ := os.ReadFile(filepath.Join(dir, "machine")); !strings.HasPrefix(string(machine), "virt,") {
		t.Errorf("machine = %q", machine)
	}
}

func TestArm64LinuxDiskBootSeedsUEFIVars(t *testing.T) {
	b := newTestBackend(t)
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	fakeBin(t, "qemu-system-aarch64", `exit 0`)
	fakeFirmware(t)
	img := bundle(t, `{"schema":1,"arch":"arm64","os":"linux","disk":"root.qcow2","disk_format":"qcow2"}`, map[string]string{"root.qcow2": "D"})
	if _, err := b.Create(context.Background(), CreateSpec{
		Config:    config.Config{Name: "a64d", Resources: config.Resources{CPUs: 1, Memory: 512 * config.MiB, Disk: config.GiB}},
		ImagePath: img,
	}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(b.vmDir("a64d"), uefiVarsFile)); string(got) != "template-vars" {
		t.Errorf("vars = %q", got)
	}
}

func TestCopyBetweenHostAndGuest(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	t.Setenv(EnvBootTimeout, "10s")
	dir := startableVM(t, b, vmRecord{ID: "cp"})
	// A real agent: "guest" paths are just other directories on this machine.
	bootFakeAgent(t, dir)
	if err := b.Start(ctx, "cp"); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	src := filepath.Join(work, "hello.txt")
	if err := os.WriteFile(src, []byte("hello guest"), 0o600); err != nil {
		t.Fatal(err)
	}
	guest := filepath.Join(work, "guest")
	if err := os.Mkdir(guest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := b.Copy(ctx, "cp", CopyRequest{HostPath: src, GuestPath: guest, ToGuest: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(guest, "hello.txt")); string(got) != "hello guest" {
		t.Errorf("to guest = %q", got)
	}
	back := filepath.Join(work, "back.txt")
	if err := b.Copy(ctx, "cp", CopyRequest{HostPath: back, GuestPath: filepath.Join(guest, "hello.txt")}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(back); string(got) != "hello guest" {
		t.Errorf("from guest = %q", got)
	}
}

// bootFakeAgent is bootFakeAgentGuest with the real agent protocol server behind
// the socket.
func bootFakeAgent(t *testing.T, dir string) {
	t.Helper()
	fakeBin(t, "qemu-system-x86_64", `
while [ $# -gt 0 ]; do
  if [ "$1" = -pidfile ]; then pf=$2; fi
  shift
done
sh -c 'sleep 60; :' "$pf" "`+dir+`" >/dev/null 2>&1 &
echo $! > "$pf"
sleep 0.3
`)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(20 * time.Millisecond):
			}
			if _, err := os.Stat(filepath.Join(dir, "qemu.pid")); err != nil {
				continue
			}
			ln, err := net.Listen("unix", filepath.Join(dir, "agent.sock"))
			if err != nil {
				continue
			}
			go func() { <-done; _ = ln.Close() }()
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					defer func() { _ = conn.Close() }()
					_ = agent.Serve(context.Background(), conn)
				}()
			}
		}
	}()
}
