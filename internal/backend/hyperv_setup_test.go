package backend

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/hyperv"
)

// hvGuest is a stand-in guest agent behind a pipe dialer: it records each
// request and answers through answer (an empty success by default).
type hvGuest struct {
	mu     sync.Mutex
	reqs   []agent.Request
	answer func(agent.Request) agent.Response
}

func (g *hvGuest) requests(op string) []agent.Request {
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

func (g *hvGuest) dial(context.Context, string) (io.ReadWriteCloser, error) {
	host, guest := net.Pipe()
	go func() {
		defer func() { _ = guest.Close() }()
		sc := bufio.NewScanner(guest)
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
			if _, err := guest.Write(append(data, '\n')); err != nil {
				return
			}
		}
	}()
	return host, nil
}

func hvCreate(t *testing.T, b *hypervBackend, spec CreateSpec) {
	t.Helper()
	if _, err := b.Create(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
}

func hvRecord(t *testing.T, b *hypervBackend, id string) *hypervRecord {
	t.Helper()
	rec, _, err := b.load(id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestHyperVCreateRecordsSetup(t *testing.T) {
	b, _ := newTestHyperV(t, deadDial)
	src := t.TempDir()
	spec := hvSpec(t, "web")
	spec.Config.Mounts = []config.Mount{{Source: src, Target: "/work", ReadOnly: true}, {Source: src, Target: "/copy", Mode: config.MountCopy}}
	spec.Config.Ports = []config.Port{{Host: config.PortRange{Start: 8000, End: 8002}, Guest: config.PortRange{Start: 9000, End: 9002}}}
	spec.Config.Provision = []config.Provision{{Name: "a", Run: "echo", Shell: "bash"}}
	hvCreate(t, b, spec)
	rec := hvRecord(t, b, "web")
	if len(rec.Mounts) != 2 || rec.Mounts[0].Source != src || !rec.Mounts[0].ReadOnly || !rec.Mounts[1].isCopy() {
		t.Errorf("mounts = %+v", rec.Mounts)
	}
	if len(rec.Ports) != 1 || len(rec.Provision) != 1 || rec.Copied || rec.Provisioned {
		t.Errorf("record = %+v", rec)
	}
	if got := rec.forwards(); len(got) != 3 || got[2] != (hyperv.Forward{Host: 8002, Guest: 9002}) {
		t.Errorf("forwards = %+v", got)
	}
}

func TestHyperVCreateRejectsSetup(t *testing.T) {
	ctx := context.Background()
	winManifest := `{"schema":1,"arch":"arm64","os":"windows","disk":"base.vhdx","disk_format":"vhdx"}`
	for name, tc := range map[string]struct {
		mut  func(*CreateSpec)
		want string
	}{
		"mounts on windows": {func(s *CreateSpec) {
			s.ImagePath = vhdxImage(t, winManifest)
			s.Config.Mounts = []config.Mount{{Source: ".", Target: "/w"}}
		}, "share mount needs a Linux guest"},
		"udp": {func(s *CreateSpec) {
			s.Config.Ports = []config.Port{{Host: config.Single(1), Guest: config.Single(2), Protocol: "udp"}}
		}, "tcp only"},
		"cmd on linux": {func(s *CreateSpec) {
			s.Config.Provision = []config.Provision{{Name: "a", Run: "x", Shell: "cmd"}}
		}, "not available on a linux guest"},
		"user on windows": {func(s *CreateSpec) {
			s.ImagePath = vhdxImage(t, winManifest)
			s.Config.Provision = []config.Provision{{Name: "a", Run: "x", User: "bob"}}
		}, "user is not supported"},
		"undefined var": {func(s *CreateSpec) {
			s.Config.Mounts = []config.Mount{{Source: "$BR_HV_UNDEFINED/x", Target: "/w"}}
		}, "BR_HV_UNDEFINED"},
	} {
		t.Run(name, func(t *testing.T) {
			b, fake := newTestHyperV(t, deadDial)
			spec := hvSpec(t, "vm")
			tc.mut(&spec)
			if _, err := b.Create(ctx, spec); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if fake.count("create vm") != 0 {
				t.Error("created a vm anyway")
			}
		})
	}
	t.Run("provision and ports on windows are fine", func(t *testing.T) {
		b, _ := newTestHyperV(t, deadDial)
		spec := hvSpec(t, "vm")
		spec.ImagePath = vhdxImage(t, winManifest)
		spec.Config.Ports = []config.Port{{Host: config.Single(1), Guest: config.Single(2)}}
		spec.Config.Provision = []config.Provision{{Name: "a", Run: "x", Shell: "cmd"}}
		hvCreate(t, b, spec)
	})
}

func TestHyperVStartSharesCopiesProvisionsAndForwards(t *testing.T) {
	t.Setenv(EnvBootTimeout, "10s")
	g := &hvGuest{}
	b, fake := newTestHyperV(t, g.dial)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := hvSpec(t, "web")
	spec.Config.Mounts = []config.Mount{
		{Source: src, Target: "/copied", Mode: config.MountCopy},
		{Source: src, Target: "/shared", ReadOnly: true},
		{Source: src, Target: "/rw"},
	}
	spec.Config.Ports = []config.Port{{Host: config.PortRange{Start: 8000, End: 8001}, Guest: config.PortRange{Start: 80, End: 81}}}
	spec.Config.Provision = []config.Provision{{Name: "setup", Run: "echo hi", Shell: "bash", User: "builder"}}
	hvCreate(t, b, spec)
	ctx := context.Background()
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}

	if len(fake.shared) != 1 {
		t.Fatalf("shares = %+v", fake.shared)
	}
	sp := fake.shared[0]
	if sp.VM != "web" || sp.User != hyperv.ShareUser("web") || len(sp.Password) != 35 || !strings.HasSuffix(sp.Password, "-Aa") || sp.GuestAddr != "172.20.0.5" {
		t.Errorf("share spec = %+v", sp)
	}
	// The copy mount keeps slot 0, so the shares are named after slots 1 and 2.
	if len(sp.Shares) != 2 || sp.Shares[0] != (hyperv.Share{Name: hyperv.ShareName("web", 1), Path: src, ReadOnly: true}) ||
		sp.Shares[1].Name != hyperv.ShareName("web", 2) || sp.Shares[1].ReadOnly {
		t.Errorf("shares = %+v", sp.Shares)
	}
	mounts := g.requests(agent.OpMount)
	if len(mounts) != 2 {
		t.Fatalf("mount requests = %+v", mounts)
	}
	m := mounts[0]
	if m.FSType != "cifs" || m.Path != "/shared" || !m.ReadOnly || m.Source != "//172.20.0.1/"+hyperv.ShareName("web", 1) ||
		m.Options != "vers=3.0,ip=172.20.0.1,username="+sp.User+",password="+sp.Password {
		t.Errorf("first mount = %+v", m)
	}
	if mounts[1].Path != "/rw" || mounts[1].ReadOnly {
		t.Errorf("second mount = %+v", mounts[1])
	}
	if len(fake.forwarded) != 2 || fake.forwarded[1] != (hyperv.Forward{Host: 8001, Guest: 81}) {
		t.Errorf("forwards = %+v", fake.forwarded)
	}
	if len(g.requests(agent.OpPut)) == 0 {
		t.Error("copy mount sent nothing")
	}
	var step agent.Request
	for _, r := range g.requests(agent.OpExec) {
		if strings.Contains(strings.Join(r.Command, " "), "echo hi") {
			step = r
		}
	}
	if strings.Join(step.Command, "|") != "/bin/bash|-c|echo hi" || step.User != "builder" {
		t.Errorf("provision step = %+v", step)
	}
	rec := hvRecord(t, b, "web")
	if !rec.Copied || !rec.Provisioned || rec.State != StateRunning {
		t.Errorf("record = %+v", rec)
	}
	if strings.Contains(readFile(t, filepath.Join(b.vmDir("web"), "vm.json")), sp.Password) {
		t.Error("the share password was stored")
	}

	// Stop removes the host side; the next Start shares and forwards again
	// with a new password, and neither copies nor provisions twice.
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if len(fake.unshared) != 1 || len(fake.unshared[0]) != 2 || len(fake.unfwd) != 2 {
		t.Errorf("unshared = %v, unforwarded = %v", fake.unshared, fake.unfwd)
	}
	puts, execs := len(g.requests(agent.OpPut)), len(g.requests(agent.OpExec))
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if len(fake.shared) != 2 || fake.shared[1].Password == sp.Password {
		t.Error("second boot did not make a fresh share")
	}
	if len(g.requests(agent.OpMount)) != 4 || len(fake.forwarded) != 4 {
		t.Errorf("mounts = %d, forwards = %d", len(g.requests(agent.OpMount)), len(fake.forwarded))
	}
	if len(g.requests(agent.OpPut)) != puts || len(g.requests(agent.OpExec)) != execs {
		t.Error("second boot copied or provisioned again")
	}

	if err := b.Delete(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if len(fake.unshared) != 2 || len(fake.unfwd) != 4 {
		t.Errorf("after delete: unshared = %v, unforwarded = %v", fake.unshared, fake.unfwd)
	}
}

func TestHyperVStartWithoutSetupSkipsHostWork(t *testing.T) {
	t.Setenv(EnvBootTimeout, "10s")
	g := &hvGuest{}
	b, fake := newTestHyperV(t, g.dial)
	hvCreate(t, b, hvSpec(t, "plain"))
	ctx := context.Background()
	if err := b.Start(ctx, "plain"); err != nil {
		t.Fatal(err)
	}
	if err := b.Stop(ctx, "plain"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"guestaddr ", "hostaddr ", "share plain", "unshare plain", "unforward "} {
		if fake.count(c) != 0 {
			t.Errorf("unexpected call %q", c)
		}
	}
}

func TestHyperVStartSetupFailures(t *testing.T) {
	t.Setenv(EnvBootTimeout, "10s")
	boom := errors.New("boom")
	src := t.TempDir()
	withShare := func(s *CreateSpec) { s.Config.Mounts = []config.Mount{{Source: src, Target: "/w"}} }
	withPort := func(s *CreateSpec) {
		s.Config.Ports = []config.Port{{Host: config.Single(80), Guest: config.Single(80)}}
	}
	for name, tc := range map[string]struct {
		mut    func(*CreateSpec)
		fail   string
		answer func(agent.Request) agent.Response
		addr   string
		want   string
	}{
		"guest address": {withPort, "guestaddr", nil, "172.20.0.5", "boom"},
		"no address":    {withPort, "", nil, "", "no IPv4 address"},
		"host address":  {withShare, "hostaddr", nil, "172.20.0.5", "share host folders: boom"},
		"share":         {withShare, "share", nil, "172.20.0.5", "share host folders: boom"},
		"forward":       {withPort, "forward", nil, "172.20.0.5", "forward ports: boom"},
		"guest mount":   {withShare, "", func(agent.Request) agent.Response { return agent.Response{Error: "no cifs"} }, "172.20.0.5", "no cifs"},
		"copy": {func(s *CreateSpec) {
			s.Config.Mounts = []config.Mount{{Source: src, Target: "/", Mode: config.MountCopy}}
		}, "", nil, "172.20.0.5", "below the root"},
		"provision step": {func(s *CreateSpec) { s.Config.Provision = []config.Provision{{Name: "bad", Run: "x"}} }, "", func(agent.Request) agent.Response { return agent.Response{ExitCode: 3, Stderr: []byte("nope")} }, "172.20.0.5", `provision step "bad" failed with exit code 3`},
	} {
		t.Run(name, func(t *testing.T) {
			g := &hvGuest{answer: tc.answer}
			b, fake := newTestHyperV(t, g.dial)
			b.addrWait = 50 * time.Millisecond
			fake.guestAddr = tc.addr
			spec := hvSpec(t, "web")
			tc.mut(&spec)
			hvCreate(t, b, spec)
			if tc.fail != "" {
				fake.setFail(tc.fail, boom)
			}
			err := b.Start(context.Background(), "web")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if fake.state("web") != "Off" {
				t.Errorf("vm left %s", fake.state("web"))
			}
			if rec := hvRecord(t, b, "web"); rec.Copied || rec.Provisioned || rec.State != StateStopped {
				t.Errorf("record = %+v", rec)
			}
		})
	}
}

func TestHyperVMountErrorHidesPassword(t *testing.T) {
	t.Setenv(EnvBootTimeout, "10s")
	var pw string
	g := &hvGuest{}
	b, fake := newTestHyperV(t, g.dial)
	g.answer = func(r agent.Request) agent.Response {
		if r.Op == agent.OpMount {
			return agent.Response{Error: "bad option " + fake.shared[0].Password}
		}
		return agent.Response{}
	}
	spec := hvSpec(t, "web")
	spec.Config.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/w"}}
	hvCreate(t, b, spec)
	err := b.Start(context.Background(), "web")
	pw = fake.shared[0].Password
	if err == nil || strings.Contains(err.Error(), pw) || !strings.Contains(err.Error(), "***") {
		t.Errorf("err = %v", err)
	}
}

func TestHyperVTeardownErrors(t *testing.T) {
	t.Setenv(EnvBootTimeout, "10s")
	g := &hvGuest{}
	b, fake := newTestHyperV(t, g.dial)
	spec := hvSpec(t, "web")
	spec.Config.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/w"}}
	spec.Config.Ports = []config.Port{{Host: config.Single(80), Guest: config.Single(80)}}
	hvCreate(t, b, spec)
	ctx := context.Background()
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	fake.setFail("unshare", errors.New("denied"))
	fake.setFail("unforward", errors.New("no netsh"))
	err := b.Stop(ctx, "web")
	if err == nil || !strings.Contains(err.Error(), "remove shares: denied") || !strings.Contains(err.Error(), "remove port forwards: no netsh") {
		t.Errorf("Stop err = %v", err)
	}
	if err := b.Delete(ctx, "web"); err == nil {
		t.Error("Delete should report the failed teardown")
	}
}

func TestHyperVShareErrorHidesPassword(t *testing.T) {
	t.Setenv(EnvBootTimeout, "10s")
	g := &hvGuest{}
	b, fake := newTestHyperV(t, g.dial)
	spec := hvSpec(t, "web")
	spec.Config.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/w"}}
	hvCreate(t, b, spec)
	fake.setFail("share", errors.New("New-LocalUser failed"))
	// The fake echoes the password into the error, like PowerShell does.
	var seen string
	fake.onShare = func(pw string) { seen = pw }
	err := b.Start(context.Background(), "web")
	if err == nil || seen == "" || strings.Contains(err.Error(), seen) || !strings.Contains(err.Error(), "***") {
		t.Errorf("err = %v (password %q)", err, seen)
	}
}

func TestHyperVWindowsGuestCopiesButDoesNotShare(t *testing.T) {
	winManifest := `{"schema":1,"arch":"arm64","os":"windows","disk":"base.vhdx","disk_format":"vhdx"}`
	b, _ := newTestHyperV(t, deadDial)
	src := t.TempDir()
	spec := hvSpec(t, "win")
	spec.ImagePath = vhdxImage(t, winManifest)
	spec.Config.Mounts = []config.Mount{{Source: src, Target: `C:\work`, Mode: config.MountCopy}}
	hvCreate(t, b, spec)
	spec = hvSpec(t, "win2")
	spec.ImagePath = vhdxImage(t, winManifest)
	spec.Config.Mounts = []config.Mount{{Source: src, Target: `C:\work`, Mode: config.MountCopy, Owner: "bob"}}
	if _, err := b.Create(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "owner is not supported") {
		t.Errorf("owner err = %v", err)
	}
	spec.Config.Mounts = []config.Mount{{Source: src, Target: "/w", Mode: config.MountShare}}
	if _, err := b.Create(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "needs a Linux guest") {
		t.Errorf("share err = %v", err)
	}
	spec = hvSpec(t, "lin")
	spec.Config.Mounts = []config.Mount{{Source: src, Target: `C:\work`, Mode: config.MountCopy}}
	if _, err := b.Create(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "Windows path") {
		t.Errorf("windows path on linux err = %v", err)
	}
}
