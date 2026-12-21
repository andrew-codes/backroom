package doctor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/hyperv"
	"github.com/andrew-codes/backroom/internal/paths"
	"github.com/andrew-codes/backroom/internal/qemu"
	"github.com/andrew-codes/backroom/internal/remote"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// Host is everything doctor asks of the machine it runs on. The checks only
// use this interface, so tests describe a host without touching the real one.
type Host interface {
	OS() string
	Arch() string
	Getenv(key string) string
	// Executable is the path of the running backroom binary.
	Executable() (string, error)
	LookPath(name string) (string, error)
	// Exists reports whether path exists.
	Exists(path string) bool
	// OpenRW opens path for reading and writing and closes it again. The
	// error is the one the OS gave, so callers can tell missing from denied.
	OpenRW(path string) error
	// Output runs a command and returns its combined stdout and stderr.
	Output(ctx context.Context, name string, args ...string) (string, error)
	// FindUEFI locates the arm64 UEFI firmware QEMU needs for Windows guests.
	FindUEFI(qemuBin string) (code, vars string, err error)
	// FindOVMF locates the x86-64 UEFI firmware QEMU needs for Windows amd64 guests.
	FindOVMF(qemuBin string) (code, vars string, err error)
	// HyperV probes the Hyper-V service and the caller's rights over it.
	HyperV(ctx context.Context) (hyperv.Preflight, error)
	// MacOSImage is the metadata of the macOS base image ref names, or nil when
	// the vz store does not hold it, as on every host but a Mac.
	MacOSImage(ref config.ImageRef) (*vzstore.Image, error)
	// Home is backroom's state directory. It need not exist yet.
	Home() (string, error)
	// DiskSize is the size in bytes a guest sees of an image's disk file.
	DiskSize(ctx context.Context, path, format string) (uint64, error)
	// FindVM asks this host's backends what `up` asks them first: whether one of
	// them already has the VM called name. Every backend with settings must
	// answer.
	FindVM(ctx context.Context, name string) (found bool, err error)
	// PreflightStart asks the definition's backend what `up` asks it before it
	// creates c. image is the image's directory, or "" for an image a backend
	// keeps itself or one that is not on this host yet.
	PreflightStart(ctx context.Context, c config.Config, image string) error
	// Remote reads the settings of a remote kind and asks its hypervisor; see
	// RemoteProbe. It never returns a secret.
	Remote(ctx context.Context, kind string) RemoteProbe
	// RemoteGuest asks a remote hypervisor whether it can run a guest of this
	// OS and architecture: UEFI firmware, a TPM emulator, the machine type.
	// A nil error means it can.
	RemoteGuest(ctx context.Context, kind, guestOS, arch string) error
}

// SystemHost is the real machine.
type SystemHost struct{}

var _ Host = SystemHost{}

// OS implements Host.
func (SystemHost) OS() string { return runtime.GOOS }

// Arch implements Host.
func (SystemHost) Arch() string { return runtime.GOARCH }

// Getenv implements Host.
func (SystemHost) Getenv(key string) string { return os.Getenv(key) }

// Executable implements Host.
func (SystemHost) Executable() (string, error) { return os.Executable() }

// LookPath implements Host.
func (SystemHost) LookPath(name string) (string, error) { return exec.LookPath(name) }

// Exists implements Host.
func (SystemHost) Exists(path string) bool {
	_, err := os.Stat(filepath.Clean(path))
	return err == nil
}

// OpenRW implements Host.
func (SystemHost) OpenRW(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // fixed device path from the checks
	if err != nil {
		return err
	}
	return f.Close()
}

// Output implements Host.
func (SystemHost) Output(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput() //nolint:gosec // fixed tool names from the checks
	return string(out), err
}

// FindUEFI implements Host.
func (SystemHost) FindUEFI(qemuBin string) (string, string, error) { return qemu.FindUEFI(qemuBin) }

// FindOVMF implements Host.
func (SystemHost) FindOVMF(qemuBin string) (string, string, error) { return qemu.FindOVMF(qemuBin) }

// HyperV implements Host.
func (SystemHost) HyperV(ctx context.Context) (hyperv.Preflight, error) {
	return hyperv.RunPreflight(ctx, hyperv.ExecRunner{})
}

// MacOSImage implements Host. Like the vz driver, it takes an image without an
// image.json for one that asks for nothing and has no agent, and refuses one
// whose image.json is damaged.
func (SystemHost) MacOSImage(ref config.ImageRef) (*vzstore.Image, error) {
	if runtime.GOOS != "darwin" {
		return nil, nil
	}
	st, err := vzstore.Open()
	if err != nil {
		return nil, err
	}
	dir, err := st.Resolve(ref.Name, ref.Tag)
	if err != nil {
		return nil, nil //nolint:nilerr // not in this store; the caller looks in the bundle store
	}
	var img vzstore.Image
	if err := vzstore.ReadJSON(filepath.Join(dir, vzstore.ImageFile), &img); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read image metadata in %s: %w", dir, err)
	}
	return &img, nil
}

// Home implements Host.
func (SystemHost) Home() (string, error) { return paths.Home() }

// DiskSize implements Host.
func (SystemHost) DiskSize(ctx context.Context, path, format string) (uint64, error) {
	if format != "vhdx" {
		return backend.DiskVirtualSize(ctx, path, format)
	}
	ctx, cancel := context.WithTimeout(ctx, hypervTimeout)
	defer cancel()
	return hyperv.PowerShell{Runner: hyperv.ExecRunner{}}.DiskSize(ctx, path)
}

// FindVM implements Host.
func (SystemHost) FindVM(ctx context.Context, name string) (bool, error) {
	b, err := backend.Routed()
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	_, err = b.Status(ctx, name)
	if errors.Is(err, backend.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// PreflightStart implements Host.
func (SystemHost) PreflightStart(ctx context.Context, c config.Config, image string) error {
	b, err := backend.Routed()
	if err != nil {
		return err
	}
	p, ok := b.(backend.StartPreflighter)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	return p.PreflightStart(ctx, backend.CreateSpec{Config: c, ImagePath: image})
}

// RemoteGuest implements Host.
func (SystemHost) RemoteGuest(ctx context.Context, kind, guestOS, arch string) error {
	src := remote.SystemSource()
	p, err := remote.LoadProfile(src, kind)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	host, err := remote.Open(p, src)
	if err != nil {
		return err
	}
	gc, ok := host.(remote.GuestChecker)
	if !ok {
		return nil
	}
	return gc.CheckGuest(ctx, guestOS, arch)
}

// Remote implements Host.
func (SystemHost) Remote(ctx context.Context, kind string) RemoteProbe {
	src := remote.SystemSource()
	p, err := remote.LoadProfile(src, kind)
	switch {
	case errors.Is(err, remote.ErrNotConfigured):
		return RemoteProbe{}
	case err != nil:
		return RemoteProbe{Err: err}
	}
	probe := RemoteProbe{
		Configured: true, Origin: p.Origin, Insecure: p.Insecure(), Pinned: p.Get(remote.SetFingerprint) != "",
		CAFile: p.Get(remote.SetCAFile) != "", TTL: p.TTL, Now: time.Now(),
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	host, err := remote.Open(p, src)
	if err != nil {
		probe.CheckErr = err
		return probe
	}
	if probe.CheckErr = host.Check(ctx); probe.CheckErr != nil {
		return probe
	}
	probe.Guests, probe.ListErr = host.List(ctx)
	return probe
}
