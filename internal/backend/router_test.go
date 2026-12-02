package backend

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/remote"
)

// fake is a Backend that knows a fixed set of VMs and records Create calls.
type fake struct {
	stub
	vms     map[string]bool
	created []string
	listErr error
}

func newFake(name string, vms ...string) *fake {
	f := &fake{stub: stub{name: name}, vms: map[string]bool{}}
	for _, v := range vms {
		f.vms[v] = true
	}
	return f
}

func (f *fake) Create(_ context.Context, spec CreateSpec) (VM, error) {
	f.created = append(f.created, spec.Config.Name)
	f.vms[spec.Config.Name] = true
	return VM{ID: spec.Config.Name, Name: spec.Config.Name}, nil
}

func (f *fake) Status(_ context.Context, id string) (Status, error) {
	if !f.vms[id] {
		return Status{}, ErrNotFound
	}
	return Status{VM: VM{ID: id, Name: id}, State: StateRunning}, nil
}

func (f *fake) List(context.Context) ([]Status, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []Status
	for id := range f.vms {
		out = append(out, Status{VM: VM{ID: id, Name: id}, State: StateRunning})
	}
	return out, nil
}

func (f *fake) Start(_ context.Context, id string) error {
	f.created = append(f.created, "start:"+id)
	return nil
}
func (f *fake) Stop(context.Context, string) error { return nil }
func (f *fake) Delete(_ context.Context, id string) error {
	delete(f.vms, id)
	return nil
}
func (f *fake) Exec(context.Context, string, ExecRequest) (ExecResult, error) {
	return ExecResult{Stdout: []byte(f.name)}, nil
}
func (f *fake) ExecStream(_ context.Context, _ string, _ ExecRequest, stdout, _ io.Writer) (int, error) {
	_, _ = stdout.Write([]byte(f.name))
	return 0, nil
}
func (f *fake) Copy(context.Context, string, CopyRequest) error { return nil }
func (f *fake) Snapshot(context.Context, string, string) (Snapshot, error) {
	return Snapshot{ID: f.name}, nil
}
func (f *fake) Snapshots(context.Context, string) ([]Snapshot, error) {
	return []Snapshot{{ID: f.name}}, nil
}
func (f *fake) Restore(context.Context, string, string) error        { return nil }
func (f *fake) DeleteSnapshot(context.Context, string, string) error { return nil }
func (f *fake) Clone(_ context.Context, _, name string) (VM, error)  { return VM{ID: name}, nil }
func (f *fake) Screenshot(context.Context, string) ([]byte, error)   { return []byte(f.name), nil }
func (f *fake) Input(context.Context, string, InputEvent) error      { return nil }

// pauseFake records Pause and Resume and fails them on demand.
type pauseFake struct {
	*fake
	calls []string
	err   error
}

func (f *pauseFake) Pause(_ context.Context, id string) error {
	f.calls = append(f.calls, "pause:"+id)
	return f.err
}
func (f *pauseFake) Resume(_ context.Context, id string) error {
	f.calls = append(f.calls, "resume:"+id)
	return f.err
}

// saveFake is a driver that can save a VM to disk.
type saveFake struct {
	*fake
	saved []string
	err   error
}

func (f *saveFake) SaveState(_ context.Context, id string) error {
	f.saved = append(f.saved, id)
	return f.err
}

func TestRouterSaveStateForwardsToOwnerAndRefusesDriversWithoutIt(t *testing.T) {
	ctx := context.Background()
	vz := &saveFake{fake: newFake("vz", "mac")}
	q := newFake("qemu", "win") // does not implement StateSaver
	r := newTestRouter(t, vz, q)
	if err := r.SaveState(ctx, "mac"); err != nil || len(vz.saved) != 1 || vz.saved[0] != "mac" {
		t.Fatalf("forward: %v %v", err, vz.saved)
	}
	err := r.SaveState(ctx, "win")
	if !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "qemu driver") {
		t.Errorf("driver without saving: %v", err)
	}
	if err := r.SaveState(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm: %v", err)
	}
	vz.err = errors.New("disk full")
	if err := r.SaveState(ctx, "mac"); err == nil || err.Error() != "disk full" {
		t.Errorf("driver error: %v", err)
	}
}

func newTestRouter(t *testing.T, vz, q Backend) *Router {
	t.Helper()
	r, err := NewRouter("vz", map[string]Factory{
		"vz":   func() (Backend, error) { return vz, nil },
		"qemu": func() (Backend, error) { return q, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRouterCreateSelectsBackend(t *testing.T) {
	ctx := context.Background()
	vz, q := newFake("vz"), newFake("qemu")
	r := newTestRouter(t, vz, q)

	if _, err := r.Create(ctx, CreateSpec{Config: config.Config{Name: "mac"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Create(ctx, CreateSpec{Config: config.Config{Name: "win", Backend: "qemu"}}); err != nil {
		t.Fatal(err)
	}
	if len(vz.created) != 1 || vz.created[0] != "mac" || len(q.created) != 1 || q.created[0] != "win" {
		t.Fatalf("created: vz=%v qemu=%v", vz.created, q.created)
	}
	if _, err := r.Create(ctx, CreateSpec{Config: config.Config{Name: "x", Backend: "hyperv"}}); err == nil {
		t.Error("an unavailable backend must be rejected")
	}
	if r.Name() != "router" {
		t.Errorf("Name = %q", r.Name())
	}
}

func TestRouterForwardsToOwner(t *testing.T) {
	ctx := context.Background()
	vz, q := newFake("vz", "mac"), newFake("qemu", "win")
	r := newTestRouter(t, vz, q)

	st, err := r.Status(ctx, "win")
	if err != nil || st.VM.Name != "win" {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	if res, err := r.Exec(ctx, "win", ExecRequest{}); err != nil || string(res.Stdout) != "qemu" {
		t.Errorf("Exec = %+v, %v", res, err)
	}
	if res, err := r.Exec(ctx, "mac", ExecRequest{}); err != nil || string(res.Stdout) != "vz" {
		t.Errorf("Exec = %+v, %v", res, err)
	}
	var streamed strings.Builder
	if code, err := r.ExecStream(ctx, "win", ExecRequest{}, &streamed, nil); err != nil || code != 0 || streamed.String() != "qemu" {
		t.Errorf("ExecStream = %d %q, %v", code, streamed.String(), err)
	}
	if _, err := r.ExecStream(ctx, "ghost", ExecRequest{}, nil, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("ExecStream unknown vm: %v", err)
	}
	if png, err := r.Screenshot(ctx, "win"); err != nil || string(png) != "qemu" {
		t.Errorf("Screenshot = %q, %v", png, err)
	}
	if err := r.Start(ctx, "win"); err != nil || len(q.created) != 1 {
		t.Errorf("Start: %v %v", err, q.created)
	}
	if err := r.Stop(ctx, "win"); err != nil {
		t.Error(err)
	}
	if err := r.Copy(ctx, "win", CopyRequest{}); err != nil {
		t.Error(err)
	}
	if s, err := r.Snapshot(ctx, "win", "s"); err != nil || s.ID != "qemu" {
		t.Errorf("Snapshot = %+v, %v", s, err)
	}
	if ss, err := r.Snapshots(ctx, "win"); err != nil || len(ss) != 1 || ss[0].ID != "qemu" {
		t.Errorf("Snapshots = %+v, %v", ss, err)
	}
	if err := r.Restore(ctx, "win", "s"); err != nil {
		t.Error(err)
	}
	if err := r.DeleteSnapshot(ctx, "win", "s"); err != nil {
		t.Error(err)
	}
	if vm, err := r.Clone(ctx, "win", "c"); err != nil || vm.ID != "c" {
		t.Errorf("Clone = %+v, %v", vm, err)
	}
	if err := r.Input(ctx, "win", InputEvent{}); err != nil {
		t.Error(err)
	}
	if err := r.Delete(ctx, "win"); err != nil || q.vms["win"] {
		t.Errorf("Delete: %v", err)
	}
	if _, err := r.Status(ctx, "win"); !errors.Is(err, ErrNotFound) {
		t.Errorf("after delete err = %v", err)
	}
}

func TestRouterOwnerErrors(t *testing.T) {
	ctx := context.Background()
	// A stub default (the vz scaffold) must not mask the real driver's ErrNotFound.
	r := newTestRouter(t, stub{name: "vz"}, newFake("qemu"))
	if _, err := r.Status(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
	// With only stubs the answer stays ErrNotImplemented.
	r = newTestRouter(t, stub{name: "vz"}, stub{name: "qemu"})
	if err := r.Start(ctx, "nope"); !errors.Is(err, ErrNotImplemented) {
		t.Errorf("err = %v, want ErrNotImplemented", err)
	}
	// A hard failure is surfaced, not swallowed.
	boom := errors.New("boom")
	r = newTestRouter(t, newFake("vz"), errBackend{stub{name: "qemu"}, boom})
	if _, err := r.Status(ctx, "x"); !errors.Is(err, boom) {
		t.Errorf("err = %v, want boom", err)
	}
	// A factory failure is surfaced too.
	r, err := NewRouter("vz", map[string]Factory{"vz": func() (Backend, error) { return nil, boom }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Status(ctx, "x"); !errors.Is(err, boom) {
		t.Errorf("err = %v, want boom", err)
	}
	if _, err := r.List(ctx); !errors.Is(err, boom) {
		t.Errorf("List err = %v, want boom", err)
	}
	if _, err := NewRouter("hyperv", map[string]Factory{}); err == nil {
		t.Error("an unregistered default must be rejected")
	}
	// Every verb forwarded to an owner reports a failed owner lookup.
	if _, err := r.Snapshot(ctx, "x", "s"); !errors.Is(err, boom) {
		t.Errorf("Snapshot err = %v", err)
	}
	if _, err := r.Snapshots(ctx, "x"); !errors.Is(err, boom) {
		t.Errorf("Snapshots err = %v", err)
	}
	if err := r.Restore(ctx, "x", "s"); !errors.Is(err, boom) {
		t.Errorf("Restore err = %v", err)
	}
	if err := r.DeleteSnapshot(ctx, "x", "s"); !errors.Is(err, boom) {
		t.Errorf("DeleteSnapshot err = %v", err)
	}
	if _, err := r.Clone(ctx, "x", "c"); !errors.Is(err, boom) {
		t.Errorf("Clone err = %v", err)
	}
	if err := r.Stop(ctx, "x"); !errors.Is(err, boom) {
		t.Errorf("Stop err = %v", err)
	}
}

type errBackend struct {
	stub
	err error
}

func (e errBackend) Status(context.Context, string) (Status, error) { return Status{}, e.err }

func TestRouterList(t *testing.T) {
	ctx := context.Background()
	r := newTestRouter(t, newFake("vz", "mac", "zed"), newFake("qemu", "win"))
	got, err := r.List(ctx)
	if err != nil || len(got) != 3 || got[0].VM.Name != "mac" || got[1].VM.Name != "win" || got[2].VM.Name != "zed" {
		t.Fatalf("List = %+v, %v", got, err)
	}

	// A stub driver contributes nothing but does not fail the listing.
	r = newTestRouter(t, stub{name: "vz"}, newFake("qemu", "win"))
	if got, err := r.List(ctx); err != nil || len(got) != 1 {
		t.Fatalf("List = %+v, %v", got, err)
	}
	r = newTestRouter(t, stub{name: "vz"}, stub{name: "qemu"})
	if _, err := r.List(ctx); !errors.Is(err, ErrNotImplemented) {
		t.Errorf("List err = %v", err)
	}
	bad := newFake("qemu")
	bad.listErr = errors.New("list failed")
	r = newTestRouter(t, newFake("vz"), bad)
	if _, err := r.List(ctx); err == nil {
		t.Error("a real list failure must be reported")
	}
}

func TestRoutedUsesPlatformDefault(t *testing.T) {
	t.Setenv("BACKROOM_HOME", t.TempDir())
	b, err := Routed()
	if errors.Is(err, ErrUnsupportedPlatform) {
		t.Skip("no backend on this platform")
	}
	if err != nil {
		t.Fatal(err)
	}
	r, ok := b.(*Router)
	if !ok {
		t.Fatalf("Routed returned %T", b)
	}
	def, _ := Default()
	if r.def != def.Name() {
		t.Errorf("default = %q, want %q", r.def, def.Name())
	}
	if _, err := r.Create(context.Background(), CreateSpec{Config: config.Config{Name: "x", Backend: "no-such"}}); err == nil {
		t.Error("an unknown backend must be rejected")
	}
}

type pullFake struct {
	*fake
	ref  string
	opts PullOptions
}

func (p *pullFake) PullImage(_ context.Context, ref string, opts PullOptions) error {
	p.ref, p.opts = ref, opts
	return nil
}

func TestRouterPullImageForwardsToDefault(t *testing.T) {
	vz := &pullFake{fake: newFake("vz")}
	var b Backend = newTestRouter(t, vz, newFake("qemu"))
	p, ok := b.(ImagePuller)
	if !ok {
		t.Fatal("router must expose ImagePuller")
	}
	if err := p.PullImage(context.Background(), "macos:latest", PullOptions{Source: "x.ipsw"}); err != nil {
		t.Fatal(err)
	}
	if vz.ref != "macos:latest" || vz.opts.Source != "x.ipsw" {
		t.Errorf("not forwarded: %q %+v", vz.ref, vz.opts)
	}
}

func TestRouterPullImageWithoutPuller(t *testing.T) {
	r := newTestRouter(t, newFake("vz"), &pullFake{fake: newFake("qemu")})
	err := r.PullImage(context.Background(), "macos:latest", PullOptions{})
	if !errors.Is(err, ErrNotImplemented) {
		t.Errorf("err = %v, want ErrNotImplemented", err)
	}
}

// gracefulFake is a fake whose driver can shut guests down cleanly.
type gracefulFake struct {
	*fake
	graces []time.Duration
}

func (g *gracefulFake) StopGraceful(_ context.Context, _ string, grace time.Duration) error {
	g.graces = append(g.graces, grace)
	return nil
}

func TestRouterStopGraceful(t *testing.T) {
	ctx := context.Background()
	vz := &gracefulFake{fake: newFake("vz", "mac")}
	q := newFake("qemu", "win")
	r := newTestRouter(t, vz, q)

	if err := r.StopGraceful(ctx, "mac", 7*time.Second); err != nil || len(vz.graces) != 1 || vz.graces[0] != 7*time.Second {
		t.Errorf("graceful driver: graces=%v err=%v", vz.graces, err)
	}
	// A driver without clean shutdown fails instead of ignoring the setting.
	err := r.StopGraceful(ctx, "win", time.Second)
	if !errors.Is(err, ErrNotImplemented) || !strings.Contains(err.Error(), "qemu") {
		t.Errorf("driver without support: %v", err)
	}
	if err := r.StopGraceful(ctx, "ghost", time.Second); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm: %v", err)
	}
}

func TestRouterPauseAndResumeForwardToOwner(t *testing.T) {
	ctx := context.Background()
	vz := &pauseFake{fake: newFake("vz", "mac")}
	q := &pauseFake{fake: newFake("qemu", "win")}
	r := newTestRouter(t, vz, q)
	if err := r.Pause(ctx, "win"); err != nil {
		t.Fatal(err)
	}
	if err := r.Resume(ctx, "win"); err != nil {
		t.Fatal(err)
	}
	if err := r.Pause(ctx, "mac"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(q.calls, ","); got != "pause:win,resume:win" {
		t.Errorf("qemu calls = %s", got)
	}
	if got := strings.Join(vz.calls, ","); got != "pause:mac" {
		t.Errorf("vz calls = %s", got)
	}
	if err := r.Pause(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm: %v", err)
	}
	if err := r.Resume(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm: %v", err)
	}
	q.err = ErrNotSupported
	if err := r.Pause(ctx, "win"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("driver error must pass through: %v", err)
	}
}

func TestStubPauseIsNotImplemented(t *testing.T) {
	s := NewStub("x")
	for _, err := range []error{s.Pause(context.Background(), "a"), s.Resume(context.Background(), "a")} {
		if !errors.Is(err, ErrNotImplemented) {
			t.Errorf("stub: %v", err)
		}
	}
}

// remoteFake is a fake that also reaps, standing in for a remote driver.
type remoteFake struct {
	*fake
	statusErr error
	reaped    []Reaped
	reapErr   error
	lastOpts  ReapOptions
}

func (r *remoteFake) Status(ctx context.Context, id string) (Status, error) {
	if r.statusErr != nil {
		return Status{}, r.statusErr
	}
	return r.fake.Status(ctx, id)
}

func (r *remoteFake) Reap(_ context.Context, opts ReapOptions) ([]Reaped, error) {
	r.lastOpts = opts
	return r.reaped, r.reapErr
}

func remoteRouter(t *testing.T, local Backend, rem Backend) (*Router, *[]string) {
	t.Helper()
	r, err := NewRouter("vz", map[string]Factory{
		"vz":      func() (Backend, error) { return newFake("vz"), nil },
		"qemu":    func() (Backend, error) { return local, nil },
		"libvirt": func() (Backend, error) { return rem, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	r.MarkRemote("libvirt", "nope", "vz")
	var warns []string
	r.OnWarn = func(s string) { warns = append(warns, s) }
	return r, &warns
}

func TestRouterAsksRemoteDriversLast(t *testing.T) {
	r, _ := remoteRouter(t, newFake("qemu", "local"), newFake("libvirt", "lab"))
	if got := strings.Join(r.order, ","); got != "vz,qemu,libvirt" {
		t.Fatalf("order = %s", got)
	}
	// "libvirt" sorts before "qemu"; a local VM must be found without asking it.
	broken := &remoteFake{fake: newFake("libvirt"), statusErr: errors.New("lab down")}
	r, _ = remoteRouter(t, newFake("qemu", "local"), broken)
	if st, err := r.Status(context.Background(), "local"); err != nil || st.VM.ID != "local" {
		t.Errorf("local VM with the lab down = %+v, %v", st, err)
	}
}

func TestRouterRemoteErrorOnlyWhenNothingFoundIt(t *testing.T) {
	broken := &remoteFake{fake: newFake("libvirt"), statusErr: errors.New("lab down")}
	r, _ := remoteRouter(t, newFake("qemu"), broken)
	_, err := r.Status(context.Background(), "ghost")
	if err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "libvirt: lab down") {
		t.Errorf("an unreachable lab must not look like not-found: %v", err)
	}
	// A factory that fails (bad settings) behaves the same.
	r2, err := NewRouter("vz", map[string]Factory{
		"vz":      func() (Backend, error) { return newFake("vz"), nil },
		"libvirt": func() (Backend, error) { return nil, errors.New("BACKROOM_LIBVIRT_URI is invalid") },
	})
	if err != nil {
		t.Fatal(err)
	}
	r2.MarkRemote("libvirt")
	if _, err := r2.Status(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Errorf("factory failure = %v", err)
	}
	// Found in the lab.
	r3, _ := remoteRouter(t, newFake("qemu"), newFake("libvirt", "lab"))
	if _, err := r3.Status(context.Background(), "lab"); err != nil {
		t.Errorf("lab VM = %v", err)
	}
	// A real not-found everywhere stays not-found.
	if _, err := r3.Status(context.Background(), "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ghost = %v", err)
	}
}

func TestRouterListSkipsFailingRemote(t *testing.T) {
	broken := &remoteFake{fake: newFake("libvirt")}
	broken.listErr = errors.New("lab down")
	r, warns := remoteRouter(t, newFake("qemu", "local"), broken)
	got, err := r.List(context.Background())
	if err != nil || len(got) != 1 || got[0].VM.Name != "local" {
		t.Fatalf("List = %+v, %v", got, err)
	}
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "lab down") {
		t.Errorf("warnings = %v", *warns)
	}
	// With no OnWarn the failure is still skipped.
	r.OnWarn = nil
	if _, err := r.List(context.Background()); err != nil {
		t.Errorf("List without a warning sink = %v", err)
	}
	// A failing local driver still fails the list.
	bad := newFake("qemu")
	bad.listErr = errors.New("disk")
	r2, _ := remoteRouter(t, bad, newFake("libvirt"))
	if _, err := r2.List(context.Background()); err == nil {
		t.Error("a local list failure must surface")
	}
}

func TestRouterReap(t *testing.T) {
	rem := &remoteFake{fake: newFake("libvirt"), reaped: []Reaped{{Driver: "libvirt", Name: "old", Deleted: true}}}
	r, _ := remoteRouter(t, newFake("qemu"), rem)
	got, err := r.Reap(context.Background(), ReapOptions{DryRun: true, Owner: "ann"})
	if err != nil || len(got) != 1 || got[0].Name != "old" || !rem.lastOpts.DryRun || rem.lastOpts.Owner != "ann" {
		t.Errorf("Reap = %+v, %v (opts %+v)", got, err, rem.lastOpts)
	}
	rem.reapErr = errors.New("api down")
	got, err = r.Reap(context.Background(), ReapOptions{})
	if err == nil || !strings.Contains(err.Error(), "libvirt: api down") || len(got) != 1 {
		t.Errorf("Reap with a failing driver = %+v, %v", got, err)
	}
	// Nothing remote configured.
	none, err := NewRouter("vz", map[string]Factory{"vz": func() (Backend, error) { return newFake("vz"), nil }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := none.Reap(context.Background(), ReapOptions{}); !errors.Is(err, ErrNotImplemented) {
		t.Errorf("no remote drivers = %v", err)
	}
	// A remote driver that cannot be built is reported.
	broken, err := NewRouter("vz", map[string]Factory{
		"vz":      func() (Backend, error) { return newFake("vz"), nil },
		"libvirt": func() (Backend, error) { return nil, errors.New("bad settings") },
	})
	if err != nil {
		t.Fatal(err)
	}
	broken.MarkRemote("libvirt")
	if _, err := broken.Reap(context.Background(), ReapOptions{}); err == nil || !strings.Contains(err.Error(), "bad settings") {
		t.Errorf("unbuildable remote = %v", err)
	}
	// A remote driver without Reap is skipped.
	plain, err := NewRouter("vz", map[string]Factory{
		"vz":      func() (Backend, error) { return newFake("vz"), nil },
		"libvirt": func() (Backend, error) { return newFake("libvirt"), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	plain.MarkRemote("libvirt")
	if _, err := plain.Reap(context.Background(), ReapOptions{}); !errors.Is(err, ErrNotImplemented) {
		t.Errorf("no Reaper = %v", err)
	}
}

func TestRemoteDriversFromEnvironment(t *testing.T) {
	env := map[string]string{}
	src := remote.Source{Getenv: func(k string) string { return env[k] }, Now: time.Now}
	if got := remoteDrivers(src); len(got) != 0 {
		t.Fatalf("unconfigured hosts offer %d drivers", len(got))
	}
	env["BACKROOM_PROXMOX_URL"] = "https://pve:8006"
	got := remoteDrivers(src)
	if len(got) != 1 {
		t.Fatalf("drivers = %v", got)
	}
	if _, err := got["proxmox"](); err == nil || !strings.Contains(err.Error(), "BACKROOM_PROXMOX_TOKEN_ID") {
		t.Errorf("an incomplete kind must explain itself: %v", err)
	}
	env["BACKROOM_PROXMOX_TOKEN_ID"] = "u@pve!t"
	env["BACKROOM_PROXMOX_TOKEN_SECRET"] = "x"
	env["BACKROOM_PROXMOX_NODE"] = "n"
	env["BACKROOM_PROXMOX_STORAGE"] = "s"
	t.Setenv("BACKROOM_HOME", t.TempDir())
	nb, err := remoteDrivers(src)["proxmox"]()
	if err != nil {
		t.Fatalf("an ownerless profile must still build for reap and doctor: %v", err)
	}
	if _, err := nb.List(t.Context()); err == nil || !strings.Contains(err.Error(), "BACKROOM_REMOTE_OWNER") {
		t.Errorf("an ownerless backend must refuse to list: %v", err)
	}
	env["BACKROOM_REMOTE_OWNER"] = "ci-1"
	t.Setenv("BACKROOM_HOME", t.TempDir())
	b, err := remoteDrivers(src)["proxmox"]()
	if err != nil || b.Name() != "proxmox" {
		t.Fatalf("proxmox = %v, %v", b, err)
	}
	env["BACKROOM_LIBVIRT_URI"] = "qemu+ssh://root@kvm/system"
	b, err = remoteDrivers(src)["libvirt"]()
	if err != nil || b.Name() != "libvirt" {
		t.Fatalf("libvirt = %v, %v", b, err)
	}
	if _, err := openRemote(remote.Profile{Kind: "bogus"}, src); err == nil {
		t.Error("an unknown kind should fail")
	}
}

func TestRoutedOffersConfiguredRemoteDrivers(t *testing.T) {
	t.Setenv("BACKROOM_HOME", t.TempDir())
	t.Setenv(remote.EnvCredentials, "")
	for _, k := range []string{"BACKROOM_PROXMOX_URL", "BACKROOM_LIBVIRT_URI"} {
		t.Setenv(k, "")
	}
	b, err := Routed()
	if err != nil {
		t.Fatal(err)
	}
	r := b.(*Router)
	if len(r.remote) != 0 {
		t.Fatalf("unconfigured hosts must not offer remote drivers: %v", r.remote)
	}
	t.Setenv("BACKROOM_LIBVIRT_URI", "qemu:///session")
	b, err = Routed()
	if err != nil {
		t.Fatal(err)
	}
	r = b.(*Router)
	if !r.remote["libvirt"] || r.order[len(r.order)-1] != "libvirt" || r.OnWarn == nil {
		t.Fatalf("remote = %v, order = %v", r.remote, r.order)
	}
	// The warning sink writes a line to stderr.
	r.OnWarn("lab down")
	// A definition that names it resolves to the remote driver.
	if got, err := r.get("libvirt"); err != nil || got.Name() != "libvirt" {
		t.Errorf("get = %v, %v", got, err)
	}
}

type reconcileFake struct {
	*fake
	got []string
	err error
}

func (r *reconcileFake) Reconcile(_ context.Context, id string) error {
	r.got = append(r.got, id)
	return r.err
}

func TestRouterReconcileGoesToTheOwningDriver(t *testing.T) {
	local := newFake("qemu", "box")
	rem := &reconcileFake{fake: newFake("libvirt", "lab"), err: nil}
	r, _ := remoteRouter(t, local, &remoteFake{fake: rem.fake})
	// A driver without the hook has nothing to restore.
	if err := r.Reconcile(context.Background(), "box"); err != nil {
		t.Errorf("driver without Reconcile = %v", err)
	}
	r2, _ := remoteRouter(t, local, struct {
		Backend
		Reconciler
	}{rem, rem})
	if err := r2.Reconcile(context.Background(), "lab"); err != nil || len(rem.got) != 1 || rem.got[0] != "lab" {
		t.Errorf("Reconcile = %v, calls %v", err, rem.got)
	}
	if err := r2.Reconcile(context.Background(), "nowhere"); err == nil {
		t.Error("an unknown VM must fail")
	}
}

func TestRouterCanSaveStateAsksTheOwningDriverWithoutSaving(t *testing.T) {
	ctx := context.Background()
	vz := &saveFake{fake: newFake("vz", "mac")}
	q := newFake("qemu", "win")
	r := newTestRouter(t, vz, q)
	if err := r.CanSaveState(ctx, "mac"); err != nil || len(vz.saved) != 0 {
		t.Fatalf("saving driver: %v saved=%v", err, vz.saved)
	}
	if err := r.CanSaveState(ctx, "win"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("driver without saving: %v", err)
	}
	if err := r.CanSaveState(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm: %v", err)
	}
}
