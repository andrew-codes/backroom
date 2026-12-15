package doctor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/hyperv"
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
	// HasMacOSImage reports whether the vz store holds the macOS base image
	// ref names. It is always false off macOS.
	HasMacOSImage(ref config.ImageRef) bool
	// MacOSAgentReady reports whether that macOS base image carries the guest
	// agent, which provision and copy mounts need. False when unknown.
	MacOSAgentReady(ref config.ImageRef) bool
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

// HasMacOSImage implements Host.
func (SystemHost) HasMacOSImage(ref config.ImageRef) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	st, err := vzstore.Open()
	if err != nil {
		return false
	}
	_, err = st.Resolve(ref.Name, ref.Tag)
	return err == nil
}

// MacOSAgentReady implements Host. An image without readable metadata has no
// agent, as the vz driver treats it: a missing image.json leaves AgentReady
// false.
func (SystemHost) MacOSAgentReady(ref config.ImageRef) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	st, err := vzstore.Open()
	if err != nil {
		return false
	}
	var img vzstore.Image
	if err := vzstore.ReadJSON(filepath.Join(st.ImageDir(ref.Name, ref.Tag), vzstore.ImageFile), &img); err != nil {
		return false
	}
	return img.AgentReady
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
