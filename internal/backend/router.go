package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/remote"
)

// Factory builds a driver on first use.
type Factory func() (Backend, error)

// Router fronts several drivers so one guest can use a different backend than
// another on the same host, for example vz for a macOS guest and qemu for a
// Windows guest on a Mac. Create picks the driver named by the definition's
// backend field (or the platform default); every other operation finds the
// driver that owns the VM by asking each in turn.
type Router struct {
	def       string
	order     []string // default first, then local drivers by name, then remote drivers by name
	factories map[string]Factory
	built     map[string]Backend
	remote    map[string]bool
	// OnWarn, when set, receives a line for each remote driver that could not
	// be listed, so one unreachable hypervisor does not hide the local guests.
	OnWarn func(string)
}

var (
	_ Backend     = (*Router)(nil)
	_ ImagePuller = (*Router)(nil)

	_ GracefulStopper = (*Router)(nil)
	_ Reconciler      = (*Router)(nil)

	_ StartPreflighter = (*Router)(nil)
	_ StateSaver       = (*Router)(nil)
	_ StateSaveChecker = (*Router)(nil)
	_ Reaper           = (*Router)(nil)
)

// NewRouter returns a Router over the named drivers. def must be a key of
// factories; it is used when a definition does not choose a backend.
func NewRouter(def string, factories map[string]Factory) (*Router, error) {
	if _, ok := factories[def]; !ok {
		return nil, fmt.Errorf("default backend %q is not registered", def)
	}
	order := []string{def}
	var rest []string
	for name := range factories {
		if name != def {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	return &Router{def: def, order: append(order, rest...), factories: factories, built: map[string]Backend{}, remote: map[string]bool{}}, nil
}

// MarkRemote declares that the named drivers reach a hypervisor over the
// network. They are asked last, so a local guest never waits on a lab host, and
// an error from one cannot hide a guest a local driver owns.
func (r *Router) MarkRemote(names ...string) {
	for _, n := range names {
		if _, ok := r.factories[n]; ok && n != r.def {
			r.remote[n] = true
		}
	}
	sort.SliceStable(r.order[1:], func(i, j int) bool {
		a, b := r.order[1+i], r.order[1+j]
		if r.remote[a] != r.remote[b] {
			return !r.remote[a]
		}
		return a < b
	})
}

// extraDrivers are drivers a platform registers from its own files (firecracker
// on Linux), so adding one does not touch optionalDrivers.
var extraDrivers = map[string]Factory{}

// Routed returns a Router over the drivers of this host: the platform default
// plus any optional driver (macOS offers qemu next to vz). It is what the CLI
// uses, so a definition's backend field is honoured or rejected everywhere.
func Routed() (Backend, error) {
	def, err := Default()
	if err != nil {
		return nil, err
	}
	extra := map[string]Factory{}
	for name, f := range optionalDrivers() {
		extra[name] = f
	}
	for name, f := range desktopDrivers() {
		extra[name] = f
	}
	for name, f := range extraDrivers {
		extra[name] = f
	}
	factories := map[string]Factory{def.Name(): func() (Backend, error) { return def, nil }}
	for name, f := range extra {
		if name != def.Name() {
			factories[name] = f
		}
	}
	remoteNames := []string{}
	for name, f := range remoteDrivers(remote.SystemSource()) {
		factories[name] = f
		remoteNames = append(remoteNames, name)
	}
	r, err := NewRouter(def.Name(), factories)
	if err != nil {
		return nil, err
	}
	r.MarkRemote(remoteNames...)
	r.OnWarn = func(msg string) { fmt.Fprintln(os.Stderr, "warning: "+msg) }
	return r, nil
}

// Name is "router"; the drivers behind it have their own names.
func (r *Router) Name() string { return "router" }

func (r *Router) get(name string) (Backend, error) {
	if b, ok := r.built[name]; ok {
		return b, nil
	}
	f, ok := r.factories[name]
	if !ok {
		return nil, fmt.Errorf("backend %q is not available on this platform", name)
	}
	b, err := f()
	if err != nil {
		return nil, err
	}
	r.built[name] = b
	return b, nil
}

// owner returns the driver that knows id, probing each by Status.
//
//   - A driver that reports the VM wins.
//   - ErrNotFound from a driver that does implement Status is authoritative,
//     so it beats ErrNotImplemented from a stub.
//   - Any other error is returned as is, except from a remote driver: those are
//     asked last and an error from one (the lab is down, a credential expired)
//     is returned only when no driver found the VM, because the VM may be there.
func (r *Router) owner(ctx context.Context, id string) (Backend, error) {
	var notFound, notImpl, remoteErr error
	for _, name := range r.order {
		b, err := r.get(name)
		if err == nil {
			_, err = b.Status(ctx, id)
			if err == nil {
				return b, nil
			}
		}
		switch {
		case errors.Is(err, ErrNotFound):
			notFound = err
		case errors.Is(err, ErrNotImplemented):
			if notImpl == nil {
				notImpl = err
			}
		case r.remote[name]:
			if remoteErr == nil {
				remoteErr = fmt.Errorf("%s: %w", name, err)
			}
		default:
			return nil, err
		}
	}
	switch {
	case remoteErr != nil:
		return nil, remoteErr
	case notFound != nil:
		return nil, notFound
	}
	return nil, notImpl
}

// Create builds the VM on the backend named by the definition, else the default.
func (r *Router) Create(ctx context.Context, spec CreateSpec) (VM, error) {
	name := spec.Config.Backend
	if name == "" {
		name = r.def
	}
	b, err := r.get(name)
	if err != nil {
		return VM{}, err
	}
	return b.Create(ctx, spec)
}

// PreflightStart forwards to the driver that Create would pick; a driver
// without a preflight accepts everything.
func (r *Router) PreflightStart(ctx context.Context, spec CreateSpec) error {
	name := spec.Config.Backend
	if name == "" {
		name = r.def
	}
	b, err := r.get(name)
	if err != nil {
		return nil //nolint:nilerr // Create reports an unknown backend
	}
	if p, ok := b.(StartPreflighter); ok {
		return p.PreflightStart(ctx, spec)
	}
	return nil
}

// OwnsImages reports whether the driver that Create would pick for cfg keeps
// its own images; see ImageOwner.
func (r *Router) OwnsImages(cfg config.Config) bool {
	name := cfg.Backend
	if name == "" {
		name = r.def
	}
	b, err := r.get(name)
	if err != nil {
		return false
	}
	o, ok := b.(ImageOwner)
	return ok && o.OwnsImages(cfg)
}

// PullImage forwards to the default driver, which is the one that builds
// images for this host. It returns ErrNotImplemented when that driver has no
// image puller.
func (r *Router) PullImage(ctx context.Context, ref string, opts PullOptions) error {
	b, err := r.get(r.def)
	if err != nil {
		return err
	}
	p, ok := b.(ImagePuller)
	if !ok {
		return fmt.Errorf("image pull: %w", ErrNotImplemented)
	}
	return p.PullImage(ctx, ref, opts)
}

// Start forwards to the owning driver.
func (r *Router) Start(ctx context.Context, id string) error {
	b, err := r.owner(ctx, id)
	if err != nil {
		return err
	}
	return b.Start(ctx, id)
}

// Stop forwards to the owning driver.
func (r *Router) Stop(ctx context.Context, id string) error {
	b, err := r.owner(ctx, id)
	if err != nil {
		return err
	}
	return b.Stop(ctx, id)
}

// StopGraceful forwards to the owning driver, or fails when that driver cannot
// shut a guest down cleanly.
func (r *Router) StopGraceful(ctx context.Context, id string, grace time.Duration) error {
	b, err := r.owner(ctx, id)
	if err != nil {
		return err
	}
	g, ok := b.(GracefulStopper)
	if !ok {
		return fmt.Errorf("stop_timeout: the %s driver cannot shut a guest down cleanly: %w", b.Name(), ErrNotImplemented)
	}
	return g.StopGraceful(ctx, id, grace)
}

// Reconcile forwards to the owning driver; one without host-side helpers has
// nothing to restore.
func (r *Router) Reconcile(ctx context.Context, id string) error {
	b, err := r.owner(ctx, id)
	if err != nil {
		return err
	}
	if rc, ok := b.(Reconciler); ok {
		return rc.Reconcile(ctx, id)
	}
	return nil
}

// Delete forwards to the owning driver.
func (r *Router) Delete(ctx context.Context, id string) error {
	b, err := r.owner(ctx, id)
	if err != nil {
		return err
	}
	return b.Delete(ctx, id)
}

// Exec forwards to the owning driver.
func (r *Router) Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error) {
	b, err := r.owner(ctx, id)
	if err != nil {
		return ExecResult{}, err
	}
	return b.Exec(ctx, id, req)
}

// ExecStream forwards to the owning driver.
func (r *Router) ExecStream(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	b, err := r.owner(ctx, id)
	if err != nil {
		return 0, err
	}
	return b.ExecStream(ctx, id, req, stdout, stderr)
}

// Copy forwards to the owning driver.
func (r *Router) Copy(ctx context.Context, id string, req CopyRequest) error {
	b, err := r.owner(ctx, id)
	if err != nil {
		return err
	}
	return b.Copy(ctx, id, req)
}

// Snapshot forwards to the owning driver.
func (r *Router) Snapshot(ctx context.Context, id, name string) (Snapshot, error) {
	b, err := r.owner(ctx, id)
	if err != nil {
		return Snapshot{}, err
	}
	return b.Snapshot(ctx, id, name)
}

// Snapshots forwards to the owning driver.
func (r *Router) Snapshots(ctx context.Context, id string) ([]Snapshot, error) {
	b, err := r.owner(ctx, id)
	if err != nil {
		return nil, err
	}
	return b.Snapshots(ctx, id)
}

// Restore forwards to the owning driver.
func (r *Router) Restore(ctx context.Context, id, name string) error {
	b, err := r.owner(ctx, id)
	if err != nil {
		return err
	}
	return b.Restore(ctx, id, name)
}

// DeleteSnapshot forwards to the owning driver.
func (r *Router) DeleteSnapshot(ctx context.Context, id, name string) error {
	b, err := r.owner(ctx, id)
	if err != nil {
		return err
	}
	return b.DeleteSnapshot(ctx, id, name)
}

// Clone forwards to the owning driver.
func (r *Router) Clone(ctx context.Context, id, name string) (VM, error) {
	b, err := r.owner(ctx, id)
	if err != nil {
		return VM{}, err
	}
	return b.Clone(ctx, id, name)
}

// Pause forwards to the owning driver.
func (r *Router) Pause(ctx context.Context, id string) error {
	b, err := r.owner(ctx, id)
	if err != nil {
		return err
	}
	return b.Pause(ctx, id)
}

// CanSaveState reports whether the owning driver can save a VM's memory to
// disk, failing with ErrNotSupported when it cannot.
func (r *Router) CanSaveState(ctx context.Context, id string) error {
	_, err := r.saver(ctx, id)
	return err
}

func (r *Router) saver(ctx context.Context, id string) (StateSaver, error) {
	b, err := r.owner(ctx, id)
	if err != nil {
		return nil, err
	}
	s, ok := b.(StateSaver)
	if !ok {
		return nil, fmt.Errorf("the %s driver cannot save a VM to disk: %w", b.Name(), ErrNotSupported)
	}
	return s, nil
}

// SaveState forwards to the owning driver, or fails with ErrNotSupported when
// that driver cannot save a VM's memory to disk.
func (r *Router) SaveState(ctx context.Context, id string) error {
	s, err := r.saver(ctx, id)
	if err != nil {
		return err
	}
	return s.SaveState(ctx, id)
}

// Resume forwards to the owning driver.
func (r *Router) Resume(ctx context.Context, id string) error {
	b, err := r.owner(ctx, id)
	if err != nil {
		return err
	}
	return b.Resume(ctx, id)
}

// Status forwards to the owning driver.
func (r *Router) Status(ctx context.Context, id string) (Status, error) {
	b, err := r.owner(ctx, id)
	if err != nil {
		return Status{}, err
	}
	return b.Status(ctx, id)
}

// Screenshot forwards to the owning driver.
func (r *Router) Screenshot(ctx context.Context, id string) ([]byte, error) {
	b, err := r.owner(ctx, id)
	if err != nil {
		return nil, err
	}
	return b.Screenshot(ctx, id)
}

// Input forwards to the owning driver.
func (r *Router) Input(ctx context.Context, id string, ev InputEvent) error {
	b, err := r.owner(ctx, id)
	if err != nil {
		return err
	}
	return b.Input(ctx, id, ev)
}

// List merges the VMs of every driver that implements it, sorted by name. A
// driver that returns ErrNotImplemented contributes nothing; if every driver
// does, List returns ErrNotImplemented.
func (r *Router) List(ctx context.Context) ([]Status, error) {
	out := []Status{}
	implemented := false
	for _, name := range r.order {
		b, err := r.get(name)
		var vms []Status
		if err == nil {
			vms, err = b.List(ctx)
		}
		if errors.Is(err, ErrNotImplemented) {
			continue
		}
		if err != nil && r.remote[name] {
			r.warn(fmt.Sprintf("%s: %v", name, err))
			continue
		}
		if err != nil {
			return nil, err
		}
		implemented = true
		out = append(out, vms...)
	}
	if !implemented {
		return nil, fmt.Errorf("list: %w", ErrNotImplemented)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].VM.Name < out[j].VM.Name })
	return out, nil
}

func (r *Router) warn(msg string) {
	if r.OnWarn != nil {
		r.OnWarn(msg)
	}
}

// Reap sweeps every remote driver. A driver that fails is reported in the
// returned error after the others have been swept; what was reaped is returned
// either way. It returns ErrNotImplemented when no remote driver is configured.
func (r *Router) Reap(ctx context.Context, opts ReapOptions) ([]Reaped, error) {
	var out []Reaped
	var errs []error
	found := false
	for _, name := range r.order {
		if !r.remote[name] {
			continue
		}
		b, err := r.get(name)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		rp, ok := b.(Reaper)
		if !ok {
			continue
		}
		found = true
		got, err := rp.Reap(ctx, opts)
		out = append(out, got...)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	if !found && len(errs) == 0 {
		return nil, fmt.Errorf("reap: no remote backend is configured (set the BACKROOM_PROXMOX_* or BACKROOM_LIBVIRT_* settings): %w", ErrNotImplemented)
	}
	return out, errors.Join(errs...)
}
