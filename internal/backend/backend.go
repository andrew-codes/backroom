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

// ErrUnsupportedPlatform is returned by Default on a GOOS with no driver.
var ErrUnsupportedPlatform = errors.New("no backend for this platform")

// pausedErr is the error for an operation that needs a running guest.
func pausedErr(id string) error {
	return fmt.Errorf("%w: %q; run `backroom resume %s` first", ErrPaused, id, id)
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
