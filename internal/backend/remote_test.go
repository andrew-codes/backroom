package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/input"
	"github.com/andrew-codes/backroom/internal/remote"
)

// fakeRemoteHost is an in-memory hypervisor behind remote.Host.
type fakeRemoteHost struct {
	mu     sync.Mutex
	kind   string
	guests map[string]*remote.Guest
	// dups are extra guests that share a name with another one, as two creates
	// that raced leave on Proxmox. By-name calls refuse them like the real host.
	dups    []*remote.Guest
	snaps   map[string][]remote.Snapshot
	created []remote.CreateSpec
	calls   []string
	fail    map[string]error
	// onStart simulates the guest booting; nil leaves the agent reachable.
	agentUp   bool
	dialCount int
	inputs    []remote.InputEvent
	shot      []byte
	noScreen  bool
	// kernelErr is what KernelBoot answers; nil means the host boots a kernel.
	kernelErr error
}

func newFakeRemoteHost() *fakeRemoteHost {
	return &fakeRemoteHost{kind: remote.KindProxmox, guests: map[string]*remote.Guest{}, snaps: map[string][]remote.Snapshot{},
		fail: map[string]error{}, agentUp: true, shot: []byte("\x89PNG"),
		kernelErr: fmt.Errorf("fake cannot boot a bare kernel and initramfs: %w", remote.ErrUnsupported)}
}

func (f *fakeRemoteHost) KernelBoot() error { return f.kernelErr }

func (f *fakeRemoteHost) do(op, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, op+" "+name)
	return f.fail[op]
}

func (f *fakeRemoteHost) count(call string) int {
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

func (f *fakeRemoteHost) Kind() string                { return f.kind }
func (f *fakeRemoteHost) Check(context.Context) error { return f.do("check", "") }

func (f *fakeRemoteHost) Create(_ context.Context, s remote.CreateSpec) error {
	if err := f.do("create", s.Name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, s)
	f.guests[s.Name] = &remote.Guest{Name: s.Name, State: remote.StateStopped, Labels: s.Labels}
	return nil
}

func (f *fakeRemoteHost) setState(name string, st remote.State) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.guests[name]; ok {
		g.State = st
	}
}

func (f *fakeRemoteHost) Start(_ context.Context, name string) error {
	if err := f.do("start", name); err != nil {
		return err
	}
	f.setState(name, remote.StateRunning)
	return nil
}

func (f *fakeRemoteHost) Stop(_ context.Context, name string) error {
	if err := f.do("stop", name); err != nil {
		return err
	}
	f.setState(name, remote.StateStopped)
	return nil
}

func (f *fakeRemoteHost) Shutdown(_ context.Context, name string, _ time.Duration) error {
	if err := f.do("shutdown", name); err != nil {
		return err
	}
	f.setState(name, remote.StateStopped)
	return nil
}

func (f *fakeRemoteHost) Delete(_ context.Context, name string) error {
	if err := f.do("delete", name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.guests[name]; !ok {
		return remote.ErrNotFound
	}
	delete(f.guests, name)
	return nil
}

// DeleteGuest removes the guest with g.ID, whatever else shares its name.
func (f *fakeRemoteHost) DeleteGuest(_ context.Context, g remote.Guest) error {
	if err := f.do("delete", g.Name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, d := range f.dups {
		if d.ID == g.ID {
			f.dups = append(f.dups[:i], f.dups[i+1:]...)
			return nil
		}
	}
	if m, ok := f.guests[g.Name]; ok && m.ID == g.ID {
		delete(f.guests, g.Name)
		return nil
	}
	return remote.ErrNotFound
}

func (f *fakeRemoteHost) Get(_ context.Context, name string) (remote.Guest, error) {
	if err := f.do("get", name); err != nil {
		return remote.Guest{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	g, ok := f.guests[name]
	if !ok {
		return remote.Guest{}, remote.ErrNotFound
	}
	for _, d := range f.dups {
		if d.Name == name {
			return remote.Guest{}, fmt.Errorf("2 guests are named %q on this host; refusing to pick one", name)
		}
	}
	return *g, nil
}

func (f *fakeRemoteHost) List(context.Context) ([]remote.Guest, error) {
	if err := f.do("list", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []remote.Guest
	for _, g := range f.guests {
		out = append(out, *g)
	}
	for _, g := range f.dups {
		out = append(out, *g)
	}
	return out, nil
}

func (f *fakeRemoteHost) Snapshot(_ context.Context, name, snap string) error {
	if err := f.do("snapshot", name+" "+snap); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.snaps[name] {
		if s.Name == snap {
			return remote.ErrSnapshotExists
		}
	}
	f.snaps[name] = append(f.snaps[name], remote.Snapshot{Name: snap, Created: time.Unix(int64(100+len(f.snaps[name])), 0)})
	return nil
}

func (f *fakeRemoteHost) Snapshots(_ context.Context, name string) ([]remote.Snapshot, error) {
	if err := f.do("snapshots", name); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]remote.Snapshot(nil), f.snaps[name]...), nil
}

func (f *fakeRemoteHost) Restore(_ context.Context, name, snap string) error {
	if err := f.do("restore", name+" "+snap); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.snaps[name] {
		if s.Name == snap {
			return nil
		}
	}
	return remote.ErrSnapshotNotFound
}

func (f *fakeRemoteHost) DeleteSnapshot(_ context.Context, name, snap string) error {
	if err := f.do("delsnap", name+" "+snap); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, s := range f.snaps[name] {
		if s.Name == snap {
			f.snaps[name] = append(f.snaps[name][:i], f.snaps[name][i+1:]...)
			return nil
		}
	}
	return remote.ErrSnapshotNotFound
}

func (f *fakeRemoteHost) Clone(_ context.Context, name, newName string, labels remote.Labels) error {
	if err := f.do("clone", name+" "+newName); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.guests[newName] = &remote.Guest{Name: newName, State: remote.StateStopped, Labels: labels}
	return nil
}

func (f *fakeRemoteHost) DialAgent(ctx context.Context, name string) (io.ReadWriteCloser, error) {
	f.mu.Lock()
	f.dialCount++
	up := f.agentUp
	f.mu.Unlock()
	if !up {
		return nil, errors.New("serial console not reachable")
	}
	return agentDial(ctx, name)
}

func (f *fakeRemoteHost) Diagnose(_ context.Context, name string) string {
	return "fake hypervisor says: " + name + " has serial0: socket"
}

func (f *fakeRemoteHost) Screenshot(context.Context, string) ([]byte, error) {
	if f.noScreen {
		return nil, fmt.Errorf("screenshot: %w", remote.ErrUnsupported)
	}
	return f.shot, f.do("screenshot", "")
}

func (f *fakeRemoteHost) Input(_ context.Context, _ string, ev remote.InputEvent) error {
	f.mu.Lock()
	f.inputs = append(f.inputs, ev)
	f.mu.Unlock()
	return f.do("input", ev.Kind)
}

// qcowImage writes a bundle with a qcow2 base disk.
func qcowImage(t *testing.T, manifest string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"base.qcow2", "vmlinuz"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const qcowManifest = `{"schema":1,"arch":"amd64","disk":"base.qcow2","disk_format":"qcow2"}`

func rSpec(t *testing.T, name string) CreateSpec {
	t.Helper()
	return CreateSpec{
		ImagePath: qcowImage(t, qcowManifest),
		Config: config.Config{
			Name:      name,
			Resources: config.Resources{CPUs: 2, Memory: 512 * config.MiB, Disk: 4 * config.GiB},
		},
	}
}

// newTestRemoteBackend is newRemote over a bundle whose base disk is a few
// bytes of text, not a qcow2 file: the size it reads is the file's size.
func newTestRemoteBackend(home string, host remote.Host, owner string, ttl time.Duration) *remoteBackend {
	b := newRemote(home, host, owner, ttl)
	b.diskSize = func(_ context.Context, path, _ string) (uint64, error) {
		fi, err := os.Stat(path)
		if err != nil {
			return 0, err
		}
		return uint64(fi.Size()), nil
	}
	return b
}

func newTestRemote(t *testing.T) (*remoteBackend, *fakeRemoteHost) {
	t.Helper()
	fake := newFakeRemoteHost()
	b := newTestRemoteBackend(t.TempDir(), fake, "ann", time.Hour)
	b.now = func() time.Time { return time.Unix(1_700_000_000, 0) }
	return b, fake
}

func TestRemoteCreateLabelsAndUploadsOnce(t *testing.T) {
	b, fake := newTestRemote(t)
	ctx := context.Background()
	spec := rSpec(t, "web")
	vm, err := b.Create(ctx, spec)
	if err != nil || vm.ID != "web" || b.Name() != "proxmox" {
		t.Fatalf("Create = %+v, %v (name %q)", vm, err, b.Name())
	}
	got := fake.created[0]
	if got.CPUs != 2 || got.MemoryMiB != 512 || got.DiskBytes != uint64(4*config.GiB) || !got.Network || got.DiskFormat != "qcow2" {
		t.Errorf("host spec = %+v", got)
	}
	if got.Labels.Owner != "ann" || got.Labels.Expires.Sub(got.Labels.Created) != time.Hour {
		t.Errorf("labels = %+v", got.Labels)
	}
	if len(got.DiskSHA256) != 64 {
		t.Errorf("digest = %q", got.DiskSHA256)
	}
	// The digest is cached, so a second create from the same image does not
	// read the disk again: remove the disk and it still works.
	if err := os.Remove(filepath.Join(spec.ImagePath, "base.qcow2")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.hashDisk(filepath.Join(spec.ImagePath, "base.qcow2")); err == nil {
		t.Error("hash of a missing disk should fail")
	}
	st, err := b.Status(ctx, "web")
	if err != nil || st.State != StateStopped {
		t.Errorf("Status = %+v, %v", st, err)
	}
	if _, err := b.Create(ctx, rSpec(t, "web")); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate create err = %v", err)
	}
}

func TestRemoteKernelOnlyBoot(t *testing.T) {
	ctx := context.Background()
	dir := qcowImage(t, `{"schema":1,"arch":"amd64","kernel":"vmlinuz","initrd":"initrd.img","cmdline":"console=tty0 rdinit=/init"}`)
	if err := os.WriteFile(filepath.Join(dir, "initrd.img"), []byte("initrd"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := rSpec(t, "kern")
	spec.ImagePath = dir

	t.Run("a host that can boot a kernel gets both files and the command line", func(t *testing.T) {
		b, fake := newTestRemote(t)
		fake.kernelErr = nil
		if _, err := b.Create(ctx, spec); err != nil {
			t.Fatal(err)
		}
		got := fake.created[0]
		if got.Kernel != filepath.Join(dir, "vmlinuz") || got.Initrd != filepath.Join(dir, "initrd.img") || got.Cmdline != "console=tty0 rdinit=/init" {
			t.Errorf("boot = %q %q %q", got.Kernel, got.Initrd, got.Cmdline)
		}
		if len(got.KernelSHA256) != 64 || len(got.InitrdSHA256) != 64 || got.KernelSHA256 == got.InitrdSHA256 {
			t.Errorf("digests = %q %q", got.KernelSHA256, got.InitrdSHA256)
		}
		if got.Disk != "" || got.DiskFormat != "" || got.DiskSHA256 != "" {
			t.Errorf("a kernel-only bundle has no disk: %+v", got)
		}
	})
	t.Run("a console on the agent's port is refused", func(t *testing.T) {
		b, fake := newTestRemote(t)
		fake.kernelErr = nil
		s := rSpec(t, "con")
		s.ImagePath = qcowImage(t, `{"schema":1,"arch":"amd64","kernel":"vmlinuz","cmdline":"console=ttyS0"}`)
		if _, err := b.Create(ctx, s); err == nil || !strings.Contains(err.Error(), "console=tty0") {
			t.Fatalf("err = %v", err)
		}
		if len(fake.created) != 0 {
			t.Error("host called")
		}
	})
	t.Run("a kernel without an initramfs boots too", func(t *testing.T) {
		b, fake := newTestRemote(t)
		fake.kernelErr = nil
		s := rSpec(t, "bare")
		s.ImagePath = qcowImage(t, `{"schema":1,"arch":"amd64","kernel":"vmlinuz"}`)
		if _, err := b.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
		if got := fake.created[0]; got.Kernel == "" || got.Initrd != "" || got.InitrdSHA256 != "" {
			t.Errorf("spec = %+v", got)
		}
	})
	t.Run("a host that cannot says why, as not supported", func(t *testing.T) {
		b, fake := newTestRemote(t)
		_, err := b.Create(ctx, spec)
		if !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "bare kernel") {
			t.Fatalf("err = %v", err)
		}
		if len(fake.created) != 0 {
			t.Error("a refused create must not touch the hypervisor")
		}
	})
	t.Run("a host without the capability cannot", func(t *testing.T) {
		b, _ := newTestRemote(t)
		b.host = struct{ remote.Host }{b.host}
		_, err := b.Create(ctx, spec)
		if !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "bare kernel") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("an unreadable kernel fails before the host is called", func(t *testing.T) {
		b, fake := newTestRemote(t)
		fake.kernelErr = nil
		b.hashDisk = func(string) (string, error) { return "", errors.New("read failed") }
		if _, err := b.Create(ctx, spec); err == nil || !strings.Contains(err.Error(), "kernel") {
			t.Fatalf("err = %v", err)
		}
		n := 0
		b.hashDisk = func(string) (string, error) {
			n++
			if n == 2 {
				return "", errors.New("read failed")
			}
			return strings.Repeat("a", 64), nil
		}
		if _, err := b.Create(ctx, spec); err == nil || !strings.Contains(err.Error(), "initrd") {
			t.Fatalf("err = %v", err)
		}
		if len(fake.created) != 0 {
			t.Error("host called")
		}
	})
}

func TestRemoteCachedDigest(t *testing.T) {
	b, _ := newTestRemote(t)
	disk := filepath.Join(t.TempDir(), "d.qcow2")
	if err := os.WriteFile(disk, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := b.cachedDiskSHA256(disk)
	if err != nil {
		t.Fatal(err)
	}
	// Same size and mtime: the cached value is returned without reading.
	info, _ := os.Stat(disk)
	if err := os.WriteFile(disk, []byte("HELLO"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(disk, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	second, err := b.cachedDiskSHA256(disk)
	if err != nil || second != first {
		t.Errorf("cached digest = %q, %v; want %q", second, err, first)
	}
	if _, err := b.cachedDiskSHA256(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing disk should fail")
	}
}

func TestRemoteCreateRejects(t *testing.T) {
	ctx := context.Background()
	mut := func(f func(*CreateSpec)) CreateSpec { s := rSpec(t, "vm"); f(&s); return s }
	cases := map[string]struct {
		spec    CreateSpec
		want    string
		support bool
	}{
		"bad name": {mut(func(s *CreateSpec) { s.Config.Name = "Bad_Name" }), "invalid vm name", false},
		"no image": {mut(func(s *CreateSpec) { s.ImagePath = "" }), "no image path", false},
		"no mfst":  {mut(func(s *CreateSpec) { s.ImagePath = t.TempDir() }), "manifest", false},
		"kernel only": {mut(func(s *CreateSpec) {
			s.ImagePath = qcowImage(t, `{"schema":1,"arch":"amd64","kernel":"vmlinuz"}`)
		}), "bare kernel", true},

		"vhdx": {mut(func(s *CreateSpec) {
			s.ImagePath = qcowImage(t, `{"schema":1,"arch":"amd64","disk":"base.qcow2","disk_format":"vhdx"}`)
		}), "qcow2 or raw", false},
		"arm64": {mut(func(s *CreateSpec) {
			s.ImagePath = qcowImage(t, `{"schema":1,"arch":"arm64","disk":"base.qcow2","disk_format":"qcow2"}`)
		}), "amd64 guests only", false},
		"share mount": {mut(func(s *CreateSpec) {
			s.Config.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/src", Mode: config.MountShare}}
		}), "mode: copy", true},
		"bad shell": {mut(func(s *CreateSpec) {
			s.Config.Provision = []config.Provision{{Name: "x", Run: "y", Shell: "cmd"}}
		}), "shell", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			b, fake := newTestRemote(t)
			_, err := b.Create(ctx, tc.spec)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if tc.support && !errors.Is(err, ErrNotSupported) {
				t.Errorf("err = %v, want ErrNotSupported", err)
			}
			if len(fake.created) != 0 {
				t.Error("a rejected create must not touch the hypervisor")
			}
		})
	}
}

func TestRemoteCreateHostErrors(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestRemote(t)
	fake.fail["get"] = errors.New("api down")
	if _, err := b.Create(ctx, rSpec(t, "a")); err == nil || !strings.Contains(err.Error(), "api down") {
		t.Errorf("get error = %v", err)
	}
	delete(fake.fail, "get")
	fake.fail["create"] = remote.ErrExists
	if _, err := b.Create(ctx, rSpec(t, "a")); !errors.Is(err, ErrExists) {
		t.Errorf("create exists = %v", err)
	}
	fake.fail["create"] = errors.New("quota")
	if _, err := b.Create(ctx, rSpec(t, "a")); err == nil || !strings.Contains(err.Error(), "quota") {
		t.Errorf("create error = %v", err)
	}
	delete(fake.fail, "create")
	spec := rSpec(t, "a")
	b.hashDisk = func(string) (string, error) { return "", errors.New("read error") }
	if _, err := b.Create(ctx, spec); err == nil || !strings.Contains(err.Error(), "read error") {
		t.Errorf("hash error = %v", err)
	}
	// An existing guest of another owner is still a collision.
	fake.guests["taken"] = &remote.Guest{Name: "taken", Labels: remote.Labels{Owner: "bob"}}
	b.hashDisk = fileSHA256
	if _, err := b.Create(ctx, rSpec(t, "taken")); !errors.Is(err, ErrExists) || !strings.Contains(err.Error(), "bob") {
		t.Errorf("collision = %v", err)
	}
	// A record that cannot be saved takes the guest down again.
	b2, fake2 := newTestRemote(t)
	if err := os.MkdirAll(filepath.Join(b2.home, "remote"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b2.home, "remote", "proxmox"), []byte("file in the way"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b2.Create(ctx, rSpec(t, "z")); err == nil {
		t.Error("an unwritable record should fail create")
	}
	if len(fake2.guests) != 0 {
		t.Error("the guest must be deleted when its record cannot be saved")
	}
}

func TestRemoteLifecycleExecCopy(t *testing.T) {
	b, fake := newTestRemote(t)
	ctx := context.Background()
	if _, err := b.Create(ctx, rSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"true"}}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("exec on a stopped guest = %v", err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := b.Start(ctx, "web"); err != nil || fake.count("start web") != 1 {
		t.Errorf("second Start = %v, starts = %d", err, fake.count("start web"))
	}
	res, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"echo", "hi"}})
	if err != nil || res.ExitCode != 0 || !bytes.Contains(res.Stdout, []byte("hi")) {
		t.Fatalf("Exec = %+v, %v", res, err)
	}
	var out, errb bytes.Buffer
	code, err := b.ExecStream(ctx, "web", ExecRequest{Command: []string{"sh", "-c", "echo out; echo err >&2; exit 3"}, Stdin: strings.NewReader("")}, &out, &errb)
	if err != nil || code != 3 || !strings.Contains(out.String(), "out") || !strings.Contains(errb.String(), "err") {
		t.Errorf("ExecStream = %d, %v, %q, %q", code, err, out.String(), errb.String())
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "in.txt")
	if err := os.WriteFile(src, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	guestPath := filepath.Join(dir, "guest.txt")
	if err := b.Copy(ctx, "web", CopyRequest{HostPath: src, GuestPath: guestPath, ToGuest: true}); err != nil {
		t.Fatalf("Copy to guest: %v", err)
	}
	back := filepath.Join(dir, "back.txt")
	if err := b.Copy(ctx, "web", CopyRequest{HostPath: back, GuestPath: guestPath}); err != nil {
		t.Fatalf("Copy from guest: %v", err)
	}
	if data, _ := os.ReadFile(back); string(data) != "payload" {
		t.Errorf("round trip = %q", data)
	}
	st, err := b.Status(ctx, "web")
	if err != nil || st.State != StateRunning {
		t.Errorf("Status = %+v, %v", st, err)
	}
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.StopGraceful(ctx, "web", time.Second); err != nil || fake.count("shutdown web") != 1 {
		t.Errorf("StopGraceful = %v", err)
	}
	if err := b.Delete(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b.dir("web")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("record not removed: %v", err)
	}
	if _, err := b.Status(ctx, "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Status after delete = %v", err)
	}
}

func TestRemoteStartFailures(t *testing.T) {
	ctx := context.Background()
	t.Setenv(EnvBootTimeout, "300ms")
	b, fake := newTestRemote(t)
	if _, err := b.Create(ctx, rSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	fake.fail["start"] = errors.New("no capacity")
	err := b.Start(ctx, "web")
	if err == nil || !strings.Contains(err.Error(), "no capacity") {
		t.Errorf("start error = %v", err)
	}
	if GuestBooted(err) {
		t.Errorf("a refused start must not be marked booted: %v", err)
	}
	delete(fake.fail, "start")
	fake.agentUp = false
	err = b.Start(ctx, "web")
	if err == nil || !strings.Contains(err.Error(), "did not become ready") || !strings.Contains(err.Error(), "docs/backends/proxmox.md") {
		t.Errorf("agent never answers = %v", err)
	}
	if !GuestBooted(err) {
		t.Errorf("a guest that booted but never answered must be marked booted: %v", err)
	}
	if st, _ := b.Status(ctx, "web"); st.State != StateStopped {
		t.Errorf("a guest that never became ready must be stopped, got %s", st.State)
	}
	for _, op := range []string{"Start", "Stop", "StopGraceful", "Delete", "Status"} {
		var err error
		switch op {
		case "Start":
			err = b.Start(ctx, "ghost")
		case "Stop":
			err = b.Stop(ctx, "ghost")
		case "StopGraceful":
			err = b.StopGraceful(ctx, "ghost", time.Second)
		case "Delete":
			err = b.Delete(ctx, "ghost")
		case "Status":
			_, err = b.Status(ctx, "ghost")
		}
		if op == "Delete" {
			if err != nil {
				t.Errorf("Delete on a missing guest = %v", err)
			}
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s on a missing guest = %v", op, err)
		}
	}
	if _, err := b.Status(ctx, "Bad_Name"); !errors.Is(err, ErrNotFound) {
		t.Errorf("invalid id = %v", err)
	}
	fake.fail["stop"] = errors.New("busy")
	if err := b.Stop(ctx, "web"); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("stop error = %v", err)
	}
	delete(fake.fail, "stop")
	fake.fail["shutdown"] = errors.New("busy")
	if err := b.StopGraceful(ctx, "web", time.Second); err == nil {
		t.Error("shutdown error should surface")
	}
	delete(fake.fail, "shutdown")
	fake.fail["delete"] = errors.New("locked")
	if err := b.Delete(ctx, "web"); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Errorf("delete error = %v", err)
	}
	delete(fake.fail, "delete")
}

func TestRemoteDeleteAlreadyGone(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestRemote(t)
	if _, err := b.Create(ctx, rSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	// The guest disappears between the lookup and the delete.
	fake.fail["delete"] = remote.ErrNotFound
	if err := b.Delete(ctx, "web"); err != nil {
		t.Errorf("Delete of a vanished guest = %v", err)
	}
	if _, err := os.Stat(b.dir("web")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the record must be removed anyway")
	}
}

func TestRemotePauseAndResumeNotSupported(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestRemote(t)
	if _, err := b.Create(ctx, rSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Pause(ctx, "web"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("Pause = %v", err)
	}
	if err := b.Resume(ctx, "web"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("Resume = %v", err)
	}
	// Another owner's guest stays invisible.
	fake.guests["theirs"] = &remote.Guest{Name: "theirs", State: remote.StateRunning, Labels: remote.Labels{Owner: "bob"}}
	if err := b.Pause(ctx, "theirs"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Pause of another owner's guest = %v", err)
	}
}

func TestRemoteOwnerIsolation(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestRemote(t)
	fake.guests["theirs"] = &remote.Guest{Name: "theirs", State: remote.StateRunning, Labels: remote.Labels{Owner: "bob"}}
	fake.guests["mine"] = &remote.Guest{Name: "mine", State: remote.StateStopped, Labels: remote.Labels{Owner: "ann"}}
	if _, err := b.Status(ctx, "theirs"); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "bob") {
		t.Errorf("another owner's guest = %v", err)
	}
	if _, err := b.Exec(ctx, "theirs", ExecRequest{Command: []string{"id"}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("exec in another owner's guest = %v", err)
	}
	list, err := b.List(ctx)
	if err != nil || len(list) != 1 || list[0].VM.Name != "mine" {
		t.Errorf("List = %+v, %v", list, err)
	}
	fake.fail["list"] = errors.New("api down")
	if _, err := b.List(ctx); err == nil {
		t.Error("list error should surface")
	}
}

func TestRemoteSnapshotsAndClone(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestRemote(t)
	if _, err := b.Create(ctx, rSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	s1, err := b.Snapshot(ctx, "web", "one")
	if err != nil || s1.Name != "one" || s1.Created.IsZero() {
		t.Fatalf("Snapshot = %+v, %v", s1, err)
	}
	if _, err := b.Snapshot(ctx, "web", "one"); !errors.Is(err, ErrSnapshotExists) {
		t.Errorf("duplicate snapshot = %v", err)
	}
	if _, err := b.Snapshot(ctx, "web", "two"); err != nil {
		t.Fatal(err)
	}
	snaps, err := b.Snapshots(ctx, "web")
	if err != nil || len(snaps) != 2 || snaps[0].Name != "one" {
		t.Errorf("Snapshots = %+v, %v", snaps, err)
	}
	if err := b.Restore(ctx, "web", "one"); err != nil {
		t.Error(err)
	}
	if err := b.Restore(ctx, "web", "nope"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("restore missing = %v", err)
	}
	if err := b.DeleteSnapshot(ctx, "web", "two"); err != nil {
		t.Error(err)
	}
	if err := b.DeleteSnapshot(ctx, "web", "two"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("delete missing snapshot = %v", err)
	}
	child, err := b.Clone(ctx, "web", "web2")
	if err != nil || child.ID != "web2" {
		t.Fatalf("Clone = %+v, %v", child, err)
	}
	if _, err := os.Stat(filepath.Join(b.dir("web2"), "vm.json")); err != nil {
		t.Errorf("clone record: %v", err)
	}
	if _, err := b.Clone(ctx, "web", "web2"); !errors.Is(err, ErrExists) {
		t.Errorf("clone onto an existing guest = %v", err)
	}
	if _, err := b.Clone(ctx, "web", "Bad_Name"); err == nil {
		t.Error("bad clone name should fail")
	}
	fake.fail["get"] = errors.New("api down")
	if _, err := b.Snapshots(ctx, "web"); err == nil {
		t.Error("lookup error should surface")
	}
	delete(fake.fail, "get")
	fake.fail["snapshots"] = errors.New("boom")
	if _, err := b.Snapshots(ctx, "web"); err == nil {
		t.Error("snapshots error should surface")
	}
	if _, err := b.Snapshot(ctx, "web", "three"); err == nil {
		t.Error("snapshot-list error should surface")
	}
	delete(fake.fail, "snapshots")
	fake.fail["clone"] = errors.New("storage full")
	if _, err := b.Clone(ctx, "web", "web3"); err == nil || !strings.Contains(err.Error(), "storage full") {
		t.Errorf("clone error = %v", err)
	}
	delete(fake.fail, "clone")
	fake.fail["delsnap"] = errors.New("busy")
	if err := b.DeleteSnapshot(ctx, "web", "one"); err == nil {
		t.Error("delete snapshot error should surface")
	}

	// Running guests refuse disk operations.
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx, "web", "x"); !errors.Is(err, ErrRunning) {
		t.Errorf("snapshot while running = %v", err)
	}
	if err := b.Restore(ctx, "web", "one"); !errors.Is(err, ErrRunning) {
		t.Errorf("restore while running = %v", err)
	}
	if _, err := b.Clone(ctx, "web", "web4"); !errors.Is(err, ErrRunning) {
		t.Errorf("clone while running = %v", err)
	}
}

func TestRemoteScreenshotAndInput(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestRemote(t)
	if _, err := b.Create(ctx, rSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Screenshot(ctx, "web"); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("screenshot of a stopped guest = %v", err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	png, err := b.Screenshot(ctx, "web")
	if err != nil || !bytes.HasPrefix(png, []byte("\x89PNG")) {
		t.Errorf("Screenshot = %q, %v", png, err)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: input.KindClick, X: 1, Y: 2}); err != nil {
		t.Fatal(err)
	}
	if fake.inputs[0].Button != input.ButtonLeft || fake.inputs[0].X != 1 {
		t.Errorf("input = %+v", fake.inputs)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: "bogus"}); err == nil {
		t.Error("an unknown kind should fail")
	}
	fake.fail["input"] = errors.New("monitor down")
	if err := b.Input(ctx, "web", InputEvent{Kind: input.KindKey, Keys: "enter"}); err == nil {
		t.Error("input error should surface")
	}
	fake.noScreen = true
	if _, err := b.Screenshot(ctx, "web"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("unsupported screenshot = %v", err)
	}
	delete(fake.fail, "input")
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: input.KindMove}); err == nil {
		t.Error("input to a stopped guest should fail")
	}
}

func TestRemoteSetupCopyAndProvisionOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake guest runs on the host and the guest is Linux, so the mount targets must be POSIX paths")
	}
	ctx := context.Background()
	b, fake := newTestRemote(t)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "f.txt"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "work")
	spec := rSpec(t, "web")
	spec.Config.Mounts = []config.Mount{{Source: src, Target: target, Mode: config.MountCopy}}
	spec.Config.Provision = []config.Provision{{Name: "mark", Run: "echo ran >> " + filepath.Join(filepath.Dir(target), "marker")}}
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "f.txt")); err != nil || string(data) != "data" {
		t.Errorf("copy mount = %q, %v", data, err)
	}
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	marker, _ := os.ReadFile(filepath.Join(filepath.Dir(target), "marker"))
	if strings.Count(string(marker), "ran") != 1 {
		t.Errorf("provision ran %d times, want once", strings.Count(string(marker), "ran"))
	}
	if fake.count("start web") != 2 {
		t.Errorf("starts = %d", fake.count("start web"))
	}

	// A failing provision step stops the guest and fails Start.
	bad := rSpec(t, "bad")
	bad.Config.Provision = []config.Provision{{Name: "boom", Run: "exit 7"}}
	if _, err := b.Create(ctx, bad); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "bad"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("failing provision = %v", err)
	}
	if st, _ := b.Status(ctx, "bad"); st.State != StateStopped {
		t.Errorf("state after a failed provision = %s", st.State)
	}
	// A failing copy mount fails Start.
	missing := rSpec(t, "nocopy")
	gone := t.TempDir()
	missing.Config.Mounts = []config.Mount{{Source: gone, Target: filepath.Join(t.TempDir(), "w"), Mode: config.MountCopy}}
	if _, err := b.Create(ctx, missing); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "nocopy"); err == nil || !strings.Contains(err.Error(), "copy") {
		t.Errorf("failing copy = %v", err)
	}
}

func TestRemoteExecDefaultsFromRecord(t *testing.T) {
	ctx := context.Background()
	b, _ := newTestRemote(t)
	spec := rSpec(t, "web")
	spec.Config.Env = map[string]string{"GREETING": "hello"}
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	res, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"sh", "-c", "echo $GREETING"}})
	if err != nil || !strings.Contains(string(res.Stdout), "hello") {
		t.Errorf("exec defaults = %q, %v", res.Stdout, err)
	}
	// A guest another machine created has no record: exec still works.
	if err := os.RemoveAll(b.dir("web")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"true"}}); err != nil {
		t.Errorf("exec without a record = %v", err)
	}
	// A corrupt record is an error, not silently ignored.
	if err := os.MkdirAll(b.dir("web"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.dir("web"), "vm.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"true"}}); err == nil {
		t.Error("a corrupt record should fail exec")
	}
	if _, err := b.ExecStream(ctx, "web", ExecRequest{Command: []string{"true"}}, io.Discard, io.Discard); err == nil {
		t.Error("a corrupt record should fail exec-stream")
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Log("running guest start is a no-op:", err)
	}
	if b.OwnsImages(config.Config{}) {
		t.Error("remote drivers use the shared bundle store")
	}
}

func TestRemoteReap(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestRemote(t)
	now := b.now()
	add := func(name, owner string, exp time.Time) {
		fake.guests[name] = &remote.Guest{Name: name, Labels: remote.Labels{Owner: owner, Created: now.Add(-3 * time.Hour), Expires: exp}}
	}
	add("old-ann", "ann", now.Add(-time.Hour))
	add("old-bob", "bob", now.Add(-time.Minute))
	add("live-bob", "bob", now.Add(time.Hour))
	add("forever", "bob", time.Time{})
	if err := b.save(&remoteRecord{ID: "old-ann"}); err != nil {
		t.Fatal(err)
	}

	got, err := b.Reap(ctx, ReapOptions{DryRun: true})
	if err != nil || len(got) != 2 || got[0].Name != "old-ann" || got[0].Deleted || !got[0].Expired || got[0].Driver != "proxmox" {
		t.Fatalf("dry run = %+v, %v", got, err)
	}
	if len(fake.guests) != 4 {
		t.Fatal("a dry run must delete nothing")
	}
	got, err = b.Reap(ctx, ReapOptions{})
	if err != nil || len(got) != 2 || !got[0].Deleted || !got[1].Deleted {
		t.Fatalf("reap = %+v, %v", got, err)
	}
	if _, ok := fake.guests["old-ann"]; ok || len(fake.guests) != 2 {
		t.Errorf("guests left = %v", fake.guests)
	}
	if _, err := os.Stat(b.dir("old-ann")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the local record of a reaped guest must go")
	}
	got, err = b.Reap(ctx, ReapOptions{All: true, Owner: "bob"})
	if err != nil || len(got) != 2 {
		t.Fatalf("reap --all --owner = %+v, %v", got, err)
	}
	fake.guests["stuck"] = &remote.Guest{Name: "stuck", Labels: remote.Labels{Owner: "ann", Expires: now.Add(-time.Hour)}}
	fake.fail["delete"] = errors.New("locked")
	got, err = b.Reap(ctx, ReapOptions{Owner: "ann"})
	if err != nil || len(got) != 1 || got[0].Deleted || !strings.Contains(got[0].Error, "locked") {
		t.Errorf("failed delete = %+v, %v", got, err)
	}
	fake.fail["list"] = errors.New("api down")
	if _, err := b.Reap(ctx, ReapOptions{}); err == nil || !strings.Contains(err.Error(), "api down") {
		t.Errorf("list failure = %v", err)
	}
}

const (
	winManifest   = `{"schema":1,"arch":"amd64","os":"windows","disk":"base.qcow2","disk_format":"qcow2"}`
	armManifest   = `{"schema":1,"arch":"arm64","disk":"base.qcow2","disk_format":"raw"}`
	winArmManifst = `{"schema":1,"arch":"arm64","os":"windows","disk":"base.qcow2","disk_format":"qcow2"}`
)

func TestRemoteCreatePassesGuestKind(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		manifest string
		kind     string
		os, arch string
	}{
		"windows on proxmox": {winManifest, remote.KindProxmox, "windows", "amd64"},
		"windows on libvirt": {winManifest, remote.KindLibvirt, "windows", "amd64"},
		"arm64 on libvirt":   {armManifest, remote.KindLibvirt, "linux", "arm64"},
		"linux on proxmox":   {qcowManifest, remote.KindProxmox, "linux", "amd64"},
	} {
		t.Run(name, func(t *testing.T) {
			b, fake := newTestRemote(t)
			fake.kind = tc.kind
			b.kind = tc.kind
			spec := rSpec(t, "g")
			spec.ImagePath = qcowImage(t, tc.manifest)
			if _, err := b.Create(ctx, spec); err != nil {
				t.Fatal(err)
			}
			if got := fake.created[0]; got.GuestOS != tc.os || got.Arch != tc.arch {
				t.Errorf("host spec guest = %s/%s, want %s/%s", got.GuestOS, got.Arch, tc.os, tc.arch)
			}
			rec, err := b.load("g")
			if err != nil || rec.GuestOS != tc.os {
				t.Errorf("record = %+v, %v", rec, err)
			}
		})
	}
}

func TestRemoteLibvirtRefusesWindowsArm64(t *testing.T) {
	b, fake := newTestRemote(t)
	fake.kind = remote.KindLibvirt
	b.kind = remote.KindLibvirt
	spec := rSpec(t, "warm")
	spec.ImagePath = qcowImage(t, winArmManifst)
	_, err := b.Create(context.Background(), spec)
	if !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "SATA") {
		t.Fatalf("err = %v", err)
	}
	if len(fake.created) != 0 {
		t.Error("touched the hypervisor")
	}
}

func TestRemoteProxmoxRefusesArm64WithSupportError(t *testing.T) {
	b, fake := newTestRemote(t)
	spec := rSpec(t, "arm")
	spec.ImagePath = qcowImage(t, armManifest)
	_, err := b.Create(context.Background(), spec)
	if !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "backend: libvirt") {
		t.Fatalf("err = %v", err)
	}
	if len(fake.created) != 0 {
		t.Error("touched the hypervisor")
	}
}

func TestRemoteWindowsProvisionAndBootTimeout(t *testing.T) {
	t.Setenv(EnvBootTimeout, "")
	if got := bootTimeoutFor("windows"); got != defaultWindowsBootTimeout {
		t.Errorf("windows boot timeout = %s", got)
	}
	if got := bootTimeoutFor("linux"); got != defaultBootTimeout {
		t.Errorf("linux boot timeout = %s", got)
	}
	t.Setenv(EnvBootTimeout, "42s")
	if got := bootTimeoutFor("windows"); got != 42*time.Second {
		t.Errorf("override ignored: %s", got)
	}
}

// Two guests that share a name (two creates raced past the name check) cannot
// be reached by name, but reap removes them by ID, and keeps the one that has
// not expired.
func TestRemoteReapSameNamedDuplicates(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestRemote(t)
	now := b.now()
	old := remote.Labels{Owner: "ann", Created: now.Add(-3 * time.Hour), Expires: now.Add(-time.Hour)}
	fake.guests["dup"] = &remote.Guest{Name: "dup", ID: "101", Labels: old}
	fake.dups = []*remote.Guest{{Name: "dup", ID: "102", Labels: old}}
	if err := b.save(&remoteRecord{ID: "dup"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(ctx, "dup"); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("by-name delete of a duplicated name = %v, want a refusal", err)
	}

	got, err := b.Reap(ctx, ReapOptions{DryRun: true})
	if err != nil || len(got) != 2 || got[0].ID != "101" || got[1].ID != "102" || got[0].Deleted {
		t.Fatalf("dry run = %+v, %v", got, err)
	}
	got, err = b.Reap(ctx, ReapOptions{})
	if err != nil || len(got) != 2 || !got[0].Deleted || !got[1].Deleted || got[0].Error != "" || got[1].Error != "" {
		t.Fatalf("reap = %+v, %v", got, err)
	}
	if len(fake.guests) != 0 || len(fake.dups) != 0 {
		t.Errorf("guests left = %v %v", fake.guests, fake.dups)
	}
	if _, err := os.Stat(b.dir("dup")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the record goes once no guest of the name is left")
	}
}

func TestRemoteReapKeepsRecordWhileADuplicateRemains(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestRemote(t)
	now := b.now()
	fake.guests["dup"] = &remote.Guest{Name: "dup", ID: "101", Labels: remote.Labels{Owner: "ann", Expires: now.Add(-time.Hour)}}
	fake.dups = []*remote.Guest{{Name: "dup", ID: "102", Labels: remote.Labels{Owner: "ann", Expires: now.Add(time.Hour)}}}
	if err := b.save(&remoteRecord{ID: "dup"}); err != nil {
		t.Fatal(err)
	}
	got, err := b.Reap(ctx, ReapOptions{})
	if err != nil || len(got) != 1 || got[0].ID != "101" || !got[0].Deleted {
		t.Fatalf("reap = %+v, %v", got, err)
	}
	if len(fake.dups) != 1 || fake.dups[0].ID != "102" {
		t.Errorf("the unexpired duplicate must stay: %v", fake.dups)
	}
	if _, err := os.Stat(b.dir("dup")); err != nil {
		t.Errorf("the record of a name that still has a guest must stay: %v", err)
	}
}

// fakeChannel stands in for the helper process that forwards a guest's ports.
type fakeChannel struct {
	mu    sync.Mutex
	calls []fakeChannelCall
	err   error
}

type fakeChannelCall struct {
	dir      string
	guest    channelGuest
	forwards []config.Forward
}

func (f *fakeChannel) Start(_ context.Context, dir string, guest channelGuest, fw []config.Forward) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeChannelCall{dir, guest, fw})
	return 4242, f.err
}

func portsSpec(t *testing.T, name string) CreateSpec {
	t.Helper()
	// The tests drive a fake channel, so they run on every host OS.
	old := remotePortsAvailable
	remotePortsAvailable = true
	t.Cleanup(func() { remotePortsAvailable = old })
	spec := rSpec(t, name)
	spec.Config.Ports = []config.Port{
		{Host: config.Single(18080), Guest: config.Single(80)},
		{Host: config.PortRange{Start: 15000, End: 15001}, Guest: config.PortRange{Start: 5000, End: 5001}, Protocol: "udp"},
	}
	return spec
}

func TestRemoteStartForwardsPortsAfterTheAgentIsReady(t *testing.T) {
	b, _ := newTestRemote(t)
	ch := &fakeChannel{}
	b.chans = ch
	ctx := context.Background()
	if _, err := b.Create(ctx, portsSpec(t, "web")); err != nil {
		t.Fatalf("a ports entry is accepted at create: %v", err)
	}
	rec, err := b.load("web")
	if err != nil || len(rec.Ports) != 2 {
		t.Fatalf("record ports = %+v, %v", rec.Ports, err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if len(ch.calls) != 1 {
		t.Fatalf("helper started %d times, want 1", len(ch.calls))
	}
	got := ch.calls[0]
	want := []config.Forward{{Host: 18080, Guest: 80}, {Host: 15000, Guest: 5000, Protocol: "udp"}, {Host: 15001, Guest: 5001, Protocol: "udp"}}
	if got.guest != (channelGuest{kind: "proxmox", name: "web", os: "linux"}) || got.dir != b.dir("web") || !reflect.DeepEqual(got.forwards, want) {
		t.Errorf("helper call = %+v, want forwards %+v", got, want)
	}
	// up is idempotent: a guest that already runs gets its forwards re-checked,
	// and the helper (not alive here) is started again.
	if err := b.Start(ctx, "web"); err != nil || len(ch.calls) != 2 {
		t.Errorf("start of a running guest: %v, %d helper starts", err, len(ch.calls))
	}
}

func TestRemoteStartWithoutPortsStartsNoHelper(t *testing.T) {
	b, _ := newTestRemote(t)
	ch := &fakeChannel{}
	b.chans = ch
	ctx := context.Background()
	if _, err := b.Create(ctx, rSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil || len(ch.calls) != 0 {
		t.Errorf("start = %v, helper starts = %d", err, len(ch.calls))
	}
}

func TestRemoteStartStopsTheGuestWhenPortsCannotBeForwarded(t *testing.T) {
	b, fake := newTestRemote(t)
	b.chans = &fakeChannel{err: errors.New("forward 127.0.0.1:18080 to guest port 80: address already in use")}
	ctx := context.Background()
	if _, err := b.Create(ctx, portsSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	err := b.Start(ctx, "web")
	if err == nil || !strings.Contains(err.Error(), "port forwards") || !strings.Contains(err.Error(), "address already in use") {
		t.Fatalf("start = %v", err)
	}
	if st, _ := b.Status(ctx, "web"); st.State != StateStopped {
		t.Errorf("state = %s; a guest whose ports failed must not keep running", st.State)
	}
	if fake.count("stop web") != 1 {
		t.Errorf("stop calls = %d", fake.count("stop web"))
	}
}

func TestRemoteCloneBindsNoPorts(t *testing.T) {
	b, _ := newTestRemote(t)
	b.chans = &fakeChannel{}
	ctx := context.Background()
	if _, err := b.Create(ctx, portsSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Clone(ctx, "web", "web2"); err != nil {
		t.Fatal(err)
	}
	if rec, err := b.load("web2"); err != nil || len(rec.Ports) != 0 {
		t.Errorf("clone record ports = %+v, %v; its host ports are the parent's", rec.Ports, err)
	}
}

func TestRemotePortsRefusedWhereTheHelperCannotRun(t *testing.T) {
	b, fake := newTestRemote(t)
	spec := portsSpec(t, "web")
	remotePortsAvailable = false // restored by portsSpec's cleanup
	_, err := b.Create(context.Background(), spec)
	if !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "Linux or macOS") {
		t.Fatalf("create = %v, want ErrNotSupported naming the host OS", err)
	}
	if len(fake.created) != 0 {
		t.Error("a refused definition must not reach the hypervisor")
	}
}

func TestRemoteReconcileRestartsTheHelperOfARunningGuest(t *testing.T) {
	b, fake := newTestRemote(t)
	ch := &fakeChannel{}
	b.chans = ch
	ctx := context.Background()
	if _, err := b.Create(ctx, portsSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	// A stopped guest has nothing to restore.
	if err := b.Reconcile(ctx, "web"); err != nil || len(ch.calls) != 0 {
		t.Fatalf("stopped: %v, helper starts %d", err, len(ch.calls))
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	ch.calls = nil
	if err := b.Reconcile(ctx, "web"); err != nil || len(ch.calls) != 1 {
		t.Fatalf("running: %v, helper starts %d", err, len(ch.calls))
	}
	ch.err = errors.New("no console")
	if err := b.Reconcile(ctx, "web"); err == nil || !strings.Contains(err.Error(), "no console") {
		t.Errorf("failure = %v", err)
	}
	// Another owner's guest, a missing one and a failing hypervisor are errors.
	fake.guests["theirs"] = &remote.Guest{Name: "theirs", State: remote.StateRunning, Labels: remote.Labels{Owner: "bob"}}
	if err := b.Reconcile(ctx, "theirs"); !errors.Is(err, ErrNotFound) {
		t.Errorf("another owner's guest = %v", err)
	}
	if err := b.Reconcile(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing guest = %v", err)
	}
}

// A guest whose agent never answers is described, with a console screenshot
// saved to a file, before it is stopped.
func TestRemoteStartDiagnosesAnUnreadyGuest(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	t.Setenv(EnvBootTimeout, "300ms")
	t.Setenv(EnvDiagDir, dir)
	t.Setenv(EnvKeepFailed, "")
	b, fake := newTestRemote(t)
	if _, err := b.Create(ctx, rSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	fake.agentUp = false
	err := b.Start(ctx, "web")
	if err == nil {
		t.Fatal("an unready guest started")
	}
	m := regexp.MustCompile(`console screenshot saved to (\S+\.png)`).FindStringSubmatch(err.Error())
	if m == nil || !strings.Contains(err.Error(), "fake hypervisor says: web has serial0: socket") {
		t.Fatalf("error lacks the diagnosis: %v", err)
	}
	if png, rerr := os.ReadFile(m[1]); rerr != nil || !bytes.HasPrefix(png, []byte("\x89PNG")) || filepath.Dir(m[1]) != dir {
		t.Errorf("screenshot file %s = %q, %v", m[1], png, rerr)
	}
	if st, _ := b.Status(ctx, "web"); st.State != StateStopped {
		t.Errorf("without %s the guest must be stopped, got %s", EnvKeepFailed, st.State)
	}
}

// With BACKROOM_KEEP_FAILED the unready guest stays running for its console to
// be read, and the error says how to remove it.
func TestRemoteStartKeepsAnUnreadyGuestWhenAsked(t *testing.T) {
	ctx := context.Background()
	t.Setenv(EnvBootTimeout, "300ms")
	t.Setenv(EnvDiagDir, t.TempDir())
	t.Setenv(EnvKeepFailed, "1")
	b, fake := newTestRemote(t)
	if _, err := b.Create(ctx, rSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	fake.agentUp = false
	err := b.Start(ctx, "web")
	if err == nil || !strings.Contains(err.Error(), "backroom down web") {
		t.Fatalf("error = %v", err)
	}
	if st, _ := b.Status(ctx, "web"); st.State != StateRunning {
		t.Errorf("the guest must be left running, got %s", st.State)
	}
}

// BACK-164: libvirt makes the guest's disk an overlay on the image's disk, and
// a smaller overlay silently cuts the image. The rule of decision 0065 holds
// there as on qemu; Proxmox only grows a disk, so it keeps what it had.
func TestRemoteDiskNeverSmallerThanTheImage(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kind    string
		image   uint64
		disk    config.Size
		omitted bool
		want    uint64
		refused bool
	}{
		{"libvirt omitted, bigger image", remote.KindLibvirt, 24 << 30, 20 * config.GiB, true, 24 << 30, false},
		{"libvirt omitted, smaller image", remote.KindLibvirt, 4 << 30, 20 * config.GiB, true, 20 << 30, false},
		{"libvirt written, bigger than the image", remote.KindLibvirt, 24 << 30, 30 * config.GiB, false, 30 << 30, false},
		{"libvirt written, smaller than the image", remote.KindLibvirt, 24 << 30, 20 * config.GiB, false, 0, true},
		{"proxmox written, smaller than the image", remote.KindProxmox, 24 << 30, 20 * config.GiB, false, 20 << 30, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, fake := newTestRemote(t)
			b.kind, fake.kind = tc.kind, tc.kind
			b.diskSize = func(context.Context, string, string) (uint64, error) { return tc.image, nil }
			spec := rSpec(t, "g")
			spec.Config.Resources.Disk, spec.Config.Resources.DiskOmitted = tc.disk, tc.omitted
			_, err := b.Create(context.Background(), spec)
			if tc.refused {
				if !errors.Is(err, errDiskCutsImage) || len(fake.created) != 0 {
					t.Fatalf("err = %v, hypervisor created %d guests", err, len(fake.created))
				}
				return
			}
			if err != nil || fake.created[0].DiskBytes != tc.want {
				t.Fatalf("err = %v, disk = %d, want %d", err, fake.created[0].DiskBytes, tc.want)
			}
		})
	}
}
