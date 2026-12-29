package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/desktop"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/input"
)

// fakeDesktop is an in-memory desktop hypervisor.
type fakeDesktop struct {
	mu     sync.Mutex
	states map[string]desktop.State
	snaps  map[string][]string
	calls  []string
	fail   map[string]error
	specs  []desktop.Spec
	clones []desktop.Spec
	keys   [][]input.Press
	point  [3]int
	// noShutdown makes Shutdown succeed without turning the VM off, like a
	// guest that ignores the ACPI button.
	noShutdown bool
	// unsupported makes the display and input operations ErrNotSupported.
	unsupported bool
	// onStart runs when the VM starts.
	onStart func(id string)
}

func newFakeDesktop() *fakeDesktop {
	return &fakeDesktop{states: map[string]desktop.State{}, snaps: map[string][]string{}, fail: map[string]error{}}
}

func (f *fakeDesktop) do(op, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, op+" "+id)
	return f.fail[op]
}

func (f *fakeDesktop) setFail(op string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[op] = err
}

func (f *fakeDesktop) set(id string, s desktop.State) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.states[id] = s
}

func (f *fakeDesktop) count(call string) int {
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

func (f *fakeDesktop) Name() string                    { return "virtualbox" }
func (f *fakeDesktop) HoldAgent() bool                 { return false }
func (f *fakeDesktop) DiskFile(*image.Manifest) string { return "disk.vmdk" }
func (f *fakeDesktop) CheckImage(m *image.Manifest) error {
	if m.Disk == "" || m.DiskFormat != "vmdk" {
		return errors.New("virtualbox needs a vmdk disk")
	}
	return nil
}

func (f *fakeDesktop) MakeDisk(_ context.Context, base, dest string, _ *image.Manifest) error {
	if err := f.do("makedisk", filepath.Base(base)+"->"+filepath.Base(dest)); err != nil {
		return err
	}
	return os.WriteFile(dest, []byte("disk"), 0o600)
}

func (f *fakeDesktop) Define(_ context.Context, s desktop.Spec) error {
	if err := f.do("define", s.ID); err != nil {
		return err
	}
	f.mu.Lock()
	f.specs = append(f.specs, s)
	f.mu.Unlock()
	f.set(s.ID, desktop.StateOff)
	return nil
}

func (f *fakeDesktop) Start(_ context.Context, r desktop.Ref) error {
	if err := f.do("start", r.ID); err != nil {
		return err
	}
	f.set(r.ID, desktop.StateRunning)
	if f.onStart != nil {
		f.onStart(r.ID)
	}
	return nil
}

func (f *fakeDesktop) PowerOff(_ context.Context, r desktop.Ref) error {
	if err := f.do("poweroff", r.ID); err != nil {
		return err
	}
	f.set(r.ID, desktop.StateOff)
	return nil
}

func (f *fakeDesktop) Shutdown(_ context.Context, r desktop.Ref) error {
	if err := f.do("shutdown", r.ID); err != nil {
		return err
	}
	if !f.noShutdown {
		f.set(r.ID, desktop.StateOff)
	}
	return nil
}

func (f *fakeDesktop) Remove(_ context.Context, r desktop.Ref) error {
	if err := f.do("remove", r.ID); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.states, r.ID)
	return nil
}

func (f *fakeDesktop) States(context.Context) (map[string]desktop.State, error) {
	if err := f.do("states", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]desktop.State{}
	for k, v := range f.states {
		out[k] = v
	}
	return out, nil
}

func (f *fakeDesktop) Snapshot(_ context.Context, r desktop.Ref, name string) error {
	if err := f.do("snapshot", r.ID+" "+name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snaps[r.ID] = append(f.snaps[r.ID], name)
	return nil
}

func (f *fakeDesktop) Restore(_ context.Context, r desktop.Ref, name string) error {
	return f.do("restore", r.ID+" "+name)
}

func (f *fakeDesktop) DeleteSnapshot(_ context.Context, r desktop.Ref, name string) error {
	return f.do("delsnapshot", r.ID+" "+name)
}

func (f *fakeDesktop) Clone(_ context.Context, src desktop.Ref, dst desktop.Spec) error {
	if err := f.do("clone", src.ID+" "+dst.ID); err != nil {
		return err
	}
	f.mu.Lock()
	f.clones = append(f.clones, dst)
	f.mu.Unlock()
	f.set(dst.ID, desktop.StateOff)
	return nil
}

func (f *fakeDesktop) Screenshot(context.Context, desktop.Ref) ([]byte, error) {
	if f.unsupported {
		return nil, fmt.Errorf("no screenshot: %w", desktop.ErrNotSupported)
	}
	return []byte("PNG"), f.do("screenshot", "")
}

func (f *fakeDesktop) Keys(_ context.Context, _ desktop.Ref, p []input.Press) error {
	if f.unsupported {
		return fmt.Errorf("no keys: %w", desktop.ErrNotSupported)
	}
	f.mu.Lock()
	f.keys = append(f.keys, p)
	f.mu.Unlock()
	return f.do("keys", "")
}

func (f *fakeDesktop) Pointer(_ context.Context, _ desktop.Ref, x, y, button int) error {
	if f.unsupported {
		return fmt.Errorf("no pointer: %w", desktop.ErrNotSupported)
	}
	f.mu.Lock()
	f.point = [3]int{x, y, button}
	f.mu.Unlock()
	return f.do("pointer", "")
}

func newTestDesktop(t *testing.T, dial pipeDialer) (*desktopBackend, *fakeDesktop) {
	t.Helper()
	fake := newFakeDesktop()
	b := newDesktop(t.TempDir(), fake, true, dial)
	b.statePoll = 5 * time.Millisecond
	return b, fake
}

const (
	vmdkManifest    = `{"schema":1,"arch":"amd64","disk":"base.vmdk","disk_format":"vmdk"}`
	winVMDKManifest = `{"schema":1,"arch":"amd64","os":"windows","disk":"base.vmdk","disk_format":"vmdk"}`
)

func vmdkImage(t *testing.T, manifest string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"base.vmdk", "vmlinuz"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func dtSpec(t *testing.T, name string) CreateSpec {
	t.Helper()
	return CreateSpec{
		ImagePath: vmdkImage(t, vmdkManifest),
		Config: config.Config{
			Name:      name,
			Resources: config.Resources{CPUs: 2, Memory: 512 * config.MiB, Disk: 4 * config.GiB},
		},
	}
}

func TestDesktopIdentity(t *testing.T) {
	b, _ := newTestDesktop(t, deadDial)
	if b.Name() != "virtualbox" {
		t.Errorf("Name = %q", b.Name())
	}
	if _, err := b.Status(context.Background(), "Bad_Name"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Status of a bad id: %v", err)
	}
}

func TestDesktopEndpoint(t *testing.T) {
	b, _ := newTestDesktop(t, deadDial)
	if got := b.endpoint("web", "/x"); got != `\\.\pipe\backroom-virtualbox-web` {
		t.Errorf("pipe endpoint = %q", got)
	}
	b.pipes = false
	if got := b.endpoint("web", "/x"); got != filepath.Join("/x", "agent.sock") {
		t.Errorf("socket endpoint = %q", got)
	}
	if b.agentClient(&desktopRecord{ID: "web"}, "/x").Socket == "" {
		t.Error("a unix agent client dials the socket")
	}
}

func TestDesktopCreate(t *testing.T) {
	b, fake := newTestDesktop(t, deadDial)
	ctx := context.Background()
	spec := dtSpec(t, "web")
	spec.Config.Network.Mode = config.NetworkNone
	vm, err := b.Create(ctx, spec)
	if err != nil || vm.ID != "web" {
		t.Fatalf("Create = %+v, %v", vm, err)
	}
	if fake.count("makedisk base.vmdk->disk.vmdk") != 1 || fake.count("define web") != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
	s := fake.specs[0]
	if s.Arch != "amd64" || s.GuestOS != "linux" || s.CPUs != 2 || s.MemoryMiB != 512 || !s.NoNetwork ||
		s.Agent != `\\.\pipe\backroom-virtualbox-web` || !strings.HasSuffix(s.Disk, "disk.vmdk") {
		t.Errorf("spec = %+v", s)
	}
	st, err := b.Status(ctx, "web")
	if err != nil || st.State != StateCreated {
		t.Errorf("Status = %+v, %v", st, err)
	}
	if _, err := b.Create(ctx, dtSpec(t, "web")); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate create err = %v", err)
	}
	if err := os.MkdirAll(b.vmDir("ghost"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Create(ctx, dtSpec(t, "ghost")); !errors.Is(err, ErrExists) {
		t.Errorf("leftover dir err = %v", err)
	}
}

func TestDesktopCreateRejects(t *testing.T) {
	ctx := context.Background()
	mut := func(f func(*CreateSpec)) CreateSpec { s := dtSpec(t, "vm"); f(&s); return s }
	cases := map[string]struct {
		spec CreateSpec
		want string
		is   error
	}{
		"bad name": {mut(func(s *CreateSpec) { s.Config.Name = "Bad_Name" }), "invalid vm name", nil},
		"no image": {mut(func(s *CreateSpec) { s.ImagePath = "" }), "no image path", nil},
		"no mfst":  {mut(func(s *CreateSpec) { s.ImagePath = t.TempDir() }), "manifest", nil},
		"qcow2": {mut(func(s *CreateSpec) {
			s.ImagePath = vmdkImage(t, `{"schema":1,"arch":"amd64","disk":"base.vmdk","disk_format":"qcow2"}`)
		}), "vmdk disk", nil},
		"share mount": {mut(func(s *CreateSpec) {
			s.Config.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/data"}}
		}), "use mode: copy", ErrNotSupported},
		"windows path": {mut(func(s *CreateSpec) {
			s.Config.Mounts = []config.Mount{{Source: t.TempDir(), Target: `C:\data`, Mode: config.MountCopy}}
		}), "Windows path", nil},
		"provision on a bad shell": {mut(func(s *CreateSpec) {
			s.Config.Provision = []config.Provision{{Name: "x", Run: "true", Shell: config.ShellCmd}}
		}), "cmd", nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			b, _ := newTestDesktop(t, deadDial)
			_, err := b.Create(ctx, tc.spec)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("err = %v, want it to wrap %v", err, tc.is)
			}
		})
	}
	t.Run("socket path too long", func(t *testing.T) {
		b, _ := newTestDesktop(t, deadDial)
		b.pipes = false
		b.home = filepath.Join(t.TempDir(), strings.Repeat("d", 100))
		if _, err := b.Create(ctx, dtSpec(t, "vm")); err == nil || !strings.Contains(err.Error(), "too long") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestDesktopCreateFailures(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	for _, op := range []string{"states", "makedisk", "define"} {
		t.Run(op, func(t *testing.T) {
			b, fake := newTestDesktop(t, deadDial)
			fake.setFail(op, boom)
			if _, err := b.Create(ctx, dtSpec(t, "web")); !errors.Is(err, boom) {
				t.Fatalf("err = %v", err)
			}
			if _, err := os.Stat(b.vmDir("web")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("state dir left behind: %v", err)
			}
		})
	}
	t.Run("unwritable state dir", func(t *testing.T) {
		b, _ := newTestDesktop(t, deadDial)
		if err := os.WriteFile(b.root(), []byte("file"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Create(ctx, dtSpec(t, "web")); err == nil {
			t.Error("want error")
		}
	})
}

func TestDesktopLifecycle(t *testing.T) {
	b, fake := newTestDesktop(t, agentDial)
	ctx := context.Background()
	if _, err := b.Create(ctx, dtSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	st, err := b.Status(ctx, "web")
	if err != nil || st.State != StateRunning {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	before := fake.count("start web")
	if err := b.Start(ctx, "web"); err != nil || fake.count("start web") != before {
		t.Errorf("second Start: %v", err)
	}
	res, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"go", "env", "GOOS"}})
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(string(res.Stdout)) != runtime.GOOS {
		t.Errorf("Exec = %+v, %v", res, err)
	}
	if _, err := b.Exec(ctx, "web", ExecRequest{}); err == nil {
		t.Error("empty command should fail")
	}
	var out, errOut strings.Builder
	code, err := b.ExecStream(ctx, "web", ExecRequest{Command: []string{"go", "env", "GOOS"}}, &out, &errOut)
	if err != nil || code != 0 || strings.TrimSpace(out.String()) != runtime.GOOS {
		t.Errorf("ExecStream = %d %q, %v", code, out.String(), err)
	}

	// cp both ways through the agent.
	src := filepath.Join(t.TempDir(), "in.txt")
	if err := os.WriteFile(src, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	guest := filepath.Join(t.TempDir(), "guest.txt")
	if err := b.Copy(ctx, "web", CopyRequest{HostPath: src, GuestPath: guest, ToGuest: true}); err != nil {
		t.Fatal(err)
	}
	back := filepath.Join(t.TempDir(), "back.txt")
	if err := b.Copy(ctx, "web", CopyRequest{HostPath: back, GuestPath: guest}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(back); string(got) != "hello" {
		t.Errorf("round trip = %q", got)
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
	if err := b.Stop(ctx, "web"); err != nil {
		t.Errorf("second Stop: %v", err)
	}
	for name, err := range map[string]error{
		"exec": func() error { _, e := b.Exec(ctx, "web", ExecRequest{Command: []string{"x"}}); return e }(),
		"stream": func() error {
			_, e := b.ExecStream(ctx, "web", ExecRequest{Command: []string{"x"}}, nil, nil)
			return e
		}(),
		"copy":  b.Copy(ctx, "web", CopyRequest{}),
		"shot":  func() error { _, e := b.Screenshot(ctx, "web"); return e }(),
		"input": b.Input(ctx, "web", InputEvent{Kind: "key", Keys: "enter"}),
	} {
		if err == nil || !strings.Contains(err.Error(), "not running") {
			t.Errorf("%s on a stopped vm: %v", name, err)
		}
	}
	if err := b.Delete(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Status(ctx, "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("after Delete: %v", err)
	}
	if err := b.Delete(ctx, "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Delete: %v", err)
	}
}

// The error of a guest that never answers names the wait it was given, so a
// short deadline on the context shows the default without waiting it out.
func TestDesktopStartWaitsLongerForAWindowsGuest(t *testing.T) {
	t.Setenv(EnvBootTimeout, "")
	for name, tc := range map[string]struct {
		manifest, want string
	}{
		"windows": {winVMDKManifest, "not ready after 10m0s"},
		"linux":   {vmdkManifest, "not ready after 2m0s"},
	} {
		t.Run(name, func(t *testing.T) {
			b, _ := newTestDesktop(t, deadDial)
			spec := dtSpec(t, "web")
			spec.ImagePath = vmdkImage(t, tc.manifest)
			if _, err := b.Create(context.Background(), spec); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("override", func(t *testing.T) {
		t.Setenv(EnvBootTimeout, "300ms")
		b, _ := newTestDesktop(t, deadDial)
		spec := dtSpec(t, "web")
		spec.ImagePath = vmdkImage(t, winVMDKManifest)
		if _, err := b.Create(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		if err := b.Start(context.Background(), "web"); err == nil || !strings.Contains(err.Error(), "not ready after 300ms") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestDesktopStartProblems(t *testing.T) {
	ctx := context.Background()
	t.Run("missing from the hypervisor", func(t *testing.T) {
		b, fake := newTestDesktop(t, agentDial)
		if _, err := b.Create(ctx, dtSpec(t, "web")); err != nil {
			t.Fatal(err)
		}
		fake.mu.Lock()
		delete(fake.states, "web")
		fake.mu.Unlock()
		if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "missing from virtualbox") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("paused", func(t *testing.T) {
		b, fake := newTestDesktop(t, agentDial)
		if _, err := b.Create(ctx, dtSpec(t, "web")); err != nil {
			t.Fatal(err)
		}
		fake.set("web", desktop.StateOther)
		if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "paused") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("start fails", func(t *testing.T) {
		b, fake := newTestDesktop(t, agentDial)
		if _, err := b.Create(ctx, dtSpec(t, "web")); err != nil {
			t.Fatal(err)
		}
		fake.setFail("start", errors.New("boom"))
		if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("guest never answers", func(t *testing.T) {
		t.Setenv(EnvBootTimeout, "100ms")
		b, fake := newTestDesktop(t, deadDial)
		if _, err := b.Create(ctx, dtSpec(t, "web")); err != nil {
			t.Fatal(err)
		}
		err := b.Start(ctx, "web")
		if err == nil || !strings.Contains(err.Error(), "did not become ready") {
			t.Fatalf("err = %v", err)
		}
		if !GuestBooted(err) {
			t.Errorf("a guest that booted but never answered must be marked booted: %v", err)
		}
		if fake.count("poweroff web") != 1 {
			t.Errorf("the VM was not turned off: %v", fake.calls)
		}
	})
	t.Run("guest turns itself off", func(t *testing.T) {
		t.Setenv(EnvBootTimeout, "30s")
		b, fake := newTestDesktop(t, deadDial)
		if _, err := b.Create(ctx, dtSpec(t, "web")); err != nil {
			t.Fatal(err)
		}
		fake.onStart = func(id string) {
			go func() {
				time.Sleep(30 * time.Millisecond)
				fake.set(id, desktop.StateOff)
			}()
		}
		start := time.Now()
		if err := b.Start(ctx, "web"); err == nil || time.Since(start) > 10*time.Second {
			t.Errorf("err = %v after %v", err, time.Since(start))
		}
	})
}

func TestDesktopSetup(t *testing.T) {
	ctx := context.Background()
	b, _ := newTestDesktop(t, agentDial)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "f.txt"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "mnt")
	marker := filepath.Join(t.TempDir(), "marker")
	spec := dtSpec(t, "web")
	spec.Config.Mounts = []config.Mount{{Source: src, Target: target, Mode: config.MountCopy}}
	spec.Config.Provision = []config.Provision{{Name: "mark", Run: "echo ran > " + marker, Shell: config.ShellSh}}
	if runtime.GOOS == "windows" {
		t.Skip("provision runs a POSIX shell")
	}
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(target, "f.txt")); err != nil || string(got) != "data" {
		t.Errorf("copied file = %q, %v", got, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("provision did not run: %v", err)
	}
	rec, _, _ := b.load("web")
	if !rec.Copied || !rec.Provisioned {
		t.Errorf("first boot not recorded: %+v", rec)
	}
	// A second boot repeats neither.
	_ = os.Remove(marker)
	_ = b.Stop(ctx, "web")
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("provision ran twice")
	}
}

func TestDesktopSetupFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("provision runs a POSIX shell")
	}
	ctx := context.Background()
	t.Run("provision fails", func(t *testing.T) {
		b, fake := newTestDesktop(t, agentDial)
		spec := dtSpec(t, "web")
		spec.Config.Provision = []config.Provision{{Name: "bad", Run: "exit 3", Shell: config.ShellSh}}
		if _, err := b.Create(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "exit code 3") {
			t.Fatalf("err = %v", err)
		}
		if fake.count("poweroff web") != 1 {
			t.Error("a failed start must turn the VM off")
		}
	})
	t.Run("copy fails", func(t *testing.T) {
		b, _ := newTestDesktop(t, agentDial)
		spec := dtSpec(t, "web")
		src := t.TempDir()
		spec.Config.Mounts = []config.Mount{{Source: src, Target: filepath.Join(t.TempDir(), "m"), Mode: config.MountCopy}}
		if _, err := b.Create(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(src); err != nil {
			t.Fatal(err)
		}
		if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "copy ") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestDesktopStopGraceful(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestDesktop(t, agentDial)
	if _, err := b.Create(ctx, dtSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.StopGraceful(ctx, "web", time.Second); err != nil {
		t.Fatal(err)
	}
	if fake.count("shutdown web") != 1 || fake.state("web") != desktop.StateOff {
		t.Errorf("calls = %v", fake.calls)
	}
	// A guest that ignores the request is turned off when the grace ends.
	fake.noShutdown = true
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := b.StopGraceful(ctx, "web", 50*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if fake.state("web") != desktop.StateOff || time.Since(start) < 50*time.Millisecond {
		t.Errorf("state = %q after %v", fake.state("web"), time.Since(start))
	}
	// No shutdown service: the request fails and the VM is turned off at once.
	fake.noShutdown = false
	fake.setFail("shutdown", errors.New("no tools"))
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.StopGraceful(ctx, "web", time.Minute); err != nil || fake.state("web") != desktop.StateOff {
		t.Errorf("err = %v, state = %q", err, fake.state("web"))
	}
	if err := b.StopGraceful(ctx, "nope", time.Second); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm: %v", err)
	}
	// A cancelled context ends the wait.
	fake.setFail("shutdown", nil)
	fake.noShutdown = true
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := b.StopGraceful(cctx, "web", time.Minute); err == nil {
		t.Error("a cancelled context should end StopGraceful")
	}
}

func (f *fakeDesktop) state(id string) desktop.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.states[id]
}

func TestDesktopDeleteRunning(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestDesktop(t, agentDial)
	if _, err := b.Create(ctx, dtSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if fake.count("poweroff web") != 1 || fake.count("remove web") != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
	// Failures are reported and keep the files.
	if _, err := b.Create(ctx, dtSpec(t, "two")); err != nil {
		t.Fatal(err)
	}
	fake.setFail("remove", errors.New("busy"))
	if err := b.Delete(ctx, "two"); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(b.vmDir("two")); err != nil {
		t.Error("files were deleted though the VM is still registered")
	}
	fake.setFail("remove", nil)
	fake.set("two", desktop.StateRunning)
	fake.setFail("poweroff", errors.New("stuck"))
	if err := b.Delete(ctx, "two"); err == nil || !strings.Contains(err.Error(), "stuck") {
		t.Errorf("err = %v", err)
	}
	fake.setFail("poweroff", nil)
	fake.setFail("states", errors.New("down"))
	if err := b.Delete(ctx, "two"); err == nil {
		t.Error("a failing state query should fail Delete")
	}
}

func TestDesktopStatusAndList(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestDesktop(t, agentDial)
	if l, err := b.List(ctx); err != nil || len(l) != 0 {
		t.Fatalf("empty List = %v, %v", l, err)
	}
	if fake.count("states ") != 0 {
		t.Error("an empty List must not run the hypervisor tool")
	}
	for _, n := range []string{"b", "a"} {
		if _, err := b.Create(ctx, dtSpec(t, n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Start(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	// A stray file in the vms dir and a dir with no record are ignored.
	if err := os.WriteFile(filepath.Join(b.root(), "stray"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(b.root(), "norecord"), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := b.List(ctx)
	if err != nil || len(l) != 2 || l[0].VM.Name != "a" || l[0].State != StateRunning || l[1].State != StateCreated {
		t.Fatalf("List = %+v, %v", l, err)
	}
	// A VM that vanished without Stop reads as stopped, and sticks.
	fake.set("a", desktop.StateOff)
	if st, _ := b.Status(ctx, "a"); st.State != StateStopped {
		t.Errorf("Status = %+v", st)
	}
	fake.setFail("states", errors.New("down"))
	if _, err := b.Status(ctx, "a"); err == nil {
		t.Error("Status should fail with the hypervisor")
	}
	if _, err := b.List(ctx); err == nil {
		t.Error("List should fail with the hypervisor")
	}
	// A corrupt record fails List and Status.
	if err := os.WriteFile(filepath.Join(b.vmDir("b"), "vm.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.List(ctx); err == nil {
		t.Error("corrupt record should fail List")
	}
	if _, err := b.Status(ctx, "b"); err == nil {
		t.Error("corrupt record should fail Status")
	}
}

func TestDesktopScreenshotAndInput(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestDesktop(t, agentDial)
	if _, err := b.Create(ctx, dtSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if png, err := b.Screenshot(ctx, "web"); err != nil || string(png) != "PNG" {
		t.Errorf("Screenshot = %q, %v", png, err)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: "key", Keys: "ctrl+c"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: "type", Keys: "Hi"}); err != nil {
		t.Fatal(err)
	}
	if len(fake.keys) != 2 || fake.keys[0][0].Key != "c" || len(fake.keys[1]) != 2 {
		t.Errorf("keys = %+v", fake.keys)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: "click", X: 3, Y: 4, Button: "right"}); err != nil || fake.point != [3]int{3, 4, 2} {
		t.Errorf("click: %v %v", err, fake.point)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: "move", X: 5, Y: 6}); err != nil || fake.point != [3]int{5, 6, 0} {
		t.Errorf("move: %v %v", err, fake.point)
	}
	for name, ev := range map[string]InputEvent{
		"unknown kind": {Kind: "wave"},
		"bad button":   {Kind: "click", Button: "fourth"},
		"bad key":      {Kind: "key", Keys: "hyper+a"},
		"bad text":     {Kind: "type", Keys: "é"},
	} {
		if err := b.Input(ctx, "web", ev); err == nil {
			t.Errorf("%s should fail", name)
		}
	}
	// A hypervisor that cannot do it says so with the typed error.
	fake.unsupported = true
	if _, err := b.Screenshot(ctx, "web"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("Screenshot err = %v", err)
	}
	for _, ev := range []InputEvent{{Kind: "key", Keys: "enter"}, {Kind: "click", X: 1, Y: 1}} {
		if err := b.Input(ctx, "web", ev); !errors.Is(err, ErrNotSupported) {
			t.Errorf("Input %s err = %v", ev.Kind, err)
		}
	}
}

func TestDesktopSnapshotsAndClone(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestDesktop(t, agentDial)
	if _, err := b.Create(ctx, dtSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	rec, dir, _ := b.load("web")
	rec.Provisioned = true
	if err := b.save(dir, rec); err != nil {
		t.Fatal(err)
	}
	snap, err := b.Snapshot(ctx, "web", "base")
	if err != nil || snap.Name != "base" || snap.Created.IsZero() {
		t.Fatalf("Snapshot = %+v, %v", snap, err)
	}
	if _, err := b.Snapshot(ctx, "web", "base"); !errors.Is(err, ErrSnapshotExists) {
		t.Errorf("duplicate: %v", err)
	}
	if _, err := b.Snapshot(ctx, "web", "bad name"); err == nil {
		t.Error("a bad snapshot name should fail")
	}
	// Restore brings back the first-boot state of the snapshot.
	rec, dir, _ = b.load("web")
	rec.Provisioned = false
	_ = b.save(dir, rec)
	if err := b.Restore(ctx, "web", "base"); err != nil {
		t.Fatal(err)
	}
	if rec, _, _ = b.load("web"); !rec.Provisioned {
		t.Error("restore must set the first-boot state back")
	}
	if err := b.Restore(ctx, "web", "nope"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("restore unknown: %v", err)
	}
	if l, err := b.Snapshots(ctx, "web"); err != nil || len(l) != 1 || l[0].Name != "base" {
		t.Errorf("Snapshots = %+v, %v", l, err)
	}
	if _, err := b.Snapshots(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Snapshots of unknown: %v", err)
	}

	// Running VMs refuse.
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx, "web", "two"); !errors.Is(err, ErrRunning) {
		t.Errorf("snapshot running: %v", err)
	}
	if err := b.Restore(ctx, "web", "base"); !errors.Is(err, ErrRunning) {
		t.Errorf("restore running: %v", err)
	}
	if _, err := b.Clone(ctx, "web", "kid"); !errors.Is(err, ErrRunning) {
		t.Errorf("clone running: %v", err)
	}
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}

	for op, f := range map[string]func() error{
		"snapshot": func() error { _, e := b.Snapshot(ctx, "web", "x"); return e },
		"restore":  func() error { return b.Restore(ctx, "web", "base") },
		"delete":   func() error { return b.DeleteSnapshot(ctx, "web", "base") },
		"clone":    func() error { _, e := b.Clone(ctx, "web", "kid"); return e },
	} {
		key := map[string]string{"snapshot": "snapshot", "restore": "restore", "delete": "delsnapshot", "clone": "clone"}[op]
		fake.setFail(key, errors.New("boom"))
		if err := f(); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Errorf("%s: %v", op, err)
		}
		fake.setFail(key, nil)
	}

	// Ports a clone would inherit are named so the hypervisor can drop them.
	rec, dir, _ = b.load("web")
	rec.Ports = []config.Port{{Host: config.PortRange{Start: 8080, End: 8080}, Guest: config.PortRange{Start: 80, End: 80}}}
	_ = b.save(dir, rec)
	vm, err := b.Clone(ctx, "web", "kid")
	if err != nil || vm.ID != "kid" {
		t.Fatalf("Clone = %+v, %v", vm, err)
	}
	if len(fake.clones) != 1 || len(fake.clones[0].Inherited) != 1 || fake.clones[0].Agent != `\\.\pipe\backroom-virtualbox-kid` {
		t.Errorf("clone spec = %+v", fake.clones)
	}
	kid, _, _ := b.load("kid")
	if kid.ID != "kid" || kid.State != StateCreated || len(kid.Snapshots) != 0 || len(kid.Ports) != 0 || !kid.Provisioned {
		t.Errorf("kid = %+v", kid)
	}
	if _, err := b.Clone(ctx, "web", "kid"); !errors.Is(err, ErrExists) {
		t.Errorf("clone onto existing: %v", err)
	}
	if err := os.Mkdir(b.vmDir("ghost"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Clone(ctx, "web", "ghost"); !errors.Is(err, ErrExists) {
		t.Errorf("clone onto leftover dir: %v", err)
	}
	if _, err := b.Clone(ctx, "web", "Bad_Name"); err == nil {
		t.Error("bad clone name")
	}
	if _, err := b.Clone(ctx, "nope", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("clone of unknown: %v", err)
	}
	fake.setFail("states", errors.New("down"))
	if _, err := b.Clone(ctx, "web", "other"); err == nil {
		t.Error("clone with a failing hypervisor")
	}
	fake.setFail("states", nil)
	if err := b.DeleteSnapshot(ctx, "web", "base"); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteSnapshot(ctx, "web", "base"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("second delete: %v", err)
	}
	if err := b.DeleteSnapshot(ctx, "nope", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete on unknown vm: %v", err)
	}
	// A clone on a unix host checks the socket path length.
	b.pipes = false
	b.home = filepath.Join(t.TempDir(), strings.Repeat("d", 100))
	if _, err := b.Clone(ctx, "web", "far"); err == nil {
		t.Error("clone with a long path should fail")
	}
}

func TestDesktopRequireOffMissing(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestDesktop(t, agentDial)
	if _, err := b.Create(ctx, dtSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	delete(fake.states, "web")
	fake.mu.Unlock()
	if _, err := b.Snapshot(ctx, "web", "x"); err == nil || !strings.Contains(err.Error(), "missing from") {
		t.Errorf("err = %v", err)
	}
}

func TestDesktopDriversRegistered(t *testing.T) {
	d := desktopDrivers()
	for _, name := range []string{config.BackendVirtualBox, config.BackendVMware} {
		f, ok := d[name]
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		t.Setenv("BACKROOM_HOME", t.TempDir())
		be, err := f()
		if err != nil || be.Name() != name {
			t.Errorf("%s: %v, %v", name, be, err)
		}
		// Listing with no VMs never needs the tool, so a host without it lists.
		if l, err := be.List(context.Background()); err != nil || len(l) != 0 {
			t.Errorf("%s List = %v, %v", name, l, err)
		}
	}
	if _, err := Routed(); err != nil {
		t.Fatal(err)
	}
	r, _ := Routed()
	rt := r.(*Router)
	for _, name := range []string{config.BackendVirtualBox, config.BackendVMware} {
		if _, ok := rt.factories[name]; !ok {
			t.Errorf("router lacks %s", name)
		}
	}
}
