// Package desktop is the contract between the generic desktop hypervisor
// driver (internal/backend) and the tool-specific code that runs VirtualBox
// (internal/vbox) and VMware (internal/vmware). Both tools are driven only
// through their command line programs; nothing here talks to a hypervisor.
package desktop

import (
	"context"
	"errors"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/input"
)

// ErrNotSupported is wrapped by an operation the tool cannot do. It is a
// property of the driver, not a missing implementation, and docs/backends
// lists each case.
var ErrNotSupported = errors.New("not supported by this backend")

// State is what the hypervisor says about a VM.
type State string

// Host states. A VM the hypervisor does not know is absent from States.
const (
	StateOff     State = "off"
	StateRunning State = "running"
	// StateOther covers paused, saved, starting and stopping VMs.
	StateOther State = "other"
)

// Ref names one VM: its backroom name and the directory that holds its files.
type Ref struct {
	ID  string
	Dir string
}

// Spec is everything needed to define a VM whose disk already exists.
type Spec struct {
	Ref
	Disk      string
	CPUs      int
	MemoryMiB uint64
	Arch      string // amd64 or arm64
	GuestOS   string // linux or windows
	NoNetwork bool
	// Agent is the host end of the guest's first serial port: a unix socket
	// path, or a named pipe on Windows. The hypervisor creates it on start.
	Agent    string
	Forwards []config.Forward
	// Inherited, for Clone, are the forwards the new VM gets from its source
	// and must drop, so two running VMs never claim one host port.
	Inherited []config.Forward
}

// Control is one desktop hypervisor. Implementations run the tool's command
// line through hostcmd.Runner and parse what it prints.
type Control interface {
	// Name is the driver name: virtualbox or vmware.
	Name() string
	// HoldAgent reports whether the tool can miss a client of the agent's
	// channel leaving while the guest reads nothing (see agent.Client.Hold).
	HoldAgent() bool
	// DiskFile is the file name of a VM's disk inside its directory.
	DiskFile(m *image.Manifest) string
	// CheckImage refuses an image the tool cannot boot.
	CheckImage(m *image.Manifest) error
	// MakeDisk creates the VM's own disk at dest from the image's base disk.
	MakeDisk(ctx context.Context, base, dest string, m *image.Manifest) error
	// Define registers the VM. It does not start it.
	Define(ctx context.Context, s Spec) error
	Start(ctx context.Context, r Ref) error
	// PowerOff turns the VM off at once, like pulling the plug.
	PowerOff(ctx context.Context, r Ref) error
	// Shutdown asks the guest OS to shut down; the caller waits.
	Shutdown(ctx context.Context, r Ref) error
	// Remove unregisters the VM and deletes its files.
	Remove(ctx context.Context, r Ref) error
	// States returns the state of every VM backroom defined, by backroom name.
	States(ctx context.Context) (map[string]State, error)
	Snapshot(ctx context.Context, r Ref, name string) error
	Restore(ctx context.Context, r Ref, name string) error
	DeleteSnapshot(ctx context.Context, r Ref, name string) error
	// Clone defines dst as a copy of src's current disk state, with the same
	// hardware and a disk of its own. The caller has stopped src.
	Clone(ctx context.Context, src Ref, dst Spec) error
	// Screenshot returns a PNG of the guest display.
	Screenshot(ctx context.Context, r Ref) ([]byte, error)
	// Keys sends key transitions, never to the host.
	Keys(ctx context.Context, r Ref, presses []input.Press) error
	// Pointer moves or clicks the guest pointer; button 0 only moves.
	Pointer(ctx context.Context, r Ref, x, y, button int) error
}
