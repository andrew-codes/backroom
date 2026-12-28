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
// pidfile, and once it has, this binds the agent socket to the fake guest. The
// script ends only when the socket is there, as QEMU has it once it daemonizes.
func bootFakeAgentGuest(t *testing.T, dir string, g *fakeAgentGuest) {
	t.Helper()
	fakeBin(t, "qemu-system-x86_64", `
while [ $# -gt 0 ]; do
  if [ "$1" = -pidfile ]; then pf=$2; fi
  if [ "$1" = -append ]; then echo "$2" > "`+dir+`/cmdline"; fi
  shift
done
sh -c ': > "$UP"; sleep 60; :' "$pf" "`+dir+`" >/dev/null 2>&1 &
echo $! > "$pf"
while [ ! -e "$UP" ]; do sleep 0.01; done; rm -f "$UP"
i=0; while [ ! -S "`+dir+`/agent.sock" ] && [ $i -lt 300 ]; do sleep 0.01; i=$((i+1)); done
`)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(5 * time.Millisecond):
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
	tests := []struct {
		os, shell string
		want      string // joined; empty means an error
	}{
		{image.OSLinux, "", "/bin/sh|-c|echo hi"},
		{image.OSLinux, "sh", "/bin/sh|-c|echo hi"},
		{image.OSLinux, "bash", "/bin/bash|-c|echo hi"},
		{image.OSLinux, "powershell", "pwsh|-NoProfile|-NonInteractive|-Command|echo hi"},
		{image.OSLinux, "cmd", ""},
		{image.OSWindows, "", "powershell.exe|-NoProfile|-NonInteractive|-ExecutionPolicy|Bypass|-Command|echo hi"},
		{image.OSWindows, "powershell", "powershell.exe|-NoProfile|-NonInteractive|-ExecutionPolicy|Bypass|-Command|echo hi"},
		{image.OSWindows, "cmd", "cmd.exe|/D|/C|echo hi"},
		{image.OSWindows, "sh", ""},
		{image.OSWindows, "bash", ""},
	}
	for _, tt := range tests {
		got, err := provisionCommand(tt.os, tt.shell, "echo hi")
		if tt.want == "" {
			if err == nil || !strings.Contains(err.Error(), "not available on a "+tt.os+" guest") {
				t.Errorf("%s/%s: err = %v, want unavailable", tt.os, tt.shell, err)
			}
			continue
		}
		if err != nil || strings.Join(got, "|") != tt.want {
			t.Errorf("%s/%s = %v, %v; want %s", tt.os, tt.shell, got, err, tt.want)
		}
	}
}

func TestStartProvisionUsesShellAndUser(t *testing.T) {
	b := newTestBackend(t)
	t.Setenv(EnvBootTimeout, "10s")
	dir := startableVM(t, b, vmRecord{
		ID: "shu",
		Provision: []config.Provision{
			{Name: "a", Run: "echo a", Shell: "bash", User: "builder"},
			{Name: "b", Run: "echo b"},
		},
	})
	g := &fakeAgentGuest{}
	bootFakeAgentGuest(t, dir, g)
	if err := b.Start(context.Background(), "shu"); err != nil {
		t.Fatal(err)
	}
	execs := g.requests(agent.OpExec)
	if len(execs) != 2 {
		t.Fatalf("exec requests = %+v", execs)
	}
	if strings.Join(execs[0].Command, " ") != "/bin/bash -c echo a" || execs[0].User != "builder" {
		t.Errorf("first step = %+v", execs[0])
	}
	if strings.Join(execs[1].Command, " ") != "/bin/sh -c echo b" || execs[1].User != "" {
		t.Errorf("second step = %+v", execs[1])
	}
}

func TestStartCopiesMountsOnceBeforeProvision(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	t.Setenv(EnvBootTimeout, "10s")
	work := t.TempDir()
	src := filepath.Join(work, "src")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for p, c := range map[string]string{"a.txt": "a", "sub/b.txt": "b"} {
		if err := os.WriteFile(filepath.Join(src, p), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// "Guest" paths are directories on this machine: the real agent serves them.
	target := filepath.Join(work, "guest", "deep", "work")
	dir := startableVM(t, b, vmRecord{
		ID:     "cpm",
		Mounts: []vmMount{{Source: src, Target: target, Mode: config.MountCopy}},
		// The step sees the copied files: copies come before provisioning.
		Provision: []config.Provision{{Name: "check", Run: "test -f " + filepath.Join(target, "sub", "b.txt")}},
	})
	bootFakeAgent(t, dir)
	if err := b.Start(ctx, "cpm"); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{"a.txt": "a", "sub/b.txt": "b"} {
		if got, err := os.ReadFile(filepath.Join(target, p)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", p, got, err)
		}
	}
	if rec := loadRec(t, b, "cpm"); !rec.Copied || !rec.Provisioned {
		t.Errorf("record = %+v", rec)
	}

	// A reboot does not copy again: what the guest deleted stays deleted.
	if err := os.Remove(filepath.Join(target, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if err := b.Stop(ctx, "cpm"); err != nil {
		t.Fatal(err)
	}
	bootFakeAgent(t, dir)
	if err := b.Start(ctx, "cpm"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, "a.txt")); err == nil {
		t.Error("copy mount copied again on reboot")
	}
}

func TestStartShareTagsSkipCopyMounts(t *testing.T) {
	b := newTestBackend(t)
	t.Setenv(EnvBootTimeout, "10s")
	work := t.TempDir()
	dir := startableVM(t, b, vmRecord{
		ID: "mix",
		Mounts: []vmMount{
			{Source: work, Target: "/copied", Mode: config.MountCopy},
			{Source: work, Target: "/shared", Mode: config.MountShare},
		},
	})
	g := &fakeAgentGuest{}
	bootFakeAgentGuest(t, dir, g)
	if err := b.Start(context.Background(), "mix"); err != nil {
		t.Fatal(err)
	}
	mounts := g.requests(agent.OpMount)
	// Only the share is mounted, under the tag of its position in the list.
	if len(mounts) != 1 || mounts[0].Source != "backroom1" || mounts[0].Path != "/shared" {
		t.Errorf("mount requests = %+v", mounts)
	}
	if puts := g.requests(agent.OpPut); len(puts) == 0 || puts[0].Path != "/" {
		t.Errorf("put requests = %+v", puts)
	}
}

func TestStartCopyFailures(t *testing.T) {
	b := newTestBackend(t)
	t.Setenv(EnvBootTimeout, "10s")
	work := t.TempDir()
	for name, tt := range map[string]struct {
		target string
		answer func(agent.Request) agent.Response
		want   string
	}{
		"root target": {"/", nil, "must be a directory below the root"},
		"mkdir fails": {"/w", func(r agent.Request) agent.Response {
			return agent.Response{ExitCode: 1, Stderr: []byte("read-only fs")}
		}, "create /: mkdir failed with exit code 1"},
		"put fails": {"/w", func(r agent.Request) agent.Response {
			if r.Op == agent.OpPut {
				return agent.Response{Error: "disk full"}
			}
			return agent.Response{}
		}, "disk full"},
	} {
		t.Run(name, func(t *testing.T) {
			id := "cf" + strings.ReplaceAll(name, " ", "")
			dir := startableVM(t, b, vmRecord{ID: id, Mounts: []vmMount{{Source: work, Target: tt.target, Mode: config.MountCopy}}})
			bootFakeAgentGuest(t, dir, &fakeAgentGuest{answer: tt.answer})
			err := b.Start(context.Background(), id)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Start err = %v, want %q", err, tt.want)
			}
			if rec := loadRec(t, b, id); rec.Copied || rec.State != StateStopped {
				t.Errorf("record = %+v", rec)
			}
		})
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
	t.Chdir(t.TempDir())
	if err := os.Mkdir("share", 0o700); err != nil {
		t.Fatal(err)
	}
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
	if err == nil || !strings.Contains(err.Error(), "share mount needs a Linux guest") {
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
sh -c ': > "$UP"; sleep 60; :' "$pf" "`+dir+`" >/dev/null 2>&1 &
echo $! > "$pf"
while [ ! -e "$UP" ]; do sleep 0.01; done; rm -f "$UP"
i=0; while [ ! -S "`+dir+`/agent.sock" ] && [ $i -lt 300 ]; do sleep 0.01; i=$((i+1)); done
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
	img := bundle(t, `{"schema":1,"arch":"arm64","os":"linux","disk":"root.qcow2","disk_format":"qcow2"}`, map[string]string{"root.qcow2": qcow2Header(1 << 30)})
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
sh -c ': > "$UP"; sleep 60; :' "$pf" "`+dir+`" >/dev/null 2>&1 &
echo $! > "$pf"
while [ ! -e "$UP" ]; do sleep 0.01; done; rm -f "$UP"
i=0; while [ ! -S "`+dir+`/agent.sock" ] && [ $i -lt 300 ]; do sleep 0.01; i=$((i+1)); done
`)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(5 * time.Millisecond):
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

func TestCreateExpandsMountSourceAndRecordsMode(t *testing.T) {
	b := newTestBackend(t)
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	src := filepath.Join(t.TempDir(), "code")
	if err := os.Mkdir(src, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BR_SRC", filepath.Dir(src))
	cfg := config.Config{
		Name:      "ex1",
		Resources: config.Resources{CPUs: 1, Memory: 512 * config.MiB, Disk: config.GiB},
		Mounts:    []config.Mount{{Source: "$BR_SRC/code", Target: "/work", Mode: config.MountCopy}},
	}
	if _, err := b.Create(context.Background(), CreateSpec{Config: cfg, ImagePath: testBundle(t)}); err != nil {
		t.Fatal(err)
	}
	rec := loadRec(t, b, "ex1")
	if len(rec.Mounts) != 1 || rec.Mounts[0].Source != src || rec.Mounts[0].Mode != config.MountCopy {
		t.Errorf("mounts = %+v", rec.Mounts)
	}

	cfg.Name = "ex2"
	cfg.Mounts[0].Source = "$BR_UNDEFINED/code"
	_, err := b.Create(context.Background(), CreateSpec{Config: cfg, ImagePath: testBundle(t)})
	if err == nil || !strings.Contains(err.Error(), "BR_UNDEFINED is not defined") {
		t.Errorf("undefined variable: %v", err)
	}
	if _, _, err := b.load("ex2"); err == nil {
		t.Error("a failed create left a VM behind")
	}
}

func TestCreateChecksProvisionAgainstGuest(t *testing.T) {
	b := newTestBackend(t)
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	fakeBin(t, "qemu-system-aarch64", `exit 0`)
	fakeFirmware(t)
	mk := func(name string, steps ...config.Provision) config.Config {
		return config.Config{
			Name:      name,
			Resources: config.Resources{CPUs: 2, Memory: 4 * config.GiB, Disk: 64 * config.GiB},
			Provision: steps,
		}
	}
	win := windowsBundle(t, false)
	for name, tt := range map[string]struct {
		img  string
		step config.Provision
		want string
	}{
		"cmd on linux":    {testBundle(t), config.Provision{Name: "s", Run: "x", Shell: "cmd"}, `provision step "s": shell "cmd" is not available on a linux guest`},
		"sh on windows":   {win, config.Provision{Name: "s", Run: "x", Shell: "sh"}, `shell "sh" is not available on a windows guest`},
		"user on windows": {win, config.Provision{Name: "s", Run: "x", User: "bob"}, "user is not supported on a Windows guest"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := b.Create(context.Background(), CreateSpec{Config: mk("pc", tt.step), ImagePath: tt.img})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
	// The same steps are fine where the guest has the shell.
	if _, err := b.Create(context.Background(), CreateSpec{Config: mk("pc-ok", config.Provision{Name: "s", Run: "x", Shell: "cmd"}), ImagePath: win}); err != nil {
		t.Errorf("cmd on windows: %v", err)
	}
}

func execCommands(g *fakeAgentGuest) [][]string {
	var out [][]string
	for _, r := range g.requests(agent.OpExec) {
		out = append(out, r.Command)
	}
	return out
}

func TestStartChownsCopiedMountToOwner(t *testing.T) {
	b := newTestBackend(t)
	t.Setenv(EnvBootTimeout, "10s")
	work := t.TempDir()
	dir := startableVM(t, b, vmRecord{
		ID: "own",
		Mounts: []vmMount{
			{Source: work, Target: "/home/builder/src", Mode: config.MountCopy, Owner: "builder:builder"},
			{Source: work, Target: "/seed", Mode: config.MountCopy},
		},
		Provision: []config.Provision{{Name: "after", Run: "true"}},
	})
	g := &fakeAgentGuest{}
	bootFakeAgentGuest(t, dir, g)
	if err := b.Start(context.Background(), "own"); err != nil {
		t.Fatal(err)
	}
	var chowns [][]string
	for _, c := range execCommands(g) {
		if c[0] == "chown" {
			chowns = append(chowns, c)
		}
	}
	// Only the mount with an owner is chowned, and with its own target.
	if len(chowns) != 1 || strings.Join(chowns[0], " ") != "chown -R -- builder:builder /home/builder/src" {
		t.Errorf("chown commands = %v", chowns)
	}
	// The order is mkdir, put, chown, then provision.
	var order []string
	for _, r := range g.requests(agent.OpExec) {
		order = append(order, r.Command[0])
	}
	if got := strings.Join(order, ","); !strings.HasPrefix(got, "mkdir,chown,mkdir,/bin/sh") {
		t.Errorf("exec order = %s", got)
	}
}

func TestStartChownFailureFailsStart(t *testing.T) {
	b := newTestBackend(t)
	t.Setenv(EnvBootTimeout, "10s")
	dir := startableVM(t, b, vmRecord{
		ID:     "ownfail",
		Mounts: []vmMount{{Source: t.TempDir(), Target: "/w", Mode: config.MountCopy, Owner: "nobody"}},
	})
	bootFakeAgentGuest(t, dir, &fakeAgentGuest{answer: func(r agent.Request) agent.Response {
		if r.Op == agent.OpExec && r.Command[0] == "chown" {
			return agent.Response{ExitCode: 1, Stderr: []byte("unknown user nobody")}
		}
		return agent.Response{}
	}})
	err := b.Start(context.Background(), "ownfail")
	if err == nil || !strings.Contains(err.Error(), "make nobody the owner of /w") || !strings.Contains(err.Error(), "unknown user nobody") {
		t.Fatalf("Start err = %v", err)
	}
	if rec := loadRec(t, b, "ownfail"); rec.Copied {
		t.Error("a failed chown must leave the copy to be repeated")
	}
}

func fakeGuestClient(t *testing.T, g *fakeAgentGuest) agent.Client {
	t.Helper()
	// t.TempDir() embeds the test name, which pushes a unix socket path past
	// the 104-byte limit on macOS; a short directory keeps it under.
	sockDir, err := os.MkdirTemp("", "bg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "a.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go g.serve(ln)
	return agent.Client{Socket: sock}
}

func TestCopyMountOnWindowsGuest(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	for target, want := range map[string]struct{ parent, mkdir string }{
		`C:\Work\app`: {"C:/Work/", "'C:/Work/'"},
		"C:/it's/app": {"C:/it's/", "'C:/it''s/'"},
		"/work/app":   {"/work/", "'/work/'"},
	} {
		g := &fakeAgentGuest{}
		mt := vmMount{Source: src, Target: target, Mode: config.MountCopy}
		if err := copyMount(context.Background(), fakeGuestClient(t, g), image.OSWindows, mt); err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		cmds := execCommands(g)
		if len(cmds) != 1 || cmds[0][0] != "powershell.exe" || !strings.Contains(cmds[0][len(cmds[0])-1], "[System.IO.Directory]::CreateDirectory("+want.mkdir+")") {
			t.Errorf("%s: exec = %v", target, cmds)
		}
		puts := g.requests(agent.OpPut)
		if len(puts) == 0 || puts[0].Path != want.parent {
			t.Errorf("%s: put = %+v, want path %s", target, puts, want.parent)
		}
	}
}

func TestCopyMountOnWindowsGuestFailures(t *testing.T) {
	src := t.TempDir()
	mt := vmMount{Source: src, Target: `D:\`, Mode: config.MountCopy}
	err := copyMount(context.Background(), fakeGuestClient(t, &fakeAgentGuest{}), image.OSWindows, mt)
	if err == nil || !strings.Contains(err.Error(), "below the root") {
		t.Errorf("drive root err = %v", err)
	}
	mt.Target = `D:\x`
	g := &fakeAgentGuest{answer: func(agent.Request) agent.Response {
		return agent.Response{ExitCode: 1, Stderr: []byte("Access denied")}
	}}
	err = copyMount(context.Background(), fakeGuestClient(t, g), image.OSWindows, mt)
	if err == nil || !strings.Contains(err.Error(), "powershell.exe failed") || !strings.Contains(err.Error(), "Access denied") {
		t.Errorf("mkdir err = %v", err)
	}
}

func TestCheckMounts(t *testing.T) {
	copyOf := func(target, owner string) []config.Mount {
		return []config.Mount{{Source: ".", Target: target, Mode: config.MountCopy, Owner: owner}}
	}
	tests := []struct {
		name    string
		os      string
		mounts  []config.Mount
		wantErr string
	}{
		{"linux share", image.OSLinux, []config.Mount{{Source: ".", Target: "/w"}}, ""},
		{"linux copy with owner", image.OSLinux, copyOf("/w", "1000:1000"), ""},
		{"windows copy", image.OSWindows, copyOf(`C:\w`, ""), ""},
		{"windows copy below slash", image.OSWindows, copyOf("/w", ""), ""},
		{"windows share", image.OSWindows, []config.Mount{{Source: ".", Target: "C:/w", Mode: config.MountShare}}, "share mount needs a Linux guest"},
		{"windows default mode is share", image.OSWindows, []config.Mount{{Source: ".", Target: "C:/w"}}, "share mount needs a Linux guest"},
		{"windows owner", image.OSWindows, copyOf("C:/w", "Administrator"), "owner is not supported on a Windows guest"},
		{"linux drive path", image.OSLinux, copyOf("C:/w", ""), "Windows path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkMounts(tt.os, tt.mounts, qemuShareWhy)
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Errorf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestCreateRecordsOwnerAndAcceptsWindowsCopy(t *testing.T) {
	b := newTestBackend(t)
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	fakeFirmware(t)
	_, err := b.Create(context.Background(), CreateSpec{
		Config: config.Config{
			Name:      "wc",
			Resources: config.Resources{CPUs: 2, Memory: 4 * config.GiB, Disk: 64 * config.GiB},
			Mounts:    []config.Mount{{Source: ".", Target: `C:\src`, Mode: config.MountCopy}},
		},
		ImagePath: windowsBundle(t, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := loadRec(t, b, "wc"); len(rec.Mounts) != 1 || rec.Mounts[0].Target != `C:\src` || !rec.Mounts[0].isCopy() {
		t.Errorf("mounts = %+v", rec.Mounts)
	}
}
