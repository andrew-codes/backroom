package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/agentmux"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/input"
	"github.com/andrew-codes/backroom/internal/remote"
)

// remoteNamePattern is the same DNS-label rule the other drivers use.
var remoteNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// remoteBackend runs guests on a remote hypervisor through a remote.Host: the
// proxmox and libvirt drivers are this type over two hosts. The hypervisor holds
// the guest and its disk; this side keeps only a small record of what the
// definition asked for (exec defaults, copy mounts, provision steps) under
// <home>/remote/<kind>/<name>/. The guest agent is reached through the
// hypervisor's control plane (decision 0033), never by a guest IP address.
type remoteBackend struct {
	kind  string
	home  string
	host  remote.Host
	owner string
	ttl   time.Duration
	now   func() time.Time
	// hashDisk returns the hex SHA-256 of a base disk; tests replace it.
	hashDisk func(path string) (string, error)
	// diskSize reads the size the guest sees of a base disk; tests replace it.
	diskSize func(ctx context.Context, path, format string) (uint64, error)
	// chans starts the helper that holds a guest's agent channel and forwards
	// its ports; tests replace it.
	chans remoteChannel
}

var (
	_ Backend         = (*remoteBackend)(nil)
	_ GracefulStopper = (*remoteBackend)(nil)
	_ Reaper          = (*remoteBackend)(nil)
	_ Reconciler      = (*remoteBackend)(nil)
)

func newRemote(home string, host remote.Host, owner string, ttl time.Duration) *remoteBackend {
	b := &remoteBackend{kind: host.Kind(), home: home, host: host, owner: owner, ttl: ttl, now: time.Now, chans: execChannel{}}
	b.hashDisk = b.cachedDiskSHA256
	b.diskSize = DiskVirtualSize
	return b
}

// Name is the driver name, proxmox or libvirt.
func (b *remoteBackend) Name() string { return b.kind }

// remoteRecord is what this side remembers about a guest.
type remoteRecord struct {
	ID        string    `json:"id"`
	Created   time.Time `json:"created"`
	ImagePath string    `json:"image_path"`
	GuestOS   string    `json:"guest_os,omitempty"`
	// Exec holds the definition's exec defaults: secret references, not values.
	Exec config.ExecDefaults `json:"exec,omitzero"`
	// Mounts are the copy mounts; shares are refused at create.
	Mounts []vmMount `json:"mounts,omitempty"`
	Copied bool      `json:"copied,omitempty"`
	// Ports are the definition's port forwards, bound on 127.0.0.1 by the
	// channel helper while the guest runs.
	Ports []config.Port `json:"ports,omitempty"`
	// Provision are the first-boot steps; Provisioned is set once they all ran.
	Provision   []config.Provision `json:"provision,omitempty"`
	Provisioned bool               `json:"provisioned,omitempty"`
}

func (b *remoteBackend) dir(id string) string { return filepath.Join(b.home, "remote", b.kind, id) }

// load reads the record. A guest this side has no record of (another machine
// created it, or the record was lost) still works for everything that does not
// need the definition, so a missing record is not an error: it returns an empty one.
func (b *remoteBackend) load(id string) (*remoteRecord, error) {
	data, err := os.ReadFile(filepath.Join(b.dir(id), "vm.json")) //nolint:gosec // id validated by the caller
	if errors.Is(err, os.ErrNotExist) {
		return &remoteRecord{ID: id}, nil
	}
	if err != nil {
		return nil, err
	}
	var r remoteRecord
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("read state of vm %q: %w", id, err)
	}
	return &r, nil
}

// recordOf is load for a guest the hypervisor just described. A guest without a
// record here takes its OS from the label its creator put on it.
func (b *remoteBackend) recordOf(g remote.Guest) (*remoteRecord, error) {
	rec, err := b.load(g.Name)
	if err != nil {
		return nil, err
	}
	if rec.GuestOS == "" {
		rec.GuestOS = g.Labels.GuestOS
	}
	return rec, nil
}

func (b *remoteBackend) save(rec *remoteRecord) error {
	dir := b.dir(rec.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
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

// guest finds the backroom guest id that this owner created. A guest of another
// owner is reported as missing: bare names are not a shared namespace, so one
// user's `exec` never lands in another's guest.
func (b *remoteBackend) guest(ctx context.Context, id string) (remote.Guest, error) {
	if err := b.requireOwner(); err != nil {
		return remote.Guest{}, err
	}
	if !remoteNamePattern.MatchString(id) {
		return remote.Guest{}, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	g, err := b.host.Get(ctx, id)
	if err != nil {
		return remote.Guest{}, b.mapErr(err, id)
	}
	if g.Labels.Owner != b.owner {
		return remote.Guest{}, fmt.Errorf("%w: %q belongs to owner %q on this %s host, not to you (%q)", ErrNotFound, id, g.Labels.Owner, b.kind, b.owner)
	}
	return g, nil
}

// requireOwner refuses work that acts on or labels guests when no owner is
// known. Reap and doctor never need one.
func (b *remoteBackend) requireOwner() error {
	if b.owner == "" {
		return fmt.Errorf("no owner label: set %s", remote.EnvOwner)
	}
	return nil
}

// mapErr turns a remote error into the backend error the CLI knows.
func (b *remoteBackend) mapErr(err error, id string) error {
	switch {
	case errors.Is(err, remote.ErrNotFound):
		return fmt.Errorf("%w: %q", ErrNotFound, id)
	case errors.Is(err, remote.ErrExists):
		return fmt.Errorf("%w: %q", ErrExists, id)
	case errors.Is(err, remote.ErrSnapshotNotFound):
		return fmt.Errorf("%w: %w", ErrSnapshotNotFound, err)
	case errors.Is(err, remote.ErrSnapshotExists):
		return fmt.Errorf("%w: %w", ErrSnapshotExists, err)
	case errors.Is(err, remote.ErrUnsupported):
		return fmt.Errorf("%w: %w", ErrNotSupported, err)
	}
	return err
}

// agentClient reaches the guest agent through the hypervisor's control plane.
// While the guest has port forwards, a helper process holds its console (a
// console carries one connection at a time) and every command goes through it;
// without one the command opens the console itself.
//
// Every remote Windows guest is amd64 and has its agent on COM1, which loses
// host to guest lines over about 4 KB (decision 0047), so it gets small chunks.
func (b *remoteBackend) agentClient(rec *remoteRecord) agent.Client {
	c := agent.Client{Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
		if c, ok := dialChannel(ctx, b.dir(rec.ID)); ok {
			return c, nil
		}
		return b.host.DialAgent(ctx, rec.ID)
	}}
	if rec.GuestOS == image.OSWindows {
		c.Chunk = agent.COMChunk
	}
	return c
}

// putClient is agentClient for files going into the guest, and a function that
// releases it. The agent client dials once per chunk, and a dial here is a
// `virsh console` process or a Proxmox console task. With small chunks that is
// hundreds of dials per MiB, so those copies share one console.
func (b *remoteBackend) putClient(rec *remoteRecord) (agent.Client, func()) {
	c := b.agentClient(rec)
	if c.Chunk == 0 {
		return c, func() {}
	}
	c, br := shareConsole(c, -1)
	return c, br.Close
}

// shareConsole puts a broker between c and its console, so that many requests
// share one connection. A COM port drops what its guest has not read when more
// arrives (see agentmux.Broker.Unread), so there the broker holds requests back.
func shareConsole(c agent.Client, idle time.Duration) (agent.Client, *agentmux.Broker) {
	br := agentmux.New(c.Dial, idle)
	br.AskAgain = c.PingEvery
	if c.Chunk > 0 {
		br.Unread = agent.COMLineMax
	}
	c.Dial = br.Dial
	return c, br
}

// channelGuest is the guest a port forwarding helper serves.
type channelGuest struct{ kind, name, os string }

// kernelBoot is nil when the host can boot a bare kernel and initramfs, and
// else the typed not-supported error that says why.
func (b *remoteBackend) kernelBoot() error {
	if kb, ok := b.host.(remote.KernelBooter); ok {
		return b.mapErr(kb.KernelBoot(), "")
	}
	return fmt.Errorf("%w: %s cannot boot a bare kernel and initramfs; use an image with a qcow2 or raw disk", ErrNotSupported, b.kind)
}

// OwnsImages is false: the remote drivers boot the shared bundle's disk.
func (b *remoteBackend) OwnsImages(config.Config) bool { return false }

// checkRemoteSetup refuses what a remote guest cannot do, so the mistake shows
// at create: an image the hypervisor cannot boot, then the definition.
func checkRemoteSetup(kind string, kernelBoot error, m *image.Manifest, c config.Config, diskBytes uint64) error {
	if m.Disk == "" {
		// A bare kernel and initramfs: the host uploads both to storage the
		// hypervisor reads, or says why it cannot.
		if kernelBoot != nil {
			return kernelBoot
		}
		if strings.Contains(m.Cmdline, "console=ttyS0") {
			return fmt.Errorf("the image's kernel command line sends the console to ttyS0, the port the guest agent uses; use console=tty0")
		}
	} else if m.DiskFormat != "qcow2" && m.DiskFormat != "raw" {
		return fmt.Errorf("%s needs a qcow2 or raw disk, the image has %q", kind, m.DiskFormat)
	}
	if err := checkRemoteGuest(kind, m); err != nil {
		return err
	}
	g := BundleGuest(m)
	g.DiskBytes = diskBytes
	return FirstDefinitionError(kind, g, c)
}

// checkRemoteGuest says whether a hypervisor kind can run the image's guest.
// Proxmox VE runs amd64 Linux and Windows guests; libvirt also runs arm64
// Linux guests, natively on an arm64 host and emulated elsewhere.
func checkRemoteGuest(kind string, m *image.Manifest) error {
	switch {
	case m.Arch == "amd64":
		return nil
	case kind == remote.KindLibvirt && m.GuestOS() == "windows":
		return fmt.Errorf("%w: libvirt does not run Windows arm64 guests: the arm64 virt machine has no SATA controller for the boot disk, and the guest agent's virtio-serial port is not reachable through virsh console (follow-up: issue 114)", ErrNotSupported)
	case kind == remote.KindLibvirt:
		return nil
	}
	return fmt.Errorf("%w: %s runs amd64 guests only, the image is %s/%s; run arm64 guests with backend: libvirt", ErrNotSupported, kind, m.GuestOS(), m.Arch)
}

// Create uploads the image's base disk to the hypervisor (once per image) and
// defines a stopped guest over it, labelled so `reap` can find it.
func (b *remoteBackend) Create(ctx context.Context, spec CreateSpec) (VM, error) {
	c := spec.Config
	switch {
	case !remoteNamePattern.MatchString(c.Name):
		return VM{}, fmt.Errorf("invalid vm name %q", c.Name)
	case spec.ImagePath == "":
		return VM{}, errors.New("create: no image path")
	}
	manifest, err := image.LoadManifest(spec.ImagePath)
	if err != nil {
		return VM{}, err
	}
	// Libvirt makes the guest's disk an overlay on the image's, which it cuts
	// to the overlay's size when that is smaller; the definition is judged
	// against the image's size, read here once the format is known to be one
	// libvirt takes.
	var imageDisk uint64
	if b.kind == remote.KindLibvirt && manifest.Disk != "" && (manifest.DiskFormat == "qcow2" || manifest.DiskFormat == "raw") {
		if imageDisk, err = b.diskSize(ctx, filepath.Join(spec.ImagePath, manifest.Disk), manifest.DiskFormat); err != nil {
			return VM{}, fmt.Errorf("read the size of the image's disk: %w", err)
		}
	}
	if err := checkRemoteSetup(b.kind, b.kernelBoot(), manifest, c, imageDisk); err != nil {
		return VM{}, err
	}
	diskBytes := uint64(c.Resources.Disk)
	if b.kind == remote.KindLibvirt {
		g := BundleGuest(manifest)
		g.DiskBytes = imageDisk
		if diskBytes, err = QEMUDiskBytes(g, c.Resources); err != nil {
			return VM{}, err
		}
	}
	mounts, err := resolveMounts(c.Mounts)
	if err != nil {
		return VM{}, err
	}
	if err := b.checkNameFree(ctx, c.Name); err != nil {
		return VM{}, err
	}
	cs := remote.CreateSpec{
		Name: c.Name, CPUs: c.Resources.CPUs, MemoryMiB: uint64(c.Resources.Memory / config.MiB),
		DiskBytes: diskBytes, Network: c.Network.Mode != config.NetworkNone,
		GuestOS: manifest.GuestOS(), Arch: manifest.Arch,
	}
	if manifest.Disk != "" {
		cs.Disk = filepath.Join(spec.ImagePath, manifest.Disk)
		cs.DiskFormat = manifest.DiskFormat
		if cs.DiskSHA256, err = b.hashDisk(cs.Disk); err != nil {
			return VM{}, fmt.Errorf("read base disk: %w", err)
		}
	} else {
		cs.Kernel, cs.Cmdline = filepath.Join(spec.ImagePath, manifest.Kernel), manifest.Cmdline
		if cs.KernelSHA256, err = b.hashDisk(cs.Kernel); err != nil {
			return VM{}, fmt.Errorf("read kernel: %w", err)
		}
		if manifest.Initrd != "" {
			cs.Initrd = filepath.Join(spec.ImagePath, manifest.Initrd)
			if cs.InitrdSHA256, err = b.hashDisk(cs.Initrd); err != nil {
				return VM{}, fmt.Errorf("read initrd: %w", err)
			}
		}
	}
	if err := b.requireOwner(); err != nil {
		return VM{}, err
	}
	labels := remote.NewLabels(b.owner, b.now(), b.ttl)
	labels.GuestOS = manifest.GuestOS()
	cs.Labels = labels
	err = b.host.Create(ctx, cs)
	if err != nil {
		return VM{}, fmt.Errorf("create vm: %w", b.mapErr(err, c.Name))
	}
	rec := &remoteRecord{
		ID: c.Name, Created: labels.Created, ImagePath: spec.ImagePath, GuestOS: manifest.GuestOS(),
		Exec: c.ExecDefaults(), Mounts: mounts, Provision: c.Provision, Ports: c.Ports,
	}
	if err := b.save(rec); err != nil {
		_ = b.host.Delete(context.WithoutCancel(ctx), c.Name)
		return VM{}, err
	}
	return VM{ID: c.Name, Name: c.Name}, nil
}

// Start boots the guest and returns once the guest agent answers through the
// control plane, so exec works as soon as it returns. It is a no-op for a guest
// that is already running.
func (b *remoteBackend) Start(ctx context.Context, id string) error {
	g, err := b.guest(ctx, id)
	if err != nil {
		return fmt.Errorf("start vm: find the guest on the %s host: %w", b.kind, err)
	}
	rec, err := b.recordOf(g)
	if err != nil {
		return err
	}
	if g.State == remote.StateRunning {
		return b.forwardPorts(ctx, rec)
	}
	if err := b.host.Start(ctx, id); err != nil {
		return fmt.Errorf("start vm: %w", b.mapErr(err, id))
	}
	if err := b.agentClient(rec).WaitReady(ctx, bootTimeoutFor(rec.GuestOS)); err != nil {
		report := b.diagnose(ctx, id)
		if os.Getenv(EnvKeepFailed) == "" {
			_ = b.Stop(context.WithoutCancel(ctx), id)
		} else {
			report += fmt.Sprintf("\n%s is set: the guest %q is left running on the %s host; remove it with `backroom down %s`", EnvKeepFailed, id, b.kind, id)
		}
		return Booted(fmt.Errorf("guest did not become ready: %w\nthe image must run the backroom agent on the guest's first serial port; see docs/backends/%s.md\n%s", err, b.kind, report))
	}
	if err := b.setup(ctx, rec); err != nil {
		_ = b.Stop(context.WithoutCancel(ctx), id)
		return Booted(err)
	}
	if err := b.forwardPorts(ctx, rec); err != nil {
		_ = b.Stop(context.WithoutCancel(ctx), id)
		return Booted(err)
	}
	return nil
}

// EnvKeepFailed, when set, leaves a guest that booted but never answered
// running instead of stopping it, so its console can be read in the
// hypervisor's UI.
const EnvKeepFailed = "BACKROOM_KEEP_FAILED"

// EnvDiagDir names the directory a failed boot's console screenshot is saved
// in; it defaults to the guest's own record directory.
const EnvDiagDir = "BACKROOM_DIAG_DIR"

// diagnose describes a guest whose agent did not answer: what the hypervisor
// knows about it, and a screenshot of its console saved to a file. It is best
// effort and needs no secret.
func (b *remoteBackend) diagnose(ctx context.Context, id string) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	var out []string
	if d, ok := b.host.(remote.Diagnoser); ok {
		out = append(out, d.Diagnose(ctx, id))
	}
	png, err := b.host.Screenshot(ctx, id)
	if err != nil {
		out = append(out, fmt.Sprintf("console screenshot: %v", err))
		return strings.Join(out, "\n")
	}
	dir := os.Getenv(EnvDiagDir)
	if dir == "" {
		dir = b.dir(id)
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-console-%d.png", id, time.Now().Unix()))
	// The operator names this directory (BACKROOM_DIAG_DIR) and the file name is ours.
	werr := os.MkdirAll(dir, 0o700) //nolint:gosec // G703: operator-chosen output directory
	if werr == nil {
		werr = os.WriteFile(path, png, 0o600) //nolint:gosec // G703: operator-chosen output directory
	}
	if werr != nil {
		out = append(out, fmt.Sprintf("console screenshot taken (%d bytes) but not saved: %v", len(png), werr))
	} else {
		out = append(out, "console screenshot saved to "+path)
	}
	return strings.Join(out, "\n")
}

// forwardPorts starts the helper that binds the guest's ports on 127.0.0.1 and
// carries each connection through the agent channel, unless it already runs.
// It runs after setup, so the copy and provision steps never compete with it
// for the console.
func (b *remoteBackend) forwardPorts(ctx context.Context, rec *remoteRecord) error {
	forwards := remoteForwards(rec.Ports)
	if len(forwards) == 0 || channelAlive(b.dir(rec.ID)) {
		return nil
	}
	if _, err := b.chans.Start(ctx, b.dir(rec.ID), channelGuest{kind: b.kind, name: rec.ID, os: rec.GuestOS}, forwards); err != nil {
		return fmt.Errorf("port forwards: %w", err)
	}
	return nil
}

// Reconcile brings back the port forwarding helper of a guest that runs, as it
// stops with the host while the guest stays up on the hypervisor.
func (b *remoteBackend) Reconcile(ctx context.Context, id string) error {
	g, err := b.guest(ctx, id)
	if err != nil || g.State != remote.StateRunning {
		return err
	}
	rec, err := b.load(id)
	if err != nil {
		return err
	}
	return b.forwardPorts(ctx, rec)
}

// setup copies the copy mounts and runs the provision steps, each once.
func (b *remoteBackend) setup(ctx context.Context, rec *remoteRecord) error {
	guestOS := rec.GuestOS
	if guestOS == "" {
		guestOS = image.OSLinux
	}
	if !rec.Copied {
		copied, err := b.copyMounts(ctx, rec, guestOS)
		if err != nil {
			return err
		}
		if copied {
			rec.Copied = true
			if err := b.save(rec); err != nil {
				return err
			}
		}
	}
	if rec.Provisioned || len(rec.Provision) == 0 {
		return nil
	}
	if err := runProvision(ctx, b.agentClient(rec), guestOS, rec.Provision); err != nil {
		return err
	}
	rec.Provisioned = true
	return b.save(rec)
}

// copyMounts puts every copy mount into the guest and reports whether there was one.
func (b *remoteBackend) copyMounts(ctx context.Context, rec *remoteRecord, guestOS string) (bool, error) {
	client, release := b.putClient(rec)
	defer release()
	copied := false
	for _, mt := range rec.Mounts {
		if !mt.isCopy() {
			continue
		}
		copied = true
		if err := copyMount(ctx, client, guestOS, mt); err != nil {
			return false, fmt.Errorf("copy %s to %s: %w", mt.Source, mt.Target, err)
		}
	}
	return copied, nil
}

// Stop powers the guest off at once, like pulling the plug.
func (b *remoteBackend) Stop(ctx context.Context, id string) error {
	if _, err := b.guest(ctx, id); err != nil {
		return err
	}
	stopChannel(b.dir(id))
	if err := b.host.Stop(ctx, id); err != nil {
		return fmt.Errorf("stop vm: %w", b.mapErr(err, id))
	}
	return nil
}

// StopGraceful asks the guest OS to shut down through the hypervisor, waits up
// to grace, then powers it off.
func (b *remoteBackend) StopGraceful(ctx context.Context, id string, grace time.Duration) error {
	if _, err := b.guest(ctx, id); err != nil {
		return err
	}
	stopChannel(b.dir(id))
	if err := b.host.Shutdown(ctx, id, grace); err != nil {
		return fmt.Errorf("shut down vm: %w", b.mapErr(err, id))
	}
	return nil
}

// Delete removes the guest, its disks and the local record. A guest already
// gone from the hypervisor is not an error; only the record is cleaned up.
func (b *remoteBackend) Delete(ctx context.Context, id string) error {
	if _, err := b.guest(ctx, id); err != nil {
		if errors.Is(err, ErrNotFound) && remoteNamePattern.MatchString(id) {
			if _, herr := b.host.Get(ctx, id); errors.Is(herr, remote.ErrNotFound) {
				return os.RemoveAll(b.dir(id))
			}
		}
		return err
	}
	stopChannel(b.dir(id))
	if err := b.host.Delete(ctx, id); err != nil && !errors.Is(err, remote.ErrNotFound) {
		return fmt.Errorf("delete vm: %w", b.mapErr(err, id))
	}
	return os.RemoveAll(b.dir(id))
}

func (b *remoteBackend) requireRunning(ctx context.Context, id string) (remote.Guest, error) {
	g, err := b.guest(ctx, id)
	if err != nil {
		return remote.Guest{}, err
	}
	if g.State != remote.StateRunning {
		return remote.Guest{}, fmt.Errorf("vm %q is not running", id)
	}
	return g, nil
}

// runningRecord is the record of a guest that runs, for work through its agent.
func (b *remoteBackend) runningRecord(ctx context.Context, id string) (*remoteRecord, error) {
	g, err := b.requireRunning(ctx, id)
	if err != nil {
		return nil, err
	}
	return b.recordOf(g)
}

func (b *remoteBackend) requireStopped(ctx context.Context, id string) (remote.Guest, error) {
	g, err := b.guest(ctx, id)
	if err != nil {
		return remote.Guest{}, err
	}
	if g.State == remote.StateRunning {
		return remote.Guest{}, fmt.Errorf("%w: %q", ErrRunning, id)
	}
	return g, nil
}

// Exec runs a command in the guest through the agent and waits for it.
func (b *remoteBackend) Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error) {
	rec, err := b.runningRecord(ctx, id)
	if err != nil {
		return ExecResult{}, err
	}
	if req, err = applyExecDefaults(rec.Exec, req); err != nil {
		return ExecResult{}, err
	}
	resp, err := b.agentClient(rec).Exec(ctx, req.Command, req.Env, req.Dir, req.User)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ExitCode: resp.ExitCode, Stdout: resp.Stdout, Stderr: resp.Stderr}, nil
}

// ExecStream runs a command in the guest through the agent and streams its
// output, with stdin and a terminal when the request asks for them.
func (b *remoteBackend) ExecStream(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	rec, err := b.runningRecord(ctx, id)
	if err != nil {
		return 0, err
	}
	if req, err = applyExecDefaults(rec.Exec, req); err != nil {
		return 0, err
	}
	return execStreamIO(ctx, b.agentClient(rec), req, stdout, stderr)
}

// Copy moves a file or directory between host and guest through the agent.
func (b *remoteBackend) Copy(ctx context.Context, id string, req CopyRequest) error {
	rec, err := b.runningRecord(ctx, id)
	if err != nil {
		return err
	}
	if req.ToGuest {
		client, release := b.putClient(rec)
		defer release()
		return client.Put(ctx, req.HostPath, req.GuestPath)
	}
	return b.agentClient(rec).Get(ctx, req.GuestPath, req.HostPath)
}

// Snapshot records the stopped guest's disk state under name on the hypervisor.
func (b *remoteBackend) Snapshot(ctx context.Context, id, name string) (Snapshot, error) {
	if _, err := b.requireStopped(ctx, id); err != nil {
		return Snapshot{}, err
	}
	if err := b.host.Snapshot(ctx, id, name); err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: %w", b.mapErr(err, id))
	}
	snaps, err := b.Snapshots(ctx, id)
	if err != nil {
		return Snapshot{}, err
	}
	for _, s := range snaps {
		if s.Name == name {
			return s, nil
		}
	}
	return Snapshot{ID: name, Name: name}, nil
}

// Snapshots lists the guest's snapshots, oldest first.
func (b *remoteBackend) Snapshots(ctx context.Context, id string) ([]Snapshot, error) {
	if _, err := b.guest(ctx, id); err != nil {
		return nil, err
	}
	snaps, err := b.host.Snapshots(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("snapshots: %w", b.mapErr(err, id))
	}
	out := make([]Snapshot, 0, len(snaps))
	for _, s := range snaps {
		out = append(out, Snapshot{ID: s.Name, Name: s.Name, Created: s.Created})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out, nil
}

// Restore returns the stopped guest's disk to the named snapshot.
func (b *remoteBackend) Restore(ctx context.Context, id, name string) error {
	if _, err := b.requireStopped(ctx, id); err != nil {
		return err
	}
	if err := b.host.Restore(ctx, id, name); err != nil {
		return fmt.Errorf("restore: %w", b.mapErr(err, id))
	}
	return nil
}

// DeleteSnapshot removes a snapshot and frees the space only it used.
func (b *remoteBackend) DeleteSnapshot(ctx context.Context, id, name string) error {
	if _, err := b.guest(ctx, id); err != nil {
		return err
	}
	if err := b.host.DeleteSnapshot(ctx, id, name); err != nil {
		return fmt.Errorf("delete snapshot: %w", b.mapErr(err, id))
	}
	return nil
}

// Clone creates the stopped guest name from a copy of id's disk. The copy is
// made on the hypervisor, copy-on-write where its storage supports that.
func (b *remoteBackend) Clone(ctx context.Context, id, name string) (VM, error) {
	if !remoteNamePattern.MatchString(name) {
		return VM{}, fmt.Errorf("invalid vm name %q", name)
	}
	parent, err := b.requireStopped(ctx, id)
	if err != nil {
		return VM{}, err
	}
	if err := b.checkNameFree(ctx, name); err != nil {
		return VM{}, err
	}
	rec, err := b.recordOf(parent)
	if err != nil {
		return VM{}, err
	}
	if err := b.requireOwner(); err != nil {
		return VM{}, err
	}
	labels := remote.NewLabels(b.owner, b.now(), b.ttl)
	labels.GuestOS = rec.GuestOS
	if err := b.host.Clone(ctx, id, name, labels); err != nil {
		return VM{}, fmt.Errorf("clone: %w", b.mapErr(err, id))
	}
	child := *rec
	// The clone binds no ports: its host ports are the parent's.
	child.ID, child.Created, child.Ports = name, labels.Created, nil
	if err := b.save(&child); err != nil {
		_ = b.host.Delete(context.WithoutCancel(ctx), name)
		return VM{}, err
	}
	return VM{ID: name, Name: name}, nil
}

// Status reports the guest's state as the hypervisor sees it.
func (b *remoteBackend) Status(ctx context.Context, id string) (Status, error) {
	g, err := b.guest(ctx, id)
	if err != nil {
		return Status{}, err
	}
	return statusOf(g), nil
}

func statusOf(g remote.Guest) Status {
	st := StateUnknown
	switch g.State {
	case remote.StateRunning:
		st = StateRunning
	case remote.StateStopped:
		st = StateStopped
	}
	return Status{VM: VM{ID: g.Name, Name: g.Name}, State: st, Addr: g.Addr}
}

// List returns this owner's guests on the hypervisor, sorted by name.
func (b *remoteBackend) List(ctx context.Context) ([]Status, error) {
	if err := b.requireOwner(); err != nil {
		return nil, err
	}
	gs, err := b.host.List(ctx)
	if err != nil {
		return nil, b.mapErr(err, "")
	}
	out := []Status{}
	for _, g := range gs {
		if g.Labels.Owner == b.owner {
			out = append(out, statusOf(g))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].VM.Name < out[j].VM.Name })
	return out, nil
}

// Screenshot captures the guest display as PNG, where the hypervisor can.
func (b *remoteBackend) Screenshot(ctx context.Context, id string) ([]byte, error) {
	if _, err := b.requireRunning(ctx, id); err != nil {
		return nil, err
	}
	png, err := b.host.Screenshot(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("screenshot: %w", b.mapErr(err, id))
	}
	return png, nil
}

// Input sends guest-only keyboard or pointer input, where the hypervisor can.
func (b *remoteBackend) Input(ctx context.Context, id string, ev InputEvent) error {
	if err := validateInput(ev); err != nil {
		return err
	}
	if _, err := b.requireRunning(ctx, id); err != nil {
		return err
	}
	if ev.Kind == input.KindClick && ev.Button == "" {
		ev.Button = input.ButtonLeft
	}
	err := b.host.Input(ctx, id, remote.InputEvent{Kind: ev.Kind, Keys: ev.Keys, X: ev.X, Y: ev.Y, Button: ev.Button})
	if err != nil {
		return fmt.Errorf("input: %w", b.mapErr(err, id))
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // the bundle's disk, resolved by the image store
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// cachedDiskSHA256 hashes a base disk once: the digest is remembered under the
// home directory, keyed by the file's size and modification time, because a
// multi-gigabyte image would otherwise be read in full on every create.
func (b *remoteBackend) cachedDiskSHA256(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d", path, fi.Size(), fi.ModTime().UnixNano())))
	cache := filepath.Join(b.home, "remote", "hashes", hex.EncodeToString(key[:16]))
	if data, err := os.ReadFile(cache); err == nil && len(data) == sha256.Size*2 { //nolint:gosec // path built from a digest
		return string(data), nil
	}
	sum, err := fileSHA256(path)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(cache), 0o700); err == nil {
		_ = os.WriteFile(cache, []byte(sum), 0o600)
	}
	return sum, nil
}

// Pause is not supported on a remote hypervisor: freezing a shared lab guest
// is left to its operators. The guest check keeps the owner isolation rule.
func (b *remoteBackend) Pause(ctx context.Context, id string) error {
	if _, err := b.guest(ctx, id); err != nil {
		return err
	}
	return fmt.Errorf("%w: pause is not available on a %s host", ErrNotSupported, b.kind)
}

// Resume is not supported on a remote hypervisor; see Pause.
func (b *remoteBackend) Resume(ctx context.Context, id string) error {
	if _, err := b.guest(ctx, id); err != nil {
		return err
	}
	return fmt.Errorf("%w: resume is not available on a %s host", ErrNotSupported, b.kind)
}

// remoteForwards expands the definition's port entries, one forward per port.
func remoteForwards(ports []config.Port) []config.Forward {
	var out []config.Forward
	for _, p := range ports {
		out = append(out, p.Forwards()...)
	}
	return out
}
