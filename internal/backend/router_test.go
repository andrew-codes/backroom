package backend

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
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
