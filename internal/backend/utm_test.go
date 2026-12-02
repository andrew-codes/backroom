package backend

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/paths"
	"github.com/andrew-codes/backroom/internal/utm"
)

// fakeUTM is UTM in memory: VMs with a status, snapshots and a call log.
type fakeUTM struct {
	mu    sync.Mutex
	vms   map[string]*fakeUTMVM
	calls []string
	fail  map[string]error
	// stuck keeps a VM from stopping on a force stop, so Stop has to kill it.
	stuck bool
}

type fakeUTMVM struct {
	status string
	snaps  []utm.Snapshot
	serial int
	m      utm.Machine
	disk   uint64
	// bundle is the path UTM reports for the VM's package; empty means it reports none.
	bundle string
}

func newFakeUTM() *fakeUTM { return &fakeUTM{vms: map[string]*fakeUTMVM{}, fail: map[string]error{}} }

func (f *fakeUTM) do(op, name string) (*fakeUTMVM, error) {
	f.calls = append(f.calls, op+" "+name)
	if err := f.fail[op]; err != nil {
		return nil, err
	}
	if name == "" {
		return nil, nil
	}
	vm, ok := f.vms[name]
	if !ok {
		return nil, fmt.Errorf("%w: %q", utm.ErrNotFound, name)
	}
	return vm, nil
}

func (f *fakeUTM) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeUTM) List(context.Context) ([]utm.Info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.do("list", ""); err != nil {
		return nil, err
	}
	var out []utm.Info
	for n, v := range f.vms {
		out = append(out, utm.Info{ID: "id-" + n, Name: n, Status: v.status})
	}
	return out, nil
}

// BundlePath is where the fake keeps the package of a VM: ghosts name a path
// that does not exist.
func (f *fakeUTM) BundlePath(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	vm, err := f.do("bundlepath", name)
	if err != nil {
		return "", err
	}
	return vm.bundle, nil
}

func (f *fakeUTM) Get(ctx context.Context, name string) (utm.Info, error) {
	infos, err := f.List(ctx)
	if err != nil {
		return utm.Info{}, err
	}
	for _, i := range infos {
		if i.Name == name {
			return i, nil
		}
	}
	return utm.Info{}, fmt.Errorf("%w: %q", utm.ErrNotFound, name)
}

func (f *fakeUTM) Create(_ context.Context, m utm.Machine) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.do("create", m.Name); err != nil && !errors.Is(err, utm.ErrNotFound) {
		return "", err
	}
	f.vms[m.Name] = &fakeUTMVM{status: utm.StatusStopped, serial: m.SerialPort, m: m}
	return "id-" + m.Name, nil
}

func (f *fakeUTM) GrowDisk(_ context.Context, name string, mib uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	vm, err := f.do("grow", name)
	if err != nil {
		return err
	}
	vm.disk = mib
	return nil
}

func (f *fakeUTM) SetSerialPort(_ context.Context, name string, port int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	vm, err := f.do("serial", name)
	if err != nil {
		return err
	}
	vm.serial = port
	return nil
}

func (f *fakeUTM) ClearPortForwards(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	vm, err := f.do("clearports", name)
	if err != nil {
		return err
	}
	vm.m.Ports = nil
	return nil
}

func (f *fakeUTM) Start(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	vm, err := f.do("start", name)
	if err != nil {
		return err
	}
	vm.status = utm.StatusStarted
	return nil
}

func (f *fakeUTM) Stop(_ context.Context, name, method string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	vm, err := f.do("stop-"+method, name)
	if err != nil {
		return err
	}
	if f.stuck && method == utm.StopForce {
		vm.status = utm.StatusStopping
		return nil
	}
	vm.status = utm.StatusStopped
	return nil
}

func (f *fakeUTM) Delete(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.do("delete", name); err != nil {
		return err
	}
	delete(f.vms, name)
	return nil
}

func (f *fakeUTM) Duplicate(_ context.Context, src, dst string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	vm, err := f.do("duplicate", src)
	if err != nil {
		return err
	}
	cp := *vm
	cp.snaps = append([]utm.Snapshot(nil), vm.snaps...)
	f.vms[dst] = &cp
	return nil
}

func (f *fakeUTM) Snapshots(_ context.Context, name string) ([]utm.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	vm, err := f.do("snapshots", name)
	if err != nil {
		return nil, err
	}
	// UTM lists newest first.
	out := make([]utm.Snapshot, 0, len(vm.snaps))
	for i := len(vm.snaps) - 1; i >= 0; i-- {
		out = append(out, vm.snaps[i])
	}
	return out, nil
}

func (f *fakeUTM) CreateSnapshot(_ context.Context, name, snap string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	vm, err := f.do("snapshot", name)
	if err != nil {
		return err
	}
	vm.snaps = append(vm.snaps, utm.Snapshot{ID: "s-" + snap, Name: snap, Created: time.Unix(1000+int64(len(vm.snaps)), 0)})
	return nil
}

func (f *fakeUTM) RestoreSnapshot(_ context.Context, name, snap string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, err := f.do("restore "+snap, name)
	return err
}

func (f *fakeUTM) DeleteSnapshot(_ context.Context, name, snap string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	vm, err := f.do("delsnap", name)
	if err != nil {
		return err
	}
	for i, s := range vm.snaps {
		if s.Name == snap {
			vm.snaps = append(vm.snaps[:i], vm.snaps[i+1:]...)
			break
		}
	}
	return nil
}

func (f *fakeUTM) CaptureScreen(_ context.Context, name, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.do("capture", name); err != nil {
		return err
	}
	return os.WriteFile(path, []byte("\x89PNG fake"), 0o600)
}

func (f *fakeUTM) ScanCodes(_ context.Context, name string, codes []int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, err := f.do(fmt.Sprintf("scan %v", codes), name)
	return err
}

func (f *fakeUTM) Click(_ context.Context, name string, x, y int, button string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, err := f.do(fmt.Sprintf("click %d,%d,%s", x, y, button), name)
	return err
}

// fakeUTMHost serves the real agent in memory, like a booted guest.
type fakeUTMHost struct {
	arch     string
	next     int
	busy     map[int]bool
	dialErr  error
	dialedAt []int
	// answers, when positive, is how many dials reach the guest agent; later ones
	// connect to a guest that says nothing. Zero means every dial is answered.
	answers int
	// silent makes the guest agent never answer: the dial works, the guest says nothing.
	silent bool
}

func (h *fakeUTMHost) FreePort() (int, error) {
	h.next++
	return 40000 + h.next, nil
}
func (h *fakeUTMHost) PortFree(p int) bool { return !h.busy[p] }
func (h *fakeUTMHost) Arch() string        { return h.arch }
func (h *fakeUTMHost) DialAgent(ctx context.Context, port int) (io.ReadWriteCloser, error) {
	h.dialedAt = append(h.dialedAt, port)
	if h.dialErr != nil {
		return nil, h.dialErr
	}
	if h.answers > 0 {
		h.answers--
		if h.answers == 0 {
			h.silent = true
		}
		return agentDial(ctx, "")
	}
	if h.silent {
		c, peer := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, peer) }()
		return c, nil
	}
	return agentDial(ctx, "")
}

func newTestUTM(t *testing.T) (*utmBackend, *fakeUTM, *fakeUTMHost) {
	t.Helper()
	utmFake := newFakeUTM()
	host := &fakeUTMHost{arch: "arm64", busy: map[int]bool{}}
	oldPoll, oldStart, oldGrace := utmPoll, utmStartTimeout, utmStopGrace
	utmPoll, utmStartTimeout, utmStopGrace = 5*time.Millisecond, 2*time.Second, 100*time.Millisecond
	oldGap := utmStableGap
	utmStableGap = time.Millisecond
	// Never touch the real UTM library of the machine running the tests.
	oldDocs := utmDocumentsDir
	docs := t.TempDir()
	utmDocumentsDir = func() string { return docs }
	t.Cleanup(func() {
		utmPoll, utmStartTimeout, utmStopGrace = oldPoll, oldStart, oldGrace
		utmStableGap = oldGap
		utmDocumentsDir = oldDocs
	})
	return newUTM(t.TempDir(), utmFake, host), utmFake, host
}

// utmImage writes a bundle whose disk boots under UEFI: a qcow2 header that
// says the disk is virtualSize bytes.
func utmImage(t *testing.T, manifest string, virtualSize uint64) string {
	t.Helper()
	dir := t.TempDir()
	hdr := make([]byte, 64)
	copy(hdr, "QFI\xfb")
	binary.BigEndian.PutUint64(hdr[24:], virtualSize)
	files := map[string][]byte{"manifest.json": []byte(manifest), "disk.qcow2": hdr, "vmlinuz": []byte("k")}
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const utmManifest = `{"schema":1,"arch":"arm64","disk":"disk.qcow2","disk_format":"qcow2"}`

func utmSpec(t *testing.T, name string) CreateSpec {
	t.Helper()
	return CreateSpec{
		ImagePath: utmImage(t, utmManifest, 1<<30),
		Config: config.Config{
			Name:      name,
			Resources: config.Resources{CPUs: 2, Memory: 512 * config.MiB, Disk: 4 * config.GiB},
		},
	}
}

func TestUTMIdentity(t *testing.T) {
	b, _, _ := newTestUTM(t)
	if b.Name() != "utm" {
		t.Errorf("Name = %q", b.Name())
	}
}

func TestUTMCreate(t *testing.T) {
	b, f, _ := newTestUTM(t)
	spec := utmSpec(t, "web")
	spec.Config.Ports = []config.Port{{Host: config.Single(8080), Guest: config.Single(80)}}
	vm, err := b.Create(context.Background(), spec)
	if err != nil || vm.ID != "web" {
		t.Fatalf("Create = %+v, %v", vm, err)
	}
	u := f.vms["backroom-web"]
	if u == nil {
		t.Fatal("no vm in utm")
	}
	m := u.m
	if m.Arch != "aarch64" || m.CPUs != 2 || m.MemoryMiB != 512 || !m.Hypervisor || m.Display != "virtio-ramfb" ||
		m.SerialPort == 0 || len(m.Ports) != 1 || m.Ports[0].Host != 8080 || !strings.HasSuffix(m.Disk, "disk.qcow2") {
		t.Errorf("machine = %+v", m)
	}
	if u.disk != 4096 {
		t.Errorf("disk grown to %d MiB, want 4096", u.disk)
	}
	if _, err := b.Create(context.Background(), spec); !errors.Is(err, ErrExists) {
		t.Errorf("second Create = %v, want ErrExists", err)
	}
	// An x86 guest on an Apple silicon host is emulated.
	x86 := CreateSpec{ImagePath: utmImage(t, `{"schema":1,"arch":"amd64","disk":"disk.qcow2","disk_format":"qcow2"}`, 8<<30), Config: spec.Config}
	x86.Config.Name, x86.Config.Ports = "emu", nil
	if _, err := b.Create(context.Background(), x86); err != nil {
		t.Fatal(err)
	}
	e := f.vms["backroom-emu"]
	if e.m.Arch != "x86_64" || e.m.Hypervisor || e.m.Display != "virtio-vga" || e.disk != 0 {
		t.Errorf("emulated machine = %+v disk %d", e.m, e.disk)
	}
}

func TestUTMCreateRejects(t *testing.T) {
	ctx := context.Background()
	notSupported := []struct {
		name   string
		mutate func(*CreateSpec)
	}{
		{"kernel boot", func(s *CreateSpec) {
			s.ImagePath = utmImage(t, `{"schema":1,"arch":"arm64","kernel":"vmlinuz","disk":"disk.qcow2","disk_format":"qcow2"}`, 1<<30)
		}},
		{"no disk", func(s *CreateSpec) {
			s.ImagePath = utmImage(t, `{"schema":1,"arch":"arm64","kernel":"vmlinuz"}`, 1<<30)
		}},
		{"vhdx", func(s *CreateSpec) {
			s.ImagePath = utmImage(t, `{"schema":1,"arch":"arm64","disk":"disk.qcow2","disk_format":"vhdx"}`, 1<<30)
		}},
		{"windows", func(s *CreateSpec) {
			s.ImagePath = utmImage(t, `{"schema":1,"arch":"arm64","os":"windows","disk":"disk.qcow2","disk_format":"qcow2"}`, 1<<30)
		}},
		{"grow raw", func(s *CreateSpec) {
			s.ImagePath = utmImage(t, `{"schema":1,"arch":"arm64","disk":"disk.qcow2","disk_format":"raw"}`, 1<<30)
		}},
		{"network none", func(s *CreateSpec) { s.Config.Network.Mode = config.NetworkNone }},
		{"share mount", func(s *CreateSpec) {
			s.Config.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/work"}}
		}},
	}
	for _, tc := range notSupported {
		t.Run(tc.name, func(t *testing.T) {
			b, f, _ := newTestUTM(t)
			spec := utmSpec(t, "web")
			tc.mutate(&spec)
			if _, err := b.Create(ctx, spec); !errors.Is(err, ErrNotSupported) {
				t.Errorf("Create = %v, want ErrNotSupported", err)
			}
			if len(f.vms) != 0 {
				t.Error("a vm was created in utm")
			}
			if _, err := os.Stat(b.vmDir("web")); err == nil {
				t.Error("state left behind")
			}
		})
	}
	other := []struct {
		name   string
		mutate func(*CreateSpec)
		want   string
	}{
		{"bad name", func(s *CreateSpec) { s.Config.Name = "Bad_Name" }, "invalid vm name"},
		{"no image", func(s *CreateSpec) { s.ImagePath = "" }, "no image path"},
		{"missing manifest", func(s *CreateSpec) { s.ImagePath = t.TempDir() }, "manifest"},
		{"not qcow2", func(s *CreateSpec) {
			if err := os.WriteFile(filepath.Join(s.ImagePath, "disk.qcow2"), bytes.Repeat([]byte("x"), 64), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "not a qcow2"},
	}
	for _, tc := range other {
		t.Run(tc.name, func(t *testing.T) {
			b, _, _ := newTestUTM(t)
			spec := utmSpec(t, "web")
			tc.mutate(&spec)
			if _, err := b.Create(ctx, spec); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Create = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestUTMCreateFailuresCleanUp(t *testing.T) {
	ctx := context.Background()
	for _, op := range []string{"create", "grow", "list"} {
		t.Run(op, func(t *testing.T) {
			b, f, _ := newTestUTM(t)
			f.fail[op] = errors.New("boom")
			if _, err := b.Create(ctx, utmSpec(t, "web")); err == nil || !strings.Contains(err.Error(), "boom") {
				t.Fatalf("Create = %v", err)
			}
			if len(f.vms) != 0 {
				t.Errorf("utm vm left behind: %v", f.vms)
			}
			if _, err := os.Stat(b.vmDir("web")); err == nil {
				t.Error("state left behind")
			}
		})
	}
}

func TestUTMLifecycle(t *testing.T) {
	b, f, host := newTestUTM(t)
	ctx := context.Background()
	if _, err := b.Create(ctx, utmSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if st, err := b.Status(ctx, "web"); err != nil || st.State != StateCreated {
		t.Fatalf("Status before start = %+v, %v", st, err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if st, err := b.Status(ctx, "web"); err != nil || st.State != StateRunning {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	before := f.count("start ")
	if err := b.Start(ctx, "web"); err != nil || f.count("start ") != before {
		t.Errorf("second Start: %v, start calls %d -> %d", err, before, f.count("start "))
	}
	if len(host.dialedAt) == 0 || host.dialedAt[0] != f.vms["backroom-web"].serial {
		t.Errorf("agent dialed at %v, vm serial %d", host.dialedAt, f.vms["backroom-web"].serial)
	}

	res, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"go", "env", "GOOS"}})
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(string(res.Stdout)) != runtime.GOOS {
		t.Errorf("Exec = %+v, %v", res, err)
	}
	var out, errw strings.Builder
	code, err := b.ExecStream(ctx, "web", ExecRequest{Command: []string{"go", "env", "GOOS"}}, &out, &errw)
	if err != nil || code != 0 || strings.TrimSpace(out.String()) != runtime.GOOS {
		t.Errorf("ExecStream = %d %q %q, %v", code, out.String(), errw.String(), err)
	}
	if _, err := b.Exec(ctx, "web", ExecRequest{}); err == nil {
		t.Error("empty command should fail")
	}

	// Copy to the guest and back through the agent (the test guest is this host).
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
		t.Errorf("copied back %q", got)
	}

	png, err := b.Screenshot(ctx, "web")
	if err != nil || !bytes.HasPrefix(png, []byte("\x89PNG")) {
		t.Errorf("Screenshot = %q, %v", png, err)
	}
	if _, err := os.Stat(filepath.Join(b.vmDir("web"), "screen.png")); err == nil {
		t.Error("screenshot file left behind")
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
		t.Error(err)
	}
	for name, run := range map[string]func() error{
		"Exec": func() error { _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"x"}}); return err },
		"ExecStream": func() error {
			_, err := b.ExecStream(ctx, "web", ExecRequest{Command: []string{"x"}}, nil, nil)
			return err
		},
		"Copy":       func() error { return b.Copy(ctx, "web", CopyRequest{}) },
		"Screenshot": func() error { _, err := b.Screenshot(ctx, "web"); return err },
		"Input":      func() error { return b.Input(ctx, "web", InputEvent{Kind: "key", Keys: "enter"}) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "not running") {
			t.Errorf("%s on a stopped vm: %v", name, err)
		}
	}
	if err := b.Delete(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Status(ctx, "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Status after Delete: %v", err)
	}
	if len(f.vms) != 0 {
		t.Error("vm still in utm")
	}
}

func TestUTMStartFailures(t *testing.T) {
	ctx := context.Background()
	t.Run("utm start fails", func(t *testing.T) {
		b, f, _ := newTestUTM(t)
		_, _ = b.Create(ctx, utmSpec(t, "web"))
		f.fail["start"] = errors.New("no emulator")
		if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "no emulator") {
			t.Errorf("Start = %v", err)
		}
	})
	t.Run("agent never answers", func(t *testing.T) {
		b, f, h := newTestUTM(t)
		_, _ = b.Create(ctx, utmSpec(t, "web"))
		h.dialErr = errors.New("connection refused")
		t.Setenv(EnvBootTimeout, "300ms")
		err := b.Start(ctx, "web")
		if err == nil || !strings.Contains(err.Error(), "first serial port") {
			t.Fatalf("Start = %v", err)
		}
		if f.vms["backroom-web"].status != utm.StatusStopped {
			t.Error("vm left running after a failed start")
		}
	})
	t.Run("never reaches started", func(t *testing.T) {
		b, f, _ := newTestUTM(t)
		_, _ = b.Create(ctx, utmSpec(t, "web"))
		utmStartTimeout = 50 * time.Millisecond
		f.vms["backroom-web"].status = utm.StatusStarting
		f.fail["start"] = nil
		// UTM stays "starting": the fake's Start flips it, so stall List instead.
		stall := &stallStart{fakeUTM: f}
		b.ctl = stall
		if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "did not reach started") {
			t.Errorf("Start = %v", err)
		}
	})
	t.Run("unknown vm", func(t *testing.T) {
		b, _, _ := newTestUTM(t)
		if err := b.Start(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Start = %v", err)
		}
	})
	t.Run("lost in utm", func(t *testing.T) {
		b, f, _ := newTestUTM(t)
		_, _ = b.Create(ctx, utmSpec(t, "web"))
		delete(f.vms, "backroom-web")
		// The record is still here: it is reported, so the router finds the VM
		// and `down` can remove it.
		if st, err := b.Status(ctx, "web"); err != nil || st.State != StateUnknown || st.VM.Name != "web" {
			t.Errorf("Status = %+v, %v", st, err)
		}
		if err := b.Start(ctx, "web"); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "backroom down web") {
			t.Errorf("Start = %v", err)
		}
		if l, err := b.List(ctx); err != nil || len(l) != 1 || l[0].State != StateUnknown {
			t.Errorf("List = %v, %v", l, err)
		}
		if err := b.Delete(ctx, "web"); err != nil {
			t.Errorf("Delete of a lost vm: %v", err)
		}
		if _, err := b.Status(ctx, "web"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Status after Delete = %v", err)
		}
		if l, err := b.List(ctx); err != nil || len(l) != 0 {
			t.Errorf("List after Delete = %v, %v", l, err)
		}
	})
}

// stallStart is a fakeUTM whose Start succeeds without the VM ever starting.
type stallStart struct{ *fakeUTM }

func (s *stallStart) Start(context.Context, string) error { return nil }

func TestUTMStartMovesTakenPort(t *testing.T) {
	b, f, h := newTestUTM(t)
	ctx := context.Background()
	_, _ = b.Create(ctx, utmSpec(t, "web"))
	old := f.vms["backroom-web"].serial
	h.busy[old] = true
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if got := f.vms["backroom-web"].serial; got == old || h.dialedAt[0] != got {
		t.Errorf("serial %d (was %d), dialed %v", got, old, h.dialedAt)
	}
	rec, _, _ := b.load("web")
	if rec.SerialPort != f.vms["backroom-web"].serial {
		t.Errorf("record port %d", rec.SerialPort)
	}
	// A failure to move it is reported.
	b2, f2, h2 := newTestUTM(t)
	_, _ = b2.Create(ctx, utmSpec(t, "web"))
	h2.busy[f2.vms["backroom-web"].serial] = true
	f2.fail["serial"] = errors.New("denied")
	if err := b2.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("Start = %v", err)
	}
}

func TestUTMStopEscalates(t *testing.T) {
	b, f, _ := newTestUTM(t)
	ctx := context.Background()
	_, _ = b.Create(ctx, utmSpec(t, "web"))
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	f.stuck = true
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if f.count("stop-kill") != 1 {
		t.Errorf("calls %v", f.calls)
	}
	// A stop that still fails to take is an error.
	_ = b.Start(ctx, "web")
	f.fail["stop-force"] = errors.New("busy")
	if err := b.Stop(ctx, "web"); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("Stop = %v", err)
	}
	delete(f.fail, "stop-force")
	f.fail["stop-kill"] = errors.New("nope")
	if err := b.Stop(ctx, "web"); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("Stop = %v", err)
	}
	// A VM that survives the kill is an error too.
	delete(f.fail, "stop-kill")
	f2 := &survivor{fakeUTM: f}
	b.ctl = f2
	if err := b.Stop(ctx, "web"); err == nil || !strings.Contains(err.Error(), "did not reach stopped") {
		t.Errorf("Stop = %v", err)
	}
}

// survivor is a fakeUTM whose VMs never stop.
type survivor struct{ *fakeUTM }

func (s *survivor) Stop(context.Context, string, string) error { return nil }

func TestUTMStopGraceful(t *testing.T) {
	b, f, _ := newTestUTM(t)
	ctx := context.Background()
	_, _ = b.Create(ctx, utmSpec(t, "web"))
	_ = b.Start(ctx, "web")
	if err := b.StopGraceful(ctx, "web", 50*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	// The request did not stop it (the fake only honours it as a stop), so the
	// driver still has to leave the VM stopped.
	if st, _ := b.Status(ctx, "web"); st.State != StateStopped {
		t.Errorf("state %v", st.State)
	}
	if f.count("stop-request") != 1 {
		t.Errorf("calls %v", f.calls)
	}
	if err := b.StopGraceful(ctx, "ghost", time.Second); !errors.Is(err, ErrNotFound) {
		t.Errorf("StopGraceful ghost = %v", err)
	}
	if err := b.StopGraceful(ctx, "web", time.Second); err != nil { // already stopped
		t.Error(err)
	}
}

func TestUTMSnapshots(t *testing.T) {
	b, f, _ := newTestUTM(t)
	ctx := context.Background()
	_, _ = b.Create(ctx, utmSpec(t, "web"))
	if s, err := b.Snapshot(ctx, "web", "one"); err != nil || s.Name != "one" {
		t.Fatalf("Snapshot = %+v, %v", s, err)
	}
	if _, err := b.Snapshot(ctx, "web", "two"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx, "web", "one"); !errors.Is(err, ErrSnapshotExists) {
		t.Errorf("duplicate Snapshot = %v", err)
	}
	snaps, err := b.Snapshots(ctx, "web")
	if err != nil || len(snaps) != 2 || snaps[0].Name != "one" || snaps[1].Name != "two" {
		t.Errorf("Snapshots = %+v, %v (want oldest first)", snaps, err)
	}
	if err := b.Restore(ctx, "web", "one"); err != nil {
		t.Fatal(err)
	}
	if err := b.Restore(ctx, "web", "nope"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("Restore missing = %v", err)
	}
	if err := b.DeleteSnapshot(ctx, "web", "one"); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteSnapshot(ctx, "web", "one"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("DeleteSnapshot twice = %v", err)
	}
	_ = b.Start(ctx, "web")
	if _, err := b.Snapshot(ctx, "web", "x"); !errors.Is(err, ErrRunning) {
		t.Errorf("Snapshot running = %v", err)
	}
	if err := b.Restore(ctx, "web", "two"); !errors.Is(err, ErrRunning) {
		t.Errorf("Restore running = %v", err)
	}
	if _, err := b.Clone(ctx, "web", "copy"); !errors.Is(err, ErrRunning) {
		t.Errorf("Clone running = %v", err)
	}
	for name, run := range map[string]func() error{
		"Snapshot":       func() error { _, err := b.Snapshot(ctx, "ghost", "x"); return err },
		"Snapshots":      func() error { _, err := b.Snapshots(ctx, "ghost"); return err },
		"Restore":        func() error { return b.Restore(ctx, "ghost", "x") },
		"DeleteSnapshot": func() error { return b.DeleteSnapshot(ctx, "ghost", "x") },
		"Clone":          func() error { _, err := b.Clone(ctx, "ghost", "x"); return err },
	} {
		if err := run(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s on an unknown vm = %v", name, err)
		}
	}
	_ = b.Stop(ctx, "web")
	f.fail["snapshots"] = errors.New("boom")
	if _, err := b.Snapshots(ctx, "web"); err == nil {
		t.Error("Snapshots should surface utm errors")
	}
	if _, err := b.Snapshot(ctx, "web", "y"); err == nil {
		t.Error("Snapshot should surface utm errors")
	}
	if err := b.Restore(ctx, "web", "two"); err == nil {
		t.Error("Restore should surface utm errors")
	}
	if err := b.DeleteSnapshot(ctx, "web", "two"); err == nil {
		t.Error("DeleteSnapshot should surface utm errors")
	}
}

func TestUTMClone(t *testing.T) {
	b, f, _ := newTestUTM(t)
	ctx := context.Background()
	spec := utmSpec(t, "web")
	spec.Config.Ports = []config.Port{{Host: config.Single(8080), Guest: config.Single(80)}}
	_, _ = b.Create(ctx, spec)
	if len(f.vms["backroom-web"].m.Ports) == 0 {
		t.Fatal("source VM has no port forwards to clone")
	}
	vm, err := b.Clone(ctx, "web", "copy")
	if err != nil || vm.ID != "copy" {
		t.Fatalf("Clone = %+v, %v", vm, err)
	}
	src, dst := f.vms["backroom-web"], f.vms["backroom-copy"]
	if dst == nil || dst.serial == src.serial {
		t.Errorf("clone serial %v vs source %v", dst, src.serial)
	}
	if len(dst.m.Ports) != 0 {
		t.Errorf("clone kept UTM port forwards: %+v", dst.m.Ports)
	}
	rec, _, err := b.load("copy")
	if err != nil || len(rec.Ports) != 0 || rec.SerialPort != dst.serial || rec.State != StateCreated {
		t.Errorf("clone record %+v, %v", rec, err)
	}
	if _, err := b.Clone(ctx, "web", "copy"); !errors.Is(err, ErrExists) {
		t.Errorf("Clone onto itself = %v", err)
	}
	if _, err := b.Clone(ctx, "web", "Bad Name"); err == nil {
		t.Error("bad clone name accepted")
	}
	// Failures leave nothing behind.
	for _, op := range []string{"duplicate", "serial"} {
		f.fail[op] = errors.New("boom")
		if _, err := b.Clone(ctx, "web", "other"); err == nil {
			t.Errorf("%s failure not reported", op)
		}
		delete(f.fail, op)
		if _, ok := f.vms["backroom-other"]; ok {
			t.Errorf("%s: utm clone left behind", op)
		}
		if _, err := os.Stat(b.vmDir("other")); err == nil {
			t.Errorf("%s: state left behind", op)
		}
	}
	if err := os.MkdirAll(b.vmDir("taken"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A directory with no record, and no VM in UTM, is the leftover of an
	// interrupted run: it is cleared, not an obstacle.
	if _, err := b.Clone(ctx, "web", "taken"); err != nil {
		t.Errorf("Clone onto a leftover directory = %v", err)
	}
	if _, err := b.Clone(ctx, "web", "taken"); !errors.Is(err, ErrExists) {
		t.Errorf("Clone onto a live vm = %v", err)
	}
}

func TestUTMInput(t *testing.T) {
	b, f, _ := newTestUTM(t)
	ctx := context.Background()
	_, _ = b.Create(ctx, utmSpec(t, "web"))
	_ = b.Start(ctx, "web")
	if err := b.Input(ctx, "web", InputEvent{Kind: "key", Keys: "ctrl+c"}); err != nil {
		t.Fatal(err)
	}
	if f.count("scan [29 46 174 157] backroom-web") != 1 {
		t.Errorf("calls %v", f.calls)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: "type", Keys: "hi"}); err != nil {
		t.Fatal(err)
	}
	if f.count("scan [35 163 23 151] backroom-web") != 1 {
		t.Errorf("calls %v", f.calls)
	}
	long := strings.Repeat("a", utmTypeChunk+1)
	before := f.count("scan ")
	if err := b.Input(ctx, "web", InputEvent{Kind: "type", Keys: long}); err != nil || f.count("scan ")-before != 2 {
		t.Errorf("long type: %v, %d scans", err, f.count("scan ")-before)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: "click", X: 10, Y: 20, Button: "right"}); err != nil || f.count("click 10,20,right") != 1 {
		t.Errorf("click: %v %v", err, f.calls)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: "move", X: 1, Y: 1}); !errors.Is(err, ErrNotSupported) {
		t.Errorf("move = %v, want ErrNotSupported", err)
	}
	for _, ev := range []InputEvent{
		{Kind: "key", Keys: "hyper+x"}, {Kind: "type", Keys: "é"}, {Kind: "click", Button: "back"}, {Kind: "wiggle"},
	} {
		if err := b.Input(ctx, "web", ev); err == nil {
			t.Errorf("%+v accepted", ev)
		}
	}
	if err := b.Input(ctx, "ghost", InputEvent{Kind: "key", Keys: "enter"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm = %v", err)
	}
	f.fail["scan"] = nil
}

func TestUTMSetupCopyAndProvision(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake guest is this machine and provision runs through /bin/sh")
	}
	b, _, _ := newTestUTM(t)
	ctx := context.Background()
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "f.txt"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.ToSlash(filepath.Join(t.TempDir(), "work"))
	marker := filepath.Join(t.TempDir(), "provisioned")
	spec := utmSpec(t, "web")
	// Create validates the target as a Linux guest path; the fake guest is this
	// machine, so repoint the saved record at a host directory afterwards.
	spec.Config.Mounts = []config.Mount{{Source: src, Target: "/work", Mode: config.MountCopy}}
	spec.Config.Provision = []config.Provision{{Run: "touch " + marker}}
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	rec0, dir0, err := b.load("web")
	if err != nil {
		t.Fatal(err)
	}
	rec0.Mounts[0].Target = filepath.ToSlash(target)
	if err := b.save(dir0, rec0); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(target, "f.txt")); err != nil || string(got) != "data" {
		t.Errorf("copied file %q, %v", got, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("provision step did not run: %v", err)
	}
	rec, _, _ := b.load("web")
	if !rec.Copied || !rec.Provisioned || rec.State != StateRunning {
		t.Errorf("record %+v", rec)
	}
	// A second boot does neither again.
	_ = b.Stop(ctx, "web")
	_ = os.Remove(marker)
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("provision ran on the second boot")
	}
}

func TestUTMSetupFailureStopsVM(t *testing.T) {
	b, f, _ := newTestUTM(t)
	ctx := context.Background()
	spec := utmSpec(t, "web")
	spec.Config.Provision = []config.Provision{{Run: "exit 3"}}
	_, _ = b.Create(ctx, spec)
	if err := b.Start(ctx, "web"); err == nil {
		t.Fatal("Start succeeded")
	}
	if f.vms["backroom-web"].status != utm.StatusStopped {
		t.Error("vm left running")
	}
	spec = utmSpec(t, "cp")
	spec.Config.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/x", Mode: config.MountCopy}}
	_, _ = b.Create(ctx, spec)
	if err := os.RemoveAll(spec.Config.Mounts[0].Source); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "cp"); err == nil {
		t.Fatal("Start with a missing copy source succeeded")
	}
}

func TestUTMListSorted(t *testing.T) {
	b, _, _ := newTestUTM(t)
	ctx := context.Background()
	if l, err := b.List(ctx); err != nil || len(l) != 0 {
		t.Fatalf("empty List = %v, %v", l, err)
	}
	for _, n := range []string{"zed", "alpha"} {
		if _, err := b.Create(ctx, utmSpec(t, n)); err != nil {
			t.Fatal(err)
		}
	}
	// A stray file is ignored; a directory without a record is listed as unknown.
	_ = os.WriteFile(filepath.Join(paths.UTM(b.home), "note"), nil, 0o600)
	_ = os.MkdirAll(filepath.Join(paths.UTM(b.home), "junk"), 0o700)
	l, err := b.List(ctx)
	if err != nil || len(l) != 3 || l[0].VM.Name != "alpha" || l[1].VM.Name != "junk" || l[1].State != StateUnknown || l[2].VM.Name != "zed" {
		t.Errorf("List = %+v, %v", l, err)
	}
}

func TestUTMErrorsSurface(t *testing.T) {
	ctx := context.Background()
	b, f, _ := newTestUTM(t)
	_, _ = b.Create(ctx, utmSpec(t, "web"))
	f.fail["list"] = errors.New("utm is down")
	if _, err := b.Status(ctx, "web"); err == nil {
		t.Error("Status hid the error")
	}
	if _, err := b.List(ctx); err == nil {
		t.Error("List hid the error")
	}
	if err := b.Delete(ctx, "web"); err == nil {
		t.Error("Delete hid the error")
	}
	delete(f.fail, "list")
	f.fail["delete"] = errors.New("busy")
	if err := b.Delete(ctx, "web"); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("Delete = %v", err)
	}
	delete(f.fail, "delete")
	_ = b.Start(ctx, "web")
	f.fail["capture"] = errors.New("no display")
	if _, err := b.Screenshot(ctx, "web"); err == nil {
		t.Error("Screenshot hid the error")
	}
	if err := b.Delete(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete ghost = %v", err)
	}
	if _, err := b.Status(ctx, "Bad_Name"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Status bad name = %v", err)
	}
	// A corrupt record is reported, not ignored.
	if err := os.WriteFile(filepath.Join(b.vmDir("web"), "vm.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Status(ctx, "web"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("Status of a corrupt record = %v", err)
	}
}

func TestDiskVirtualSize(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "d.raw")
	if err := os.WriteFile(raw, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := diskVirtualSize(raw, "raw"); err != nil || n != 4096 {
		t.Errorf("raw = %d, %v", n, err)
	}
	short := filepath.Join(dir, "short")
	_ = os.WriteFile(short, []byte("QFI"), 0o600)
	if _, err := diskVirtualSize(short, "qcow2"); err == nil {
		t.Error("short qcow2 accepted")
	}
	if _, err := diskVirtualSize(filepath.Join(dir, "none"), "qcow2"); err == nil {
		t.Error("missing disk accepted")
	}
}

func TestUTMArchAndDisplay(t *testing.T) {
	if a, err := utmArch("amd64"); err != nil || a != "x86_64" {
		t.Errorf("amd64 = %q, %v", a, err)
	}
	if _, err := utmArch("riscv"); err == nil {
		t.Error("riscv accepted")
	}
	if utmHostArch(&fakeUTMHost{arch: "amd64"}) != "amd64" || utmHostArch(&fakeUTMHost{arch: "arm64"}) != "arm64" {
		t.Error("host arch mapping")
	}
}

func TestSystemUTMHost(t *testing.T) {
	h := systemUTMHost{}
	p, err := h.FreePort()
	if err != nil || p == 0 {
		t.Fatalf("FreePort = %d, %v", p, err)
	}
	if !h.PortFree(p) {
		t.Error("a just-freed port is not free")
	}
	l, err := (&netListen{}).on(p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	if h.PortFree(p) {
		t.Error("a listening port reported free")
	}
	conn, err := h.DialAgent(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if h.Arch() != runtime.GOARCH {
		t.Error("Arch")
	}
}

// capFailFirst makes UTM fail a capture into any path under dir, like a
// sandboxed UTM that cannot write there.
type capFailFirst struct {
	*fakeUTM
	dir string
}

func (c capFailFirst) CaptureScreen(ctx context.Context, name, path string) error {
	if strings.HasPrefix(path, c.dir) {
		return errors.New("operation not permitted")
	}
	return c.fakeUTM.CaptureScreen(ctx, name, path)
}

func TestUTMScreenshotFallsBackToUTMContainer(t *testing.T) {
	ctx := context.Background()
	b, f, _ := newTestUTM(t)
	_, _ = b.Create(ctx, utmSpec(t, "web"))
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	fallback := t.TempDir()
	old := utmCaptureFallbackDir
	t.Cleanup(func() { utmCaptureFallbackDir = old })
	utmCaptureFallbackDir = func() string { return fallback }
	b.ctl = capFailFirst{f, b.vmDir("web")}
	png, err := b.Screenshot(ctx, "web")
	if err != nil || !bytes.HasPrefix(png, []byte("\x89PNG")) {
		t.Fatalf("Screenshot = %q, %v", png, err)
	}
	if left, _ := os.ReadDir(fallback); len(left) != 0 {
		t.Errorf("capture left behind: %v", left)
	}
	// Every target failing reports every error.
	utmCaptureFallbackDir = func() string { return filepath.Join(b.vmDir("web"), "x") }
	if _, err := b.Screenshot(ctx, "web"); err == nil || !strings.Contains(err.Error(), "operation not permitted") {
		t.Errorf("Screenshot = %v", err)
	}
}

// The default disk size is applied to every definition that omits
// resources.disk, so it must not make a raw image unusable; a size the user
// set is still refused.
func TestUTMRawImageDefaultDiskIsNoGrowth(t *testing.T) {
	ctx := context.Background()
	b, f, _ := newTestUTM(t)
	spec := utmSpec(t, "web")
	spec.ImagePath = utmImage(t, `{"schema":1,"arch":"arm64","disk":"disk.qcow2","disk_format":"raw"}`, 1<<30)
	spec.Config.Resources.Disk = config.DefaultDisk
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatalf("Create with the default disk on a raw image = %v", err)
	}
	if got := f.vms["backroom-web"].disk; got != 0 {
		t.Errorf("raw disk grown to %d MiB, want no growth", got)
	}

	spec.Config.Name = "big"
	spec.Config.Resources.Disk = config.DefaultDisk + config.GiB
	if _, err := b.Create(ctx, spec); !errors.Is(err, ErrNotSupported) {
		t.Errorf("Create with an explicit larger disk on a raw image = %v, want ErrNotSupported", err)
	}
	if f.vms["backroom-big"] != nil {
		t.Error("a vm was created in utm for the refused definition")
	}
}

// An interrupted `up` leaves backroom's directory for the VM without a record,
// and UTM an orphaned backroom-<name>.utm bundle it does not list. Neither may
// make the next create fail with "already exists".
func TestUTMCreateClearsLeftovers(t *testing.T) {
	ctx := context.Background()
	b, f, _ := newTestUTM(t)
	if err := os.MkdirAll(b.vmDir("web"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.vmDir("web"), "screen.png"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(utmDocumentsDir(), "backroom-web.utm")
	if err := os.MkdirAll(filepath.Join(bundle, "Data"), 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(utmDocumentsDir(), "backroom-other.utm")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Create(ctx, utmSpec(t, "web")); err != nil {
		t.Fatalf("Create over leftovers = %v", err)
	}
	if f.vms["backroom-web"] == nil {
		t.Error("no vm in utm")
	}
	if _, err := os.Stat(bundle); err == nil {
		t.Error("the orphaned UTM bundle was kept")
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another VM's bundle was touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(b.vmDir("web"), "screen.png")); err == nil {
		t.Error("the old state was kept")
	}
	// A VM that UTM lists is never replaced.
	if _, err := b.Create(ctx, utmSpec(t, "web")); !errors.Is(err, ErrExists) {
		t.Errorf("second Create = %v, want ErrExists", err)
	}
	if st, err := b.Status(ctx, "web"); err != nil || st.State != StateCreated {
		t.Errorf("the live VM was damaged: %+v, %v", st, err)
	}
}

// The leftover of an interrupted create (a state directory with no record, no VM
// in UTM) can be seen with status and ls and removed with down.
func TestUTMLeftoverDirectoryCanBeRemoved(t *testing.T) {
	ctx := context.Background()
	b, f, _ := newTestUTM(t)
	if err := os.MkdirAll(b.vmDir("web"), 0o700); err != nil {
		t.Fatal(err)
	}
	if st, err := b.Status(ctx, "web"); err != nil || st.State != StateUnknown || st.VM.Name != "web" {
		t.Errorf("Status = %+v, %v", st, err)
	}
	if l, err := b.List(ctx); err != nil || len(l) != 1 || l[0].State != StateUnknown || l[0].VM.Name != "web" {
		t.Errorf("List = %+v, %v", l, err)
	}
	if err := b.Delete(ctx, "web"); err != nil {
		t.Fatalf("Delete = %v", err)
	}
	if _, err := os.Stat(b.vmDir("web")); err == nil {
		t.Error("the leftover directory is still there")
	}
	if _, err := b.Status(ctx, "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Status after Delete = %v", err)
	}
	// A directory of a VM UTM does list is not a leftover: no record means no VM here.
	if _, err := b.Create(ctx, utmSpec(t, "live")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(b.vmDir("live"), "vm.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Status(ctx, "live"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Status of a listed vm without a record = %v, want ErrNotFound", err)
	}
	if err := b.Delete(ctx, "live"); !errors.Is(err, ErrNotFound) || f.vms["backroom-live"] == nil {
		t.Errorf("Delete removed or touched a listed vm: %v", err)
	}
	if _, err := os.Stat(b.vmDir("live")); err != nil {
		t.Errorf("the directory of a listed vm was removed: %v", err)
	}
}

// A guest whose agent does not answer must end a command with an error that
// names the port, in utmAgentAnswer, not block it.
func TestUTMSilentAgentEndsCommands(t *testing.T) {
	ctx := context.Background()
	b, _, host := newTestUTM(t)
	if _, err := b.Create(ctx, utmSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	old := utmAgentAnswer
	t.Cleanup(func() { utmAgentAnswer = old })
	utmAgentAnswer = 50 * time.Millisecond
	host.silent = true
	rec, _, _ := b.load("web")
	for name, run := range map[string]func() error{
		"Exec": func() error { _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"true"}}); return err },
		"ExecStream": func() error {
			_, err := b.ExecStream(ctx, "web", ExecRequest{Command: []string{"true"}}, io.Discard, io.Discard)
			return err
		},
		"Copy": func() error {
			return b.Copy(ctx, "web", CopyRequest{HostPath: filepath.Join(t.TempDir(), "x"), GuestPath: "/x"})
		},
	} {
		start := time.Now()
		err := run()
		if err == nil || !strings.Contains(err.Error(), "does not answer on 127.0.0.1:"+strconv.Itoa(rec.SerialPort)) {
			t.Errorf("%s = %v", name, err)
		}
		if time.Since(start) > 2*time.Second {
			t.Errorf("%s took %v", name, time.Since(start))
		}
	}
}

// capNoFile reports a capture as done without writing the file.
type capNoFile struct{ *fakeUTM }

func (capNoFile) CaptureScreen(context.Context, string, string) error { return nil }

// A capture UTM says it saved but that cannot be read is an error naming the file.
func TestUTMScreenshotUnreadableCapture(t *testing.T) {
	ctx := context.Background()
	b, f, _ := newTestUTM(t)
	_, _ = b.Create(ctx, utmSpec(t, "web"))
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	old := utmCaptureFallbackDir
	t.Cleanup(func() { utmCaptureFallbackDir = old })
	utmCaptureFallbackDir = func() string { return "" }
	b.ctl = capNoFile{f}
	if _, err := b.Screenshot(ctx, "web"); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Errorf("Screenshot = %v, want an unreadable-capture error", err)
	}
}

// A leftover that cannot be removed stops Create and Clone before they touch UTM.
func TestUTMLeftoverThatCannotBeRemoved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory mode bits do not block removal on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root can remove anything")
	}
	ctx := context.Background()
	b, f, _ := newTestUTM(t)
	if _, err := b.Create(ctx, utmSpec(t, "src")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web", "copy"} {
		sub := filepath.Join(b.vmDir(name), "sub")
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, "f"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(sub, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(sub, 0o700) })
	}
	if _, err := b.Create(ctx, utmSpec(t, "web")); err == nil || !strings.Contains(err.Error(), "leftover state") {
		t.Errorf("Create = %v", err)
	}
	if _, err := b.Clone(ctx, "src", "copy"); err == nil || !strings.Contains(err.Error(), "leftover state") {
		t.Errorf("Clone = %v", err)
	}
	if f.vms["backroom-web"] != nil || f.vms["backroom-copy"] != nil {
		t.Error("a VM was made in UTM despite the leftover")
	}
}

// The default library and capture directories are inside UTM's sandbox container.
func TestUTMDefaultDirectories(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	container := filepath.Join(home, "Library", "Containers", "com.utmapp.UTM", "Data")
	if got, want := utmDocumentsDir(), filepath.Join(container, "Documents"); got != want {
		t.Errorf("utmDocumentsDir = %q, want %q", got, want)
	}
	if got := utmCaptureFallbackDir(); got != "" {
		t.Errorf("without a container utmCaptureFallbackDir = %q, want empty", got)
	}
	if err := os.MkdirAll(container, 0o700); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(container, "tmp")
	if got := utmCaptureFallbackDir(); got != want {
		t.Errorf("utmCaptureFallbackDir = %q, want %q", got, want)
	}
	if st, err := os.Stat(want); err != nil || !st.IsDir() {
		t.Errorf("the capture directory was not made: %v", err)
	}
}

// UTM 5 can keep listing a VM whose package was deleted (a ghost). It is not a
// VM to refuse the name for: it is deleted through UTM when UTM allows, and
// named in the error when it does not. A listed VM with its package is never
// touched.
func TestUTMGhostEntry(t *testing.T) {
	ctx := context.Background()
	t.Run("deleted and reused", func(t *testing.T) {
		b, f, _ := newTestUTM(t)
		f.vms["backroom-web"] = &fakeUTMVM{status: utm.StatusStopped, bundle: filepath.Join(t.TempDir(), "gone.utm")}
		if _, err := b.Create(ctx, utmSpec(t, "web")); err != nil {
			t.Fatalf("Create over a ghost = %v", err)
		}
		if f.vms["backroom-web"].bundle != "" || f.vms["backroom-web"].m.Name != "backroom-web" {
			t.Errorf("the ghost was not replaced: %+v", f.vms["backroom-web"])
		}
	})
	t.Run("utm refuses to delete it", func(t *testing.T) {
		b, f, _ := newTestUTM(t)
		gone := filepath.Join(t.TempDir(), "backroom-web.utm")
		f.vms["backroom-web"] = &fakeUTMVM{status: utm.StatusStopped, bundle: gone}
		f.fail["delete"] = errors.New("its files are gone")
		_, err := b.Create(ctx, utmSpec(t, "web"))
		if !errors.Is(err, ErrExists) || !strings.Contains(err.Error(), "ghost entry") || !strings.Contains(err.Error(), gone) || !strings.Contains(err.Error(), "its files are gone") {
			t.Errorf("Create = %v", err)
		}
		if _, err := os.Stat(b.vmDir("web")); err == nil {
			t.Error("state left behind")
		}
	})
	t.Run("a listed vm with its package is kept", func(t *testing.T) {
		b, f, _ := newTestUTM(t)
		pkg := filepath.Join(t.TempDir(), "backroom-web.utm")
		if err := os.MkdirAll(pkg, 0o700); err != nil {
			t.Fatal(err)
		}
		f.vms["backroom-web"] = &fakeUTMVM{status: utm.StatusStopped, bundle: pkg}
		if _, err := b.Create(ctx, utmSpec(t, "web")); !errors.Is(err, ErrExists) || strings.Contains(err.Error(), "ghost") {
			t.Errorf("Create = %v", err)
		}
		if f.vms["backroom-web"] == nil {
			t.Error("a live VM was deleted")
		}
	})
	t.Run("no path reported", func(t *testing.T) {
		b, f, _ := newTestUTM(t)
		f.vms["backroom-web"] = &fakeUTMVM{status: utm.StatusStopped}
		if _, err := b.Create(ctx, utmSpec(t, "web")); !errors.Is(err, ErrExists) {
			t.Errorf("Create = %v", err)
		}
		if f.vms["backroom-web"] == nil {
			t.Error("a VM with an unknown package was deleted")
		}
	})
}

// An agent that answers once and then goes quiet (a guest that reboots or
// restarts its agent after boot) must not make `up` report success.
func TestUTMUpWaitsForAStableAgent(t *testing.T) {
	ctx := context.Background()
	b, _, host := newTestUTM(t)
	if _, err := b.Create(ctx, utmSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvBootTimeout, "300ms")
	host.answers = 1 // the first ping is answered, every later one is not
	err := b.Start(ctx, "web")
	if err == nil || !strings.Contains(err.Error(), "answered, then stopped answering") {
		t.Fatalf("Start = %v", err)
	}
	if st, _ := b.Status(ctx, "web"); st.State == StateRunning {
		t.Errorf("the VM is reported running: %+v", st)
	}
	// An agent that keeps answering passes.
	host.answers, host.silent = 0, false
	if err := b.Start(ctx, "web"); err != nil {
		t.Errorf("Start with a steady agent = %v", err)
	}
}

// Pause and Resume are not supported by the utm driver: a caller must get
// ErrNotSupported, not a silent no-op.
func TestUTMPauseResumeNotSupported(t *testing.T) {
	b, _, _ := newTestUTM(t)
	ctx := context.Background()
	if err := b.Pause(ctx, "web"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("Pause = %v, want ErrNotSupported", err)
	}
	if err := b.Resume(ctx, "web"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("Resume = %v, want ErrNotSupported", err)
	}
}
