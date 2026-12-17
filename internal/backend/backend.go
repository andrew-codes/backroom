// Package backend defines the interface to a local virtualization platform.
//
// Each platform has one default driver, selected by GOOS (and build
// constraints in the driver file names): vz on darwin, hyperv on windows, qemu
// on linux. A definition can pick another driver the platform offers with its
// backend field (qemu on darwin runs Windows guests); Router does the
// dispatch. The qemu driver implements create, start, stop, delete, exec,
// status, list, screenshot and input; every other operation, and the other drivers,
// are stubs that return ErrNotImplemented until real support lands.
package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/desktop"
)

// ErrNotImplemented is returned by every stub driver method.
var ErrNotImplemented = errors.New("not implemented")

// ErrNotSupported is returned when a driver cannot do something by design, as
// opposed to ErrNotImplemented, which means it has not been written yet. The
// container and firecracker drivers have no display, so screenshot and input fail this way, and a
// driver rejects a display setting it has no way to apply; the docs of each driver list what it does not
// support.
var ErrNotSupported = desktop.ErrNotSupported

// ErrNotFound is returned when a VM id is unknown to the backend.
var ErrNotFound = errors.New("vm not found")

// ErrExists is returned by Create when a VM with that name already exists.
var ErrExists = errors.New("vm already exists")

// ErrRunning is returned by Snapshot, Restore and Clone when the VM is running.
// Disk-level copies of a running VM would be torn, so the caller stops it first.
var ErrRunning = errors.New("vm is running")

// ErrSnapshotNotFound is returned when a VM has no snapshot of that name.
var ErrSnapshotNotFound = errors.New("snapshot not found")

// ErrSnapshotExists is returned by Snapshot when the VM already has one of that name.
var ErrSnapshotExists = errors.New("snapshot already exists")

// ErrPaused is returned by operations that need a running guest, such as exec,
// cp and up, when the VM is paused. Resume it first.
var ErrPaused = errors.New("vm is paused")

// ErrSaved is returned by operations that need a running guest, and by snapshot,
// restore and branch, when the VM is saved to disk (see StateSaver). Resume it
// to continue where it left off, or discard the saved state to boot fresh.
var ErrSaved = errors.New("vm is saved to disk")

// ErrSavedStale is returned when a VM's saved state no longer matches the VM,
// because the disk, the firmware variables or the machine settings changed
// since it was saved. Starting a guest from it would corrupt the guest, so it
// is refused; discarding the state boots the VM fresh.
var ErrSavedStale = errors.New("saved state does not match the vm")

// ErrUnsupportedPlatform is returned by Default on a GOOS with no driver.
var ErrUnsupportedPlatform = errors.New("no backend for this platform")

// pausedErr is the error for an operation that needs a running guest.
func pausedErr(id string) error {
	return fmt.Errorf("%w: %q; run `backroom resume %s` first", ErrPaused, id, id)
}

// savedErr is the error for an operation that needs a running guest when the
// VM is saved to disk.
func savedErr(id string) error {
	return fmt.Errorf("%w: %q; run `backroom resume %s` to continue it, or `backroom up --fresh %s` to discard the saved state", ErrSaved, id, id, id)
}

// staleErr is the error for a saved state that no longer matches its VM.
func staleErr(id string, reasons []string) error {
	return fmt.Errorf("%w: %q: %s; the saved state was kept and not used; run `backroom up --fresh %s` to discard it and boot the VM from its disk", ErrSavedStale, id, strings.Join(reasons, "; "), id)
}

// restoreHint is appended to a failed start from saved state.
func restoreHint(id string) string {
	return fmt.Sprintf("\nThe saved state is kept if it was not used yet. Retry `backroom resume %s`, or discard it and boot from the disk with `backroom up --fresh %s`.", id, id)
}

// VM identifies a virtual machine known to a backend.
type VM struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// State is the lifecycle state of a VM.
type State string

// Lifecycle states reported by Status.
const (
	StateCreated State = "created"
	StateRunning State = "running"
	StatePaused  State = "paused"
	// StateSaved is a VM whose memory is saved to disk: nothing is running, and
	// resume or up starts it again where it left off.
	StateSaved   State = "saved"
	StateStopped State = "stopped"
	StateUnknown State = "unknown"
)

// Status is a point-in-time view of a VM.
type Status struct {
	VM    VM     `json:"vm"`
	State State  `json:"state"`
	Addr  string `json:"addr,omitempty"`
}

// CreateSpec is everything a backend needs to create a VM. ImagePath is a
// resolved path in the local image store; the image is never part of Config.
type CreateSpec struct {
	Config    config.Config
	ImagePath string
}

// ExecRequest runs a command inside a running VM.
type ExecRequest struct {
	Command []string
	Env     map[string]string
	Dir     string
	// User runs the command as this guest user; empty means the agent's own.
	User string
	// SkipSecrets leaves the definition's secrets out of the environment, so a
	// command that does not use them (the ready probe) neither needs their host
	// variables or files nor fails when they are missing. env, workdir and user
	// still apply.
	SkipSecrets bool

	// The fields below only apply to ExecStream. Stdin, when set, is copied to
	// the command's standard input until it ends. TTY runs the command on a
	// pseudo-terminal of Size, which merges stderr into stdout; every size
	// received on Resize resizes it. A driver that cannot honour them returns
	// an error instead of running the command without.
	Stdin  io.Reader
	TTY    bool
	Size   TermSize
	Resize <-chan TermSize
}

// TermSize is the size of a terminal in character cells.
type TermSize = agent.Size

// ExecResult is the outcome of ExecRequest.
type ExecResult struct {
	ExitCode int    `json:"exit_code"`
	Stdout   []byte `json:"stdout"`
	Stderr   []byte `json:"stderr"`
}

// CopyRequest copies one file or directory between host and guest.
type CopyRequest struct {
	HostPath  string
	GuestPath string
	ToGuest   bool
}

// Snapshot is a named point-in-time copy of a VM's disk state. It holds disk
// contents only, never guest memory or CPU state.
type Snapshot struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Created time.Time `json:"created,omitzero"`
}

// InputEvent is synthetic keyboard or pointer input sent to the guest only,
// never to the host, so the host's focus and cursor are untouched. The kinds
// and key specs are defined by internal/input.
type InputEvent struct {
	Kind string // "key", "type", "click" or "move"
	// Keys is a key spec such as "ctrl+c" for kind key, and the text to type
	// for kind type.
	Keys string
	// X and Y are guest display pixels from the top-left, for click and move.
	X, Y int
	// Button is "left", "right" or "middle" for click; empty means left.
	Button string
}

// PullOptions tunes ImagePuller.PullImage.
type PullOptions struct {
	// Source is a backend-specific origin, for example a local restore image
	// path on macOS. Empty means the backend's default source.
	Source string
	// SHA256 pins the expected digest of the downloaded source.
	SHA256 string
	// Progress receives human-readable progress lines. May be nil.
	Progress func(string)
}

// ImagePuller is implemented by backends that build images locally, such as
// macOS where the base image is installed from Apple's restore image.
type ImagePuller interface {
	// PullImage makes the image "name[:tag]" available in the local store.
	PullImage(ctx context.Context, ref string, opts PullOptions) error
}

// ImageOwner is implemented by backends that keep their own base images, so
// the CLI must not resolve cfg.Image in the shared bundle store for them. The
// macOS vz driver builds images from Apple restore images (see ImagePuller).
type ImageOwner interface {
	// OwnsImages reports whether the driver that would create cfg manages its
	// own images.
	OwnsImages(cfg config.Config) bool
}

// BootedError marks a Start failure that happened after the guest was launched:
// the guest ran (or may still run), so the VM is worth keeping to debug. A Start
// error without this mark means the start was refused or failed before the guest
// ran. `up` and `run` roll back a VM they just created only for the latter.
type BootedError struct{ Err error }

func (e *BootedError) Error() string { return e.Err.Error() }
func (e *BootedError) Unwrap() error { return e.Err }

// Booted marks err as a failure after the guest was launched. It returns nil
// for a nil error and leaves an already marked error alone.
func Booted(err error) error {
	if err == nil || GuestBooted(err) {
		return err
	}
	return &BootedError{Err: err}
}

// GuestBooted reports whether err is a Start failure after the guest was
// launched, as marked by Booted.
func GuestBooted(err error) bool {
	var be *BootedError
	return errors.As(err, &be)
}

// StartPreflighter is implemented by drivers that can tell, before creating a
// VM, that something else on the host stands in its way: a VM of that name, a
// taken port, Apple's limit of two macOS guests. `up` and `run` call it first so
// a refused start leaves no VM behind, and `doctor --config` calls it when the
// VM does not exist.
type StartPreflighter interface {
	// PreflightStart returns the error Create, or Start of the VM it would
	// build from spec, would return, without creating anything. The answer can
	// change before they run, so they do not rely on it.
	PreflightStart(ctx context.Context, spec CreateSpec) error
}

// GracefulStopper is implemented by drivers that can ask the guest OS to shut
// down and wait for it before forcing the VM off. It backs the definition's
// stop_timeout; a driver without it makes `down` fail rather than ignore the
// setting.
type GracefulStopper interface {
	// StopGraceful asks the guest to shut down cleanly, waits up to grace for
	// it, then powers the VM off. A guest that is not running is a no-op.
	StopGraceful(ctx context.Context, id string, grace time.Duration) error
}

// Reconciler is implemented by drivers whose guest keeps running without this
// process, while a helper on this host (a port forwarder) may not: a reboot of
// the host ends the helper, not the guest. `up` calls Reconcile on a guest that
// already runs, so repeating `up` brings the helper back instead of reporting
// "already running" over dead forwards.
type Reconciler interface {
	// Reconcile restores what the definition needs on this host for a guest
	// that runs. It does nothing when everything is in place.
	Reconcile(ctx context.Context, id string) error
}

// StateSaver is implemented by drivers that can save a running VM's memory and
// device state to disk, so the VM survives a host
// reboot, the owning process dying, or backroom being upgraded (not `down`, which
// deletes the VM, its disk and the saved state). It is optional
// on purpose: a driver without it makes `pause --save` fail with
// ErrNotSupported (the docs list which drivers have it).
//
// A saved VM has Status.State saved and no running process. Start restores it
// where it left off, after checking that the saved state still matches the
// VM; a mismatch is ErrSavedStale and nothing is started. Stop discards the
// saved state (the guest is powered off, like a stopped one) and Delete removes
// it with the VM. Snapshot, Restore and Clone refuse a saved VM with ErrSaved,
// because they change the disk the memory belongs to.
type StateSaver interface {
	// SaveState freezes a running VM, writes its memory and device state to
	// disk and stops the VM. A VM that is already saved is a no-op; a VM that
	// is neither running nor paused is an error. If saving fails the VM keeps
	// running.
	SaveState(ctx context.Context, id string) error
}

// StateSaveChecker is implemented by a backend that fronts other drivers (the
// Router) and so always implements StateSaver. CanSaveState reports whether
// the driver that owns id can save a VM to disk, without touching the VM: nil
// when it can, an error wrapping ErrNotSupported when it cannot.
type StateSaveChecker interface {
	CanSaveState(ctx context.Context, id string) error
}

// Backend drives one virtualization platform. Implementations must be safe
// to use from a single goroutine; callers serialize access per VM.
type Backend interface {
	// Name is the driver name: vz, hyperv, qemu or wsl2.
	Name() string
	// Create defines a VM from spec, using a copy-on-write disk over the image.
	Create(ctx context.Context, spec CreateSpec) (VM, error)
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string) error
	Delete(ctx context.Context, id string) error
	Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error)
	// ExecStream runs req like Exec but copies the command's output to stdout
	// and stderr as the guest produces it, and returns its exit code. A nil
	// writer discards that stream. If ctx ends, the guest command is stopped
	// where the driver can, the output produced so far is still delivered and
	// the error is ctx.Err(). A guest agent that predates streaming runs the
	// command buffered instead.
	ExecStream(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error)
	Copy(ctx context.Context, id string, req CopyRequest) error
	// Snapshot records the VM's current disk state under name, copy-on-write.
	// The VM must be stopped (ErrRunning otherwise). A second snapshot of the
	// same name is ErrSnapshotExists.
	Snapshot(ctx context.Context, id, name string) (Snapshot, error)
	// Snapshots lists the VM's snapshots, oldest first.
	Snapshots(ctx context.Context, id string) ([]Snapshot, error)
	// Restore returns the VM's disk to the named snapshot and discards every
	// write since. The snapshot is kept, so it can be restored again. The VM
	// must be stopped (ErrRunning otherwise).
	Restore(ctx context.Context, id, name string) error
	// DeleteSnapshot removes a snapshot and frees the disk space only it used.
	DeleteSnapshot(ctx context.Context, id, name string) error
	// Clone creates a new VM, name, from a copy-on-write copy of the disk of
	// an existing one (a branch). The source must be stopped (ErrRunning
	// otherwise); the new VM is created stopped and the two then diverge.
	Clone(ctx context.Context, id, name string) (VM, error)
	// Pause freezes a running VM: its CPUs stop and its memory stays where it
	// is, so Resume continues exactly where it left off. Pausing a paused VM
	// is a no-op; a VM that is not running is an error. A driver that cannot
	// pause returns an error wrapping ErrNotSupported.
	Pause(ctx context.Context, id string) error
	// Resume continues a paused VM. Resuming a running VM is a no-op; a VM
	// that is neither paused nor running is an error.
	Resume(ctx context.Context, id string) error
	Status(ctx context.Context, id string) (Status, error)
	// List returns every VM the backend knows, sorted by name.
	List(ctx context.Context) ([]Status, error)
	// Screenshot returns a PNG of the guest display.
	Screenshot(ctx context.Context, id string) ([]byte, error)
	Input(ctx context.Context, id string, ev InputEvent) error
}
