package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/hyperv"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/paths"
	"github.com/andrew-codes/backroom/internal/wsl"
)

// The wsl2 driver (decision 0028) runs a Linux guest as a WSL 2 distro named
// "backroom-<name>", imported from a root file system archive. WSL 2 distros
// share one lightweight VM and one kernel, have no display and no guest agent:
// everything goes through wsl.exe, so the image needs no backroom agent.

// wsl2NamePattern is the same DNS-label rule the other drivers use.
var wsl2NamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// wslControl is the slice of wsl.exe the driver needs. wsl.Client implements
// it; tests substitute a fake, so the driver logic runs on any OS.
type wslControl interface {
	Import(ctx context.Context, name, dir, rootfs string) error
	Export(ctx context.Context, name, file string) error
	Unregister(ctx context.Context, name string) error
	Terminate(ctx context.Context, name string) error
	// Names lists the registered backroom distros, Running those that run.
	Names(ctx context.Context) ([]string, error)
	Running(ctx context.Context) ([]string, error)
	Exec(ctx context.Context, s wsl.ExecSpec, stdin io.Reader, stdout, stderr io.Writer) (int, error)
	// Keep starts the process that holds a distro running.
	Keep(ctx context.Context, name string) error
	// GuestAddr is the distro's IPv4 address, "" until it has one.
	GuestAddr(ctx context.Context, name string) (string, error)
}

var _ wslControl = wsl.Client{}

// wslPorts maps host ports to ports of the guest. hyperv.PowerShell does it
// with netsh port proxies; tests substitute a fake.
type wslPorts interface {
	Forward(ctx context.Context, guestAddr string, fwds []hyperv.Forward) error
	Unforward(ctx context.Context, fwds []hyperv.Forward) error
}

var _ wslPorts = hyperv.PowerShell{}

type wsl2Backend struct {
	stub
	home     string
	hostArch string
	ctl      wslControl
	ports    wslPorts
	// statePoll is how often Start and StopGraceful look at the distro.
	statePoll time.Duration
	// markWelcomeSeen runs before every import so WSL does not open its
	// welcome window on the host (decision 0050); nil skips it.
	markWelcomeSeen func() error
	// warn reports a problem that does not stop the operation.
	warn func(string)
}

func newWSL2(home string, ctl wslControl, ports wslPorts) *wsl2Backend {
	return &wsl2Backend{
		stub: stub{name: "wsl2"}, home: home, hostArch: runtime.GOARCH, ctl: ctl, ports: ports, statePoll: time.Second,
		warn: func(msg string) { fmt.Fprintln(os.Stderr, "warning: "+msg) },
	}
}

// newWSL2Default returns the driver over the real wsl.exe, with state under
// paths.Home.
func newWSL2Default() (Backend, error) {
	home, err := paths.Home()
	if err != nil {
		return nil, err
	}
	ctl := wsl.Client{Runner: wsl.ExecRunner{}, Getenv: os.Getenv}
	b := newWSL2(home, ctl, hyperv.PowerShell{Runner: hyperv.ExecRunner{}})
	b.markWelcomeSeen = wsl.MarkWelcomeSeen
	return b, nil
}

// Every import goes through importDistro, because WSL opens its welcome window
// after any import while its first-use flag is unset and the new distro is the
// user's only one. A flag that cannot be set costs only that window, so the
// import goes on.
func (b *wsl2Backend) importDistro(ctx context.Context, distro, dir, rootfs string) error {
	if b.markWelcomeSeen != nil {
		if err := b.markWelcomeSeen(); err != nil {
			b.warn(fmt.Sprintf("could not set WSL's first-use flag, so WSL may open its welcome window on this desktop: %v", err))
		}
	}
	return b.ctl.Import(ctx, distro, dir, rootfs)
}

type wsl2Snapshot struct {
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
	// Provisioned and Copied are the first-boot state at the time, restored
	// with the file system.
	Provisioned bool `json:"provisioned,omitempty"`
	Copied      bool `json:"copied,omitempty"`
}

type wsl2Record struct {
	ID        string              `json:"id"`
	Created   time.Time           `json:"created"`
	ImagePath string              `json:"image_path"`
	Exec      config.ExecDefaults `json:"exec,omitzero"`
	// Mounts have absolute host sources. Shares are bind-mounted on every
	// boot; copies are made once.
	Mounts      []vmMount          `json:"mounts,omitempty"`
	Copied      bool               `json:"copied,omitempty"`
	Ports       []config.Port      `json:"ports,omitempty"`
	Provision   []config.Provision `json:"provision,omitempty"`
	Provisioned bool               `json:"provisioned,omitempty"`
	State       State              `json:"state"`
	Snapshots   []wsl2Snapshot     `json:"snapshots,omitempty"`
}

func (b *wsl2Backend) vmDir(id string) string { return filepath.Join(b.home, "wsl2", id) }

func (b *wsl2Backend) load(id string) (*wsl2Record, string, error) {
	if !wsl2NamePattern.MatchString(id) {
		return nil, "", fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	dir := b.vmDir(id)
	data, err := os.ReadFile(filepath.Join(dir, "vm.json")) //nolint:gosec // id validated above
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	if err != nil {
		return nil, "", err
	}
	var rec wsl2Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, "", fmt.Errorf("read state of vm %q: %w", id, err)
	}
	return &rec, dir, nil
}

func (b *wsl2Backend) save(dir string, rec *wsl2Record) error {
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "vm.json.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "vm.json"))
}

// checkWSL2Setup rejects what a WSL 2 guest cannot do, so the mistake shows at
// create and not at the first boot.
func checkWSL2Setup(c config.Config) error {
	if c.Network.Mode == config.NetworkNone {
		return fmt.Errorf("network.mode none: %w: every WSL 2 distro shares one VM and one network, so a guest cannot be cut off from it", ErrNotSupported)
	}
	if err := checkDisplay("the wsl2 driver", c.Display, "a WSL 2 distro has no display", 1); err != nil {
		return err
	}
	for _, p := range c.Ports {
		if p.Protocol != "" && p.Protocol != "tcp" {
			return fmt.Errorf("port %s: %w: wsl2 forwards tcp only, not %s", p.Host, ErrNotSupported, p.Protocol)
		}
	}
	if err := checkMounts(image.OSLinux, c.Mounts, ""); err != nil {
		return err
	}
	return checkProvision(image.OSLinux, c.Provision)
}

// Create imports the distro from the image's root file system. It does not
// start it.
func (b *wsl2Backend) Create(ctx context.Context, spec CreateSpec) (VM, error) {
	c := spec.Config
	switch {
	case !wsl2NamePattern.MatchString(c.Name):
		return VM{}, fmt.Errorf("invalid vm name %q", c.Name)
	case spec.ImagePath == "":
		return VM{}, errors.New("create: no image path")
	}
	manifest, err := image.LoadManifest(spec.ImagePath)
	if err != nil {
		return VM{}, err
	}
	if err := checkWSL2Image(manifest, b.hostArch); err != nil {
		return VM{}, err
	}
	if err := checkWSL2Setup(c); err != nil {
		return VM{}, err
	}
	mounts, err := resolveMounts(c.Mounts)
	if err != nil {
		return VM{}, err
	}
	distro := wsl.DistroName(c.Name)
	names, err := b.ctl.Names(ctx)
	if err != nil {
		return VM{}, err
	}
	if slices.Contains(names, distro) {
		return VM{}, fmt.Errorf("%w: %q", ErrExists, c.Name)
	}

	dir := b.vmDir(c.Name)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return VM{}, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return VM{}, fmt.Errorf("%w: %q", ErrExists, c.Name)
		}
		return VM{}, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(dir)
		}
	}()
	if err := b.importDistro(ctx, distro, filepath.Join(dir, "distro"), filepath.Join(spec.ImagePath, manifest.Disk)); err != nil {
		return VM{}, err
	}
	defer func() {
		if !ok {
			_ = b.ctl.Unregister(context.WithoutCancel(ctx), distro)
		}
	}()
	rec := &wsl2Record{
		ID: c.Name, Created: time.Now().UTC(), ImagePath: spec.ImagePath, Exec: c.ExecDefaults(),
		Mounts: mounts, Ports: c.Ports, Provision: c.Provision, State: StateCreated,
	}
	if err := b.save(dir, rec); err != nil {
		return VM{}, err
	}
	ok = true
	return VM{ID: c.Name, Name: c.Name}, nil
}

// checkWSL2Image says why the driver cannot use the image, or returns nil.
func checkWSL2Image(m *image.Manifest, hostArch string) error {
	switch {
	case m.GuestOS() != image.OSLinux:
		return fmt.Errorf("the wsl2 driver runs Linux guests; this image is %s", m.GuestOS())
	case m.Disk == "" || m.DiskFormat != image.DiskRootFS:
		return errors.New(`wsl2 needs an image whose disk is a root file system archive (disk_format "rootfs"); it cannot boot a kernel or a qcow2, raw or vhdx disk`)
	case m.Arch != hostArch:
		return fmt.Errorf("this image is %s but the host is %s: a WSL 2 distro runs on the host's kernel and cannot be emulated", m.Arch, hostArch)
	}
	return nil
}

// distroState reports whether the distro is registered and whether it runs.
func (b *wsl2Backend) distroState(ctx context.Context, id string) (registered, running bool, err error) {
	distro := wsl.DistroName(id)
	names, err := b.ctl.Names(ctx)
	if err != nil {
		return false, false, err
	}
	if !slices.Contains(names, distro) {
		return false, false, nil
	}
	up, err := b.ctl.Running(ctx)
	if err != nil {
		return false, false, err
	}
	return true, slices.Contains(up, distro), nil
}

var errWSL2Missing = "vm %q is missing from WSL; delete it with `backroom down` and run `backroom up` again"

// Start boots the distro and returns once commands run in it, then does the
// definition's setup. It is a no-op for a VM that is running and was set up.
func (b *wsl2Backend) Start(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	registered, running, err := b.distroState(ctx, id)
	if err != nil {
		return err
	}
	if !registered {
		return fmt.Errorf(errWSL2Missing, id)
	}
	if running && rec.State == StateRunning {
		return nil
	}
	distro := wsl.DistroName(id)
	if err := b.ctl.Keep(ctx, distro); err != nil {
		return err
	}
	if err := b.waitReady(ctx, id); err != nil {
		_ = b.ctl.Terminate(context.WithoutCancel(ctx), distro)
		return Booted(fmt.Errorf("guest did not become ready: %w", err))
	}
	if err := b.setup(ctx, rec, dir); err != nil {
		_ = b.Stop(context.WithoutCancel(ctx), id)
		return Booted(err)
	}
	rec.State = StateRunning
	return Booted(b.save(dir, rec))
}

// waitReady polls until the distro runs a command.
func (b *wsl2Backend) waitReady(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, bootTimeout())
	defer cancel()
	g := b.guest(id)
	for {
		if _, running, err := b.distroState(ctx, id); err != nil {
			return err
		} else if running {
			if resp, err := g.Exec(ctx, []string{"/bin/sh", "-c", "exit 0"}, nil, "", ""); err == nil && resp.ExitCode == 0 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the distro did not run a command within %s (set %s to wait longer)", bootTimeout(), EnvBootTimeout)
		case <-time.After(b.statePoll):
		}
	}
}

// Stop terminates the distro: its processes end at once and nothing is
// flushed, like the other drivers' power-off.
func (b *wsl2Backend) Stop(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if err := b.terminate(ctx, id); err != nil {
		return err
	}
	if err := b.teardown(ctx, rec); err != nil {
		return err
	}
	if rec.State != StateStopped {
		rec.State = StateStopped
		return b.save(dir, rec)
	}
	return nil
}

// terminate ends the distro's processes when it runs; a distro that does not
// is left alone, which wsl.exe does not always accept.
func (b *wsl2Backend) terminate(ctx context.Context, id string) error {
	_, running, err := b.distroState(ctx, id)
	if err != nil || !running {
		return err
	}
	return b.ctl.Terminate(ctx, wsl.DistroName(id))
}

// StopGraceful asks the guest to shut down (systemd's poweroff when the distro
// runs systemd, else SIGTERM to every process), waits up to grace for the
// distro to stop, then terminates it.
func (b *wsl2Backend) StopGraceful(ctx context.Context, id string, grace time.Duration) error {
	if _, _, err := b.load(id); err != nil {
		return err
	}
	_, running, err := b.distroState(ctx, id)
	if err != nil {
		return err
	}
	if running {
		wctx, cancel := context.WithTimeout(ctx, grace)
		const script = `if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then exec systemctl poweroff; fi; kill -s TERM -- -1`
		_, _ = b.guest(id).Exec(wctx, []string{"/bin/sh", "-c", script}, nil, "", "")
		for wctx.Err() == nil {
			if _, up, err := b.distroState(wctx, id); err == nil && !up {
				break
			}
			select {
			case <-wctx.Done():
			case <-time.After(b.statePoll):
			}
		}
		cancel()
	}
	return b.Stop(ctx, id)
}

// Delete unregisters the distro and deletes all of its files.
func (b *wsl2Backend) Delete(ctx context.Context, id string) error {
	rec, _, err := b.load(id)
	if err != nil {
		return err
	}
	distro := wsl.DistroName(id)
	registered, _, err := b.distroState(ctx, id)
	if err != nil {
		return err
	}
	if registered {
		if err := b.terminate(ctx, id); err != nil {
			return err
		}
		if err := b.ctl.Unregister(ctx, distro); err != nil {
			return err
		}
	}
	if err := b.teardown(ctx, rec); err != nil {
		return err
	}
	return os.RemoveAll(b.vmDir(id))
}

// Status reports the VM's state, checking that a "running" VM still is.
func (b *wsl2Backend) Status(ctx context.Context, id string) (Status, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return Status{}, err
	}
	_, running, err := b.distroState(ctx, id)
	if err != nil {
		return Status{}, err
	}
	return b.reconcile(rec, dir, running)
}

func (b *wsl2Backend) reconcile(rec *wsl2Record, dir string, running bool) (Status, error) {
	switch {
	case running:
		rec.State = StateRunning
	case rec.State == StateRunning:
		rec.State = StateStopped // the distro went away without a Stop
		if err := b.save(dir, rec); err != nil {
			return Status{}, err
		}
	}
	return Status{VM: VM{ID: rec.ID, Name: rec.ID}, State: rec.State}, nil
}

// List returns every VM, sorted by name, asking WSL once.
func (b *wsl2Backend) List(ctx context.Context) ([]Status, error) {
	entries, err := os.ReadDir(filepath.Join(b.home, "wsl2"))
	if errors.Is(err, os.ErrNotExist) {
		return []Status{}, nil
	}
	if err != nil {
		return nil, err
	}
	up, err := b.ctl.Running(ctx)
	if err != nil {
		return nil, err
	}
	out := []Status{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		rec, dir, err := b.load(e.Name())
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		st, err := b.reconcile(rec, dir, slices.Contains(up, wsl.DistroName(e.Name())))
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].VM.Name < out[j].VM.Name })
	return out, nil
}

// Screenshot is not supported: a WSL 2 distro has no display to capture.
func (b *wsl2Backend) Screenshot(_ context.Context, id string) ([]byte, error) {
	if _, _, err := b.load(id); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("wsl2: screenshot: %w: a WSL 2 distro has no display (WSLg draws Linux GUI windows on the host desktop, which backroom does not capture)", ErrNotSupported)
}

// Input is not supported: a WSL 2 distro has no keyboard or pointer device.
func (b *wsl2Backend) Input(_ context.Context, id string, _ InputEvent) error {
	if _, _, err := b.load(id); err != nil {
		return err
	}
	return fmt.Errorf("wsl2: input: %w: a WSL 2 distro has no display or input devices; drive it with exec", ErrNotSupported)
}
