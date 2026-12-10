// Package remote holds the platform-neutral pieces of the remote drivers: the
// Host interface one hypervisor API implements, the labels that mark a guest as
// backroom's and say when it expires, and the connection profile read from the
// environment or a credentials file. The Proxmox and libvirt hosts live in
// subpackages-free files of this package; the driver that turns a Host into a
// backend.Backend is internal/backend/remote.go. Nothing here imports backend.
package remote

import (
	"context"
	"errors"
	"io"
	"time"
)

// Kinds of remote hypervisor. They are also the driver names a definition
// selects with its backend field.
const (
	KindProxmox = "proxmox"
	KindLibvirt = "libvirt"
)

// Guest operating systems and architectures a CreateSpec names. They are the
// image manifest's values.
const (
	OSLinux    = "linux"
	OSWindows  = "windows"
	ArchAMD64  = "amd64"
	ArchARM64  = "arm64"
	DiskSATA   = "sata"
	DiskSCSI   = "scsi"
	DiskVirtio = "virtio"
	NICE1000E  = "e1000e"
	NICVirtio  = "virtio"
)

// Errors every Host returns, wrapped with context. The driver maps them to the
// matching backend errors.
var (
	// ErrNotFound means the hypervisor has no backroom guest of that name.
	ErrNotFound = errors.New("guest not found")
	// ErrExists means a guest of that name already exists.
	ErrExists = errors.New("guest already exists")
	// ErrSnapshotNotFound means the guest has no snapshot of that name.
	ErrSnapshotNotFound = errors.New("snapshot not found")
	// ErrSnapshotExists means the guest already has a snapshot of that name.
	ErrSnapshotExists = errors.New("snapshot already exists")
	// ErrUnsupported means this hypervisor cannot do the operation at all, for
	// example a screenshot on Proxmox, which has no API for one.
	ErrUnsupported = errors.New("not supported by this hypervisor")
)

// State is the power state of a guest.
type State string

// Power states a Host reports.
const (
	StateRunning State = "running"
	StateStopped State = "stopped"
	StateUnknown State = "unknown"
)

// Guest is one backroom guest on the hypervisor.
type Guest struct {
	// Name is the backroom name; it is also the ID of the backend VM.
	Name string
	// ID is the hypervisor's own identifier for this one guest: the Proxmox
	// vmid, the libvirt domain name. Unlike Name it is unique, so DeleteGuest
	// can act on one of several guests that share a name.
	ID    string
	State State
	// Addr is the guest address when the hypervisor knows it, else empty.
	Addr   string
	Labels Labels
}

// CreateSpec is what a Host needs to define a guest from an image's base disk.
type CreateSpec struct {
	Name      string
	CPUs      int
	MemoryMiB uint64
	// DiskBytes is the size the guest disk is grown to; never smaller than the
	// base disk.
	DiskBytes uint64
	// Disk is the host path of the image's base disk and DiskFormat its format
	// (qcow2 or raw). DiskSHA256 is the hex digest of that file; a Host caches
	// the uploaded disk under it so a second guest from the same image does not
	// upload again.
	Disk       string
	DiskFormat string
	DiskSHA256 string
	// Kernel, Initrd and Cmdline boot a bare kernel instead of the disk's boot
	// sector (the `minimal` image). Kernel and Initrd are host paths, keyed by
	// KernelSHA256 and InitrdSHA256 the way the disk is. A Host that sees them
	// uploads both to storage the hypervisor can read and boots from there. With
	// no Disk, the guest gets a blank DiskBytes disk, so snapshots still work.
	Kernel       string
	Initrd       string
	Cmdline      string
	KernelSHA256 string
	InitrdSHA256 string
	// GuestOS and Arch say what the disk boots: OSLinux or OSWindows, ArchAMD64
	// or ArchARM64; empty means linux/amd64. A Windows guest gets UEFI, a
	// virtual TPM 2.0 and the agent on COM1; an arm64 guest gets UEFI and the
	// agent on its PL011 serial port.
	GuestOS string
	Arch    string
	// Network is false for network.mode none: the guest gets no network device.
	Network bool
	Labels  Labels
}

// Windows reports whether the guest runs Windows.
func (s CreateSpec) Windows() bool { return s.GuestOS == OSWindows }

// ARM64 reports whether the guest is an arm64 one.
func (s CreateSpec) ARM64() bool { return s.Arch == ArchARM64 }

// GuestChecker is implemented by a Host that can say, before a guest exists,
// whether it can run one of this kind: firmware, TPM and emulator present.
type GuestChecker interface {
	// CheckGuest returns nil when the hypervisor can create and boot a guest of
	// this OS and architecture, else an error naming what is missing.
	CheckGuest(ctx context.Context, guestOS, arch string) error
}

// Snapshot is one named disk snapshot of a guest.
type Snapshot struct {
	Name    string
	Created time.Time
}

// InputEvent is guest-only keyboard or pointer input; see backend.InputEvent.
type InputEvent struct {
	Kind   string // "key", "type", "click" or "move"
	Keys   string
	X, Y   int
	Button string
}

// KernelBooter is implemented by a Host to say whether it can boot a bare
// kernel and initramfs. KernelBoot returns nil when it can and an error
// wrapping ErrUnsupported that says why not (and what to do instead) when it
// cannot. A Host that does not implement it cannot.
type KernelBooter interface {
	KernelBoot() error
}

// Diagnoser is a Host that can describe a guest that booted but whose agent
// never answered: its configuration as the hypervisor sees it and the log of
// the last console relay. The text holds no secret.
type Diagnoser interface {
	Diagnose(ctx context.Context, name string) string
}

// Host is one hypervisor reached over the network. Every method is safe to
// call from one goroutine. Guests are found by Name among the guests that
// carry backroom's label; a guest without it is never touched.
type Host interface {
	// Kind is KindProxmox or KindLibvirt.
	Kind() string
	// Check proves the control plane answers: it is reachable, the TLS identity
	// verifies, the credentials are accepted and the settings the driver needs
	// (node, storage, pool) exist.
	Check(ctx context.Context) error
	// Create defines a stopped guest with a disk of the image's contents.
	Create(ctx context.Context, spec CreateSpec) error
	Start(ctx context.Context, name string) error
	// Stop powers the guest off at once.
	Stop(ctx context.Context, name string) error
	// Shutdown asks the guest OS to shut down and waits up to grace, then powers it off.
	Shutdown(ctx context.Context, name string, grace time.Duration) error
	// Delete removes the guest and every disk it owns, stopping it first.
	Delete(ctx context.Context, name string) error
	// DeleteGuest removes the one guest g.ID names, as Delete does, even when
	// other guests share its name. It is the path `reap` takes, because Delete
	// refuses a name that two guests carry. A guest already gone is ErrNotFound,
	// and one whose ID now belongs to a different guest or one without the
	// backroom label is never touched.
	DeleteGuest(ctx context.Context, g Guest) error
	Get(ctx context.Context, name string) (Guest, error)
	// List returns every backroom guest on the hypervisor, whoever created it.
	List(ctx context.Context) ([]Guest, error)
	// Snapshot, Restore and Clone act on a stopped guest.
	Snapshot(ctx context.Context, name, snap string) error
	Snapshots(ctx context.Context, name string) ([]Snapshot, error)
	Restore(ctx context.Context, name, snap string) error
	DeleteSnapshot(ctx context.Context, name, snap string) error
	// Clone creates newName from a copy of name's disk, stopped, with labels.
	Clone(ctx context.Context, name, newName string, labels Labels) error
	// DialAgent opens one connection to the guest agent over the network path:
	// the guest's first serial port, relayed by the hypervisor's control plane.
	DialAgent(ctx context.Context, name string) (io.ReadWriteCloser, error)
	// Screenshot returns a PNG of the guest display, or ErrUnsupported.
	Screenshot(ctx context.Context, name string) ([]byte, error)
	// Input sends guest-only input, or returns ErrUnsupported.
	Input(ctx context.Context, name string, ev InputEvent) error
}
