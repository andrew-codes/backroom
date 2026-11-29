package backend

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/hyperv"
)

// fakeHyperV is an in-memory Hyper-V host.
type fakeHyperV struct {
	mu       sync.Mutex
	states   map[string]string
	calls    []string
	diskSize uint64
	fail     map[string]error
	thumb    hyperv.Thumbnail
	keys     []hyperv.KeyAction
	pointer  [3]int
	specs    []hyperv.VMSpec
	// onStart runs when StartVM is called, to simulate the guest.
	onStart func(name string)
}

func newFakeHyperV() *fakeHyperV {
	return &fakeHyperV{states: map[string]string{}, diskSize: uint64(10 * config.GiB), fail: map[string]error{},
		thumb: hyperv.Thumbnail{Width: 2, Height: 1, Data: []byte{0xff, 0xff, 0x00, 0xf8}}}
}

func (f *fakeHyperV) setFail(op string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[op] = err
}

func (f *fakeHyperV) do(op, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, op+" "+name)
	return f.fail[op]
}

func (f *fakeHyperV) NewDisk(_ context.Context, d hyperv.DiskSpec) error {
	if err := f.do("newdisk", filepath.Base(d.Path)+" parent="+filepath.Base(d.Parent)); err != nil {
		return err
	}
	return os.WriteFile(d.Path, []byte("diff"), 0o600)
}

func (f *fakeHyperV) DiskSize(context.Context, string) (uint64, error) {
	return f.diskSize, f.do("disksize", "")
}

func (f *fakeHyperV) CreateVM(_ context.Context, s hyperv.VMSpec) error {
	if err := f.do("create", s.Name); err != nil {
		return err
	}
	f.mu.Lock()
	f.specs = append(f.specs, s)
	f.mu.Unlock()
	f.set(s.Name, "Off")
	return nil
}

func (f *fakeHyperV) StartVM(_ context.Context, name string) error {
	if err := f.do("start", name); err != nil {
		return err
	}
	f.set(name, "Running")
	if f.onStart != nil {
		f.onStart(name)
	}
	return nil
}

func (f *fakeHyperV) StopVM(_ context.Context, name string) error {
	if err := f.do("stop", name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.states[name]; ok {
		f.states[name] = "Off"
	}
	return nil
}

func (f *fakeHyperV) ShutdownVM(_ context.Context, name string) error {
	if err := f.do("shutdown", name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.states[name]; ok {
		f.states[name] = "Off"
	}
	return nil
}

func (f *fakeHyperV) RemoveVM(_ context.Context, name string) error {
	if err := f.do("remove", name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.states, name)
	return nil
}

func (f *fakeHyperV) VMStates(context.Context) (map[string]string, error) {
	if err := f.do("states", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for k, v := range f.states {
		out[k] = v
	}
	return out, nil
}

func (f *fakeHyperV) Screenshot(context.Context, string) (hyperv.Thumbnail, error) {
	return f.thumb, f.do("screenshot", "")
}

func (f *fakeHyperV) set(name, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.states[name] = state
}

func (f *fakeHyperV) state(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.states[name]
}

func (f *fakeHyperV) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

// agentDial serves the real agent over an in-memory pipe, like a booted guest.
func agentDial(context.Context, string) (io.ReadWriteCloser, error) {
	host, guest := net.Pipe()
	go func() {
		_ = agent.Serve(context.Background(), guest)
		_ = guest.Close()
	}()
	return host, nil
}

func deadDial(context.Context, string) (io.ReadWriteCloser, error) {
	return nil, errors.New("no pipe")
}

func newTestHyperV(t *testing.T, dial pipeDialer) (*hypervBackend, *fakeHyperV) {
	t.Helper()
	fake := newFakeHyperV()
	b := newHyperV(t.TempDir(), "", fake, dial)
	b.statePoll = 10 * time.Millisecond
	return b, fake
}

// vhdxImage writes an image bundle with a vhdx base disk.
func vhdxImage(t *testing.T, manifest string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"base.vhdx", "vmlinuz"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const vhdxManifest = `{"schema":1,"arch":"amd64","disk":"base.vhdx","disk_format":"vhdx"}`

func hvSpec(t *testing.T, name string) CreateSpec {
	t.Helper()
	return CreateSpec{
		ImagePath: vhdxImage(t, vhdxManifest),
		Config: config.Config{
			Name:      name,
			Resources: config.Resources{CPUs: 2, Memory: 512 * config.MiB, Disk: 4 * config.GiB},
		},
	}
}

func TestHyperVIdentity(t *testing.T) {
	b, _ := newTestHyperV(t, deadDial)
	if b.Name() != "hyperv" {
		t.Errorf("Name = %q", b.Name())
	}
	ctx := context.Background()
	if err := b.Copy(ctx, "x", CopyRequest{}); !errors.Is(err, ErrNotImplemented) {
		t.Errorf("Copy err = %v", err)
	}
}

func TestHyperVCreate(t *testing.T) {
	b, fake := newTestHyperV(t, deadDial)
	ctx := context.Background()
	vm, err := b.Create(ctx, hvSpec(t, "web"))
	if err != nil || vm.ID != "web" {
		t.Fatalf("Create = %+v, %v", vm, err)
	}
	if fake.count("newdisk disk.vhdx parent=base.vhdx") != 1 || fake.count("create web") != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
	st, err := b.Status(ctx, "web")
	if err != nil || st.State != StateCreated {
		t.Errorf("Status = %+v, %v", st, err)
	}
	if _, err := b.Create(ctx, hvSpec(t, "web")); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate create err = %v", err)
	}
	// A leftover state directory also counts as existing.
	if err := os.MkdirAll(b.vmDir("ghost"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Create(ctx, hvSpec(t, "ghost")); !errors.Is(err, ErrExists) {
		t.Errorf("leftover dir err = %v", err)
	}
}

func TestHyperVCreateRejects(t *testing.T) {
	ctx := context.Background()
	mut := func(f func(*CreateSpec)) CreateSpec { s := hvSpec(t, "vm"); f(&s); return s }
	for name, tc := range map[string]struct {
		spec    CreateSpec
		wantNIE bool
		want    string
	}{
		"mounts":    {mut(func(s *CreateSpec) { s.Config.Mounts = []config.Mount{{Source: "a", Target: "b"}} }), true, ""},
		"provision": {mut(func(s *CreateSpec) { s.Config.Provision = []config.Provision{{Name: "a", Run: "b"}} }), true, ""},
		"ports":     {mut(func(s *CreateSpec) { s.Config.Ports = []config.Port{{Host: config.Single(1), Guest: config.Single(2)}} }), true, ""},
		"bad name":  {mut(func(s *CreateSpec) { s.Config.Name = "Bad_Name" }), false, "invalid vm name"},
		"no image":  {mut(func(s *CreateSpec) { s.ImagePath = "" }), false, "no image path"},
		"no mfst":   {mut(func(s *CreateSpec) { s.ImagePath = t.TempDir() }), false, "manifest"},
		"qcow2 disk": {mut(func(s *CreateSpec) {
			s.ImagePath = vhdxImage(t, `{"schema":1,"arch":"amd64","disk":"base.vhdx","disk_format":"qcow2"}`)
		}), false, "vhdx disk"},
		"kernel": {mut(func(s *CreateSpec) { s.ImagePath = vhdxImage(t, `{"schema":1,"arch":"amd64","kernel":"vmlinuz"}`) }), false, "vhdx disk"},
	} {
		t.Run(name, func(t *testing.T) {
			b, _ := newTestHyperV(t, deadDial)
			_, err := b.Create(ctx, tc.spec)
			if err == nil {
				t.Fatal("want error")
			}
			if tc.wantNIE != errors.Is(err, ErrNotImplemented) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestHyperVCreateFailures(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	for _, op := range []string{"disksize", "states", "newdisk", "create"} {
		t.Run(op, func(t *testing.T) {
			b, fake := newTestHyperV(t, deadDial)
			fake.setFail(op, boom)
			if _, err := b.Create(ctx, hvSpec(t, "web")); !errors.Is(err, boom) {
				t.Fatalf("err = %v", err)
			}
			if _, err := os.Stat(b.vmDir("web")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("state dir left behind: %v", err)
			}
		})
	}
	t.Run("disk larger than base", func(t *testing.T) {
		b, fake := newTestHyperV(t, deadDial)
		fake.diskSize = uint64(config.GiB)
		_, err := b.Create(ctx, hvSpec(t, "web"))
		if err == nil || !strings.Contains(err.Error(), "4GiB") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("unwritable state dir", func(t *testing.T) {
		b, _ := newTestHyperV(t, deadDial)
		if err := os.WriteFile(filepath.Join(b.home, "vms"), []byte("file"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Create(ctx, hvSpec(t, "web")); err == nil {
			t.Error("want error")
		}
	})
}

func TestHyperVLifecycle(t *testing.T) {
	b, fake := newTestHyperV(t, agentDial)
	ctx := context.Background()
	if _, err := b.Create(ctx, hvSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	st, err := b.Status(ctx, "web")
	if err != nil || st.State != StateRunning {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	// Starting a running VM does nothing more.
	before := fake.count("start web")
	if err := b.Start(ctx, "web"); err != nil || fake.count("start web") != before {
		t.Errorf("second Start: %v, start calls %d -> %d", err, before, fake.count("start web"))
	}

	res, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"go", "env", "GOOS"}})
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(string(res.Stdout)) != runtime.GOOS {
		t.Errorf("Exec = %+v, %v", res, err)
	}
	res, err = b.Exec(ctx, "web", ExecRequest{Command: []string{"go", "run", "no-such-file.go"}})
	if err != nil || res.ExitCode == 0 {
		t.Errorf("failing Exec = %+v, %v", res, err)
	}
	if _, err := b.Exec(ctx, "web", ExecRequest{}); err == nil {
		t.Error("empty command should fail")
	}
	var streamOut, streamErr strings.Builder
	code, err := b.ExecStream(ctx, "web", ExecRequest{Command: []string{"go", "env", "GOOS"}}, &streamOut, &streamErr)
	if err != nil || code != 0 || strings.TrimSpace(streamOut.String()) != runtime.GOOS {
		t.Errorf("ExecStream = %d %q %q, %v", code, streamOut.String(), streamErr.String(), err)
	}

	png1, err := b.Screenshot(ctx, "web")
	if err != nil {
		t.Fatal(err)
	}
	if img, err := png.Decode(bytes.NewReader(png1)); err != nil || img.Bounds().Dx() != 2 {
		t.Errorf("screenshot png: %v", err)
	}

	list, err := b.List(ctx)
	if err != nil || len(list) != 1 || list[0].State != StateRunning {
		t.Errorf("List = %+v, %v", list, err)
	}

	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if st, _ := b.Status(ctx, "web"); st.State != StateStopped {
		t.Errorf("after Stop: %+v", st)
	}
	if err := b.Stop(ctx, "web"); err != nil { // idempotent
		t.Error(err)
	}
	if _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"x"}}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("Exec on stopped vm: %v", err)
	}
	if _, err := b.ExecStream(ctx, "web", ExecRequest{Command: []string{"x"}}, nil, nil); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("ExecStream on stopped vm: %v", err)
	}
	if _, err := b.Screenshot(ctx, "web"); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("Screenshot on stopped vm: %v", err)
	}

	if err := b.Delete(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Status(ctx, "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Status after Delete: %v", err)
	}
	if fake.state("web") != "" {
		t.Error("vm still in hyper-v")
	}
}

func TestHyperVStartFailures(t *testing.T) {
	ctx := context.Background()
	t.Run("unknown", func(t *testing.T) {
		b, _ := newTestHyperV(t, deadDial)
		if err := b.Start(ctx, "nope"); !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("missing from hyper-v", func(t *testing.T) {
		b, fake := newTestHyperV(t, deadDial)
		if _, err := b.Create(ctx, hvSpec(t, "web")); err != nil {
			t.Fatal(err)
		}
		fake.mu.Lock()
		delete(fake.states, "web")
		fake.mu.Unlock()
		if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "missing from Hyper-V") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("states error", func(t *testing.T) {
		b, fake := newTestHyperV(t, deadDial)
		if _, err := b.Create(ctx, hvSpec(t, "web")); err != nil {
			t.Fatal(err)
		}
		fake.setFail("states", errors.New("denied"))
		if err := b.Start(ctx, "web"); err == nil {
			t.Error("want error")
		}
		if _, err := b.Status(ctx, "web"); err == nil {
			t.Error("Status: want error")
		}
		if _, err := b.List(ctx); err == nil {
			t.Error("List: want error")
		}
		if _, err := b.Exec(ctx, "web", ExecRequest{}); err == nil {
			t.Error("Exec: want error")
		}
	})
	t.Run("start-vm error", func(t *testing.T) {
		b, fake := newTestHyperV(t, deadDial)
		if _, err := b.Create(ctx, hvSpec(t, "web")); err != nil {
			t.Fatal(err)
		}
		fake.setFail("start", errors.New("no memory"))
		if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "no memory") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("guest never answers", func(t *testing.T) {
		t.Setenv(EnvBootTimeout, "300ms")
		b, fake := newTestHyperV(t, deadDial)
		if _, err := b.Create(ctx, hvSpec(t, "web")); err != nil {
			t.Fatal(err)
		}
		err := b.Start(ctx, "web")
		if err == nil || !strings.Contains(err.Error(), "did not become ready") {
			t.Errorf("err = %v", err)
		}
		if fake.state("web") != "Off" {
			t.Errorf("vm left %s", fake.state("web"))
		}
	})
	t.Run("vm dies while booting", func(t *testing.T) {
		t.Setenv(EnvBootTimeout, "1m")
		b, fake := newTestHyperV(t, deadDial)
		if _, err := b.Create(ctx, hvSpec(t, "web")); err != nil {
			t.Fatal(err)
		}
		fake.onStart = func(name string) {
			go func() {
				time.Sleep(50 * time.Millisecond)
				fake.set(name, "Off")
			}()
		}
		done := make(chan error, 1)
		go func() { done <- b.Start(ctx, "web") }()
		select {
		case err := <-done:
			if err == nil {
				t.Error("want error")
			}
		case <-time.After(20 * time.Second):
			t.Fatal("Start kept waiting for a dead vm")
		}
	})
}

func TestHyperVStatusReconcilesLostVM(t *testing.T) {
	b, fake := newTestHyperV(t, agentDial)
	ctx := context.Background()
	if _, err := b.Create(ctx, hvSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	fake.set("web", "Off") // crashed without a Stop
	if st, err := b.Status(ctx, "web"); err != nil || st.State != StateStopped {
		t.Errorf("Status = %+v, %v", st, err)
	}
	rec, _, err := b.load("web")
	if err != nil || rec.State != StateStopped {
		t.Errorf("record = %+v, %v", rec, err)
	}
}

func TestHyperVListSorted(t *testing.T) {
	b, _ := newTestHyperV(t, deadDial)
	ctx := context.Background()
	if got, err := b.List(ctx); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty List = %v, %v", got, err)
	}
	for _, n := range []string{"zed", "alpha"} {
		if _, err := b.Create(ctx, hvSpec(t, n)); err != nil {
			t.Fatal(err)
		}
	}
	// Stray files and directories without a record are ignored.
	if err := os.WriteFile(filepath.Join(b.home, "vms", "stray"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(b.home, "vms", "norecord"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := b.List(ctx)
	if err != nil || len(got) != 2 || got[0].VM.Name != "alpha" || got[1].VM.Name != "zed" {
		t.Errorf("List = %+v, %v", got, err)
	}
}

func TestHyperVUnknownVM(t *testing.T) {
	b, _ := newTestHyperV(t, deadDial)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"status":     func() error { _, err := b.Status(ctx, "nope"); return err },
		"stop":       func() error { return b.Stop(ctx, "nope") },
		"delete":     func() error { return b.Delete(ctx, "nope") },
		"exec":       func() error { _, err := b.Exec(ctx, "nope", ExecRequest{}); return err },
		"screenshot": func() error { _, err := b.Screenshot(ctx, "nope"); return err },
		"bad id":     func() error { _, err := b.Status(ctx, "../x"); return err },
	} {
		if err := call(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestHyperVBadRecord(t *testing.T) {
	b, _ := newTestHyperV(t, deadDial)
	if err := os.MkdirAll(b.vmDir("bad"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.vmDir("bad"), "vm.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := b.Status(ctx, "bad"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("Status err = %v", err)
	}
	if _, err := b.List(ctx); err == nil {
		t.Error("List should report the unreadable record")
	}
}

func TestHyperVStopAndDeleteErrors(t *testing.T) {
	b, fake := newTestHyperV(t, agentDial)
	ctx := context.Background()
	if _, err := b.Create(ctx, hvSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	fake.setFail("stop", errors.New("busy"))
	if err := b.Stop(ctx, "web"); err == nil {
		t.Error("Stop: want error")
	}
	fake.setFail("remove", errors.New("busy"))
	if err := b.Delete(ctx, "web"); err == nil {
		t.Error("Delete: want error")
	}
	if _, err := os.Stat(b.vmDir("web")); err != nil {
		t.Error("files must stay when the vm could not be removed")
	}
}

func TestHyperVScreenshotErrors(t *testing.T) {
	b, fake := newTestHyperV(t, agentDial)
	ctx := context.Background()
	if _, err := b.Create(ctx, hvSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	fake.setFail("screenshot", errors.New("no video"))
	if _, err := b.Screenshot(ctx, "web"); err == nil || !strings.Contains(err.Error(), "no video") {
		t.Errorf("err = %v", err)
	}
}

func TestHyperVAgentClientDialsPipe(t *testing.T) {
	var got string
	b, _ := newTestHyperV(t, func(_ context.Context, path string) (io.ReadWriteCloser, error) {
		got = path
		return nil, errors.New("stop here")
	})
	_ = b.agentClient("web").Ping(context.Background())
	if got != `\\.\pipe\backroom-web` {
		t.Errorf("pipe = %q", got)
	}
}

func TestFormatSize(t *testing.T) {
	for in, want := range map[config.Size]string{4 * config.GiB: "4GiB", 512 * config.MiB: "512MiB", 1000: "1000 bytes"} {
		if got := formatSize(in); got != want {
			t.Errorf("formatSize(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestHyperVExecDefaults(t *testing.T) {
	b, _ := newTestHyperV(t, agentDial)
	ctx := context.Background()
	useSecrets(t, map[string]string{"HOST_TOKEN": "s3cret-value"}, nil)
	sp := hvSpec(t, "web")
	sp.Config.Env = map[string]string{"MODE": "dev"}
	sp.Config.Secrets = []config.Secret{{Name: "TOKEN", FromEnv: "HOST_TOKEN"}}
	sp.Config.Workdir = t.TempDir()
	if _, err := b.Create(ctx, sp); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	res, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"go", "env", "GOOS"}, Env: map[string]string{"MODE": "flag"}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec = %+v, %v", res, err)
	}
	var streamed strings.Builder
	if code, err := b.ExecStream(ctx, "web", ExecRequest{Command: []string{"go", "env", "GOOS"}}, &streamed, nil); err != nil || code != 0 || strings.TrimSpace(streamed.String()) != runtime.GOOS {
		t.Fatalf("ExecStream = %d %q, %v", code, streamed.String(), err)
	}
	assertNoSecretOnDisk(t, b.vmDir("web"), "s3cret-value")
	rec, _, err := b.load("web")
	if err != nil || rec.Exec.Secrets[0].FromEnv != "HOST_TOKEN" || rec.Exec.Workdir != sp.Config.Workdir {
		t.Errorf("record = %+v, %v", rec, err)
	}
	useSecrets(t, nil, nil)
	if _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"x"}}); err == nil || !strings.Contains(err.Error(), "HOST_TOKEN is not set") {
		t.Errorf("missing secret err = %v", err)
	}
	if _, err := b.ExecStream(ctx, "web", ExecRequest{Command: []string{"x"}}, nil, nil); err == nil || !strings.Contains(err.Error(), "HOST_TOKEN is not set") {
		t.Errorf("ExecStream missing secret err = %v", err)
	}
}

func TestHyperVStopGraceful(t *testing.T) {
	b, fake := newTestHyperV(t, agentDial)
	ctx := context.Background()
	if err := b.StopGraceful(ctx, "nope", time.Second); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown vm: %v", err)
	}
	if _, err := b.Create(ctx, hvSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.StopGraceful(ctx, "web", time.Second); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(fake.calls, ",")
	if !strings.Contains(calls, "shutdown web") || !strings.Contains(calls, "stop web") {
		t.Errorf("want a clean shutdown request, then the forced stop: %s", calls)
	}
	if st, _ := b.Status(ctx, "web"); st.State != StateStopped {
		t.Errorf("state = %s", st.State)
	}
	// A guest that cannot shut down cleanly is still turned off.
	fake.setFail("shutdown", errors.New("no integration service"))
	if err := b.StopGraceful(ctx, "web", time.Second); err != nil {
		t.Fatalf("fallback: %v", err)
	}
}

func TestHyperVCreateNetworkMode(t *testing.T) {
	for mode, wantNone := range map[string]bool{"": false, "nat": false, "none": true} {
		b, ctl := newTestHyperV(t, deadDial)
		s := hvSpec(t, "vm")
		s.Config.Network.Mode = mode
		if _, err := b.Create(context.Background(), s); err != nil {
			t.Fatalf("%q: %v", mode, err)
		}
		if got := ctl.specs[0].NoNetwork; got != wantNone {
			t.Errorf("mode %q: NoNetwork = %v, want %v", mode, got, wantNone)
		}
	}
}

func TestHyperVStopGraceful(t *testing.T) {
	b, fake := newTestHyperV(t, agentDial)
	ctx := context.Background()
	if err := b.StopGraceful(ctx, "nope", time.Second); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown vm: %v", err)
	}
	if _, err := b.Create(ctx, hvSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.StopGraceful(ctx, "web", time.Second); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(fake.calls, ",")
	if !strings.Contains(calls, "shutdown web") || !strings.Contains(calls, "stop web") {
		t.Errorf("want a clean shutdown request, then the forced stop: %s", calls)
	}
	if st, _ := b.Status(ctx, "web"); st.State != StateStopped {
		t.Errorf("state = %s", st.State)
	}
	// A guest that cannot shut down cleanly is still turned off.
	fake.setFail("shutdown", errors.New("no integration service"))
	if err := b.StopGraceful(ctx, "web", time.Second); err != nil {
		t.Fatalf("fallback: %v", err)
	}
}

func TestHyperVCreateNetworkMode(t *testing.T) {
	for mode, wantNone := range map[string]bool{"": false, "nat": false, "none": true} {
		b, ctl := newTestHyperV(t, deadDial)
		s := hvSpec(t, "vm")
		s.Config.Network.Mode = mode
		if _, err := b.Create(context.Background(), s); err != nil {
			t.Fatalf("%q: %v", mode, err)
		}
		if got := ctl.specs[0].NoNetwork; got != wantNone {
			t.Errorf("mode %q: NoNetwork = %v, want %v", mode, got, wantNone)
		}
	}
}
