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
	"sort"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/desktop"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/input"
	"github.com/andrew-codes/backroom/internal/paths"
)

// desktopNamePattern is the DNS-label rule every driver uses for a VM name.
var desktopNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// desktopMaxSocketPath is the shortest sun_path limit among Linux and the BSDs,
// less the terminating NUL, so a VM directory that fits works everywhere.
const desktopMaxSocketPath = 100

// desktopBackend is the driver for the desktop hypervisors, VirtualBox and
// VMware (decision 0027). Each VM has its own full disk copy in
// <home>/<driver>/<name>/, the hypervisor's own definition of it, and the guest
// agent on COM1 as a unix socket in that directory (a named pipe on Windows),
// so exec, streaming, stdin, tty and cp work exactly as on the other drivers
// without Guest Additions or VMware Tools. Everything hypervisor-specific is
// behind desktop.Control.
type desktopBackend struct {
	stub
	home string
	ctl  desktop.Control
	// pipes reports a Windows host: the agent is a named pipe reached by dial.
	pipes bool
	dial  pipeDialer
	// statePoll is how often Start and StopGraceful ask the hypervisor.
	statePoll time.Duration
}

func newDesktop(home string, ctl desktop.Control, pipes bool, dial pipeDialer) *desktopBackend {
	return &desktopBackend{stub: stub{name: ctl.Name()}, home: home, ctl: ctl, pipes: pipes, dial: dial, statePoll: 2 * time.Second}
}

var (
	_ Backend         = (*desktopBackend)(nil)
	_ GracefulStopper = (*desktopBackend)(nil)
)

type desktopRecord struct {
	ID        string              `json:"id"`
	Created   time.Time           `json:"created"`
	ImagePath string              `json:"image_path"`
	GuestOS   string              `json:"guest_os"`
	CPUs      int                 `json:"cpus"`
	MemoryMiB uint64              `json:"memory_mib"`
	Exec      config.ExecDefaults `json:"exec,omitzero"`
	// Mounts are copy mounts only: shares need guest drivers these hypervisors
	// do not give the agent.
	Mounts []vmMount `json:"mounts,omitempty"`
	// Copied is set once the copy mounts were made on first boot.
	Copied      bool               `json:"copied,omitempty"`
	Ports       []config.Port      `json:"ports,omitempty"`
	Provision   []config.Provision `json:"provision,omitempty"`
	Provisioned bool               `json:"provisioned,omitempty"`
	State       State              `json:"state"`
	// diskChain holds the snapshot names, times and first-boot state. The disk
	// state itself is the hypervisor's snapshot of the same name.
	diskChain
}

// root is the directory of this driver's VMs. It is not <home>/vms, which the
// qemu driver reads as its own: a record there would be taken for a qemu VM.
func (b *desktopBackend) root() string { return paths.Driver(b.home, b.ctl.Name()) }

func (b *desktopBackend) vmDir(id string) string { return filepath.Join(b.root(), id) }
func (b *desktopBackend) ref(id string) desktop.Ref {
	return desktop.Ref{ID: id, Dir: b.vmDir(id)}
}

func (b *desktopBackend) load(id string) (*desktopRecord, string, error) {
	if !desktopNamePattern.MatchString(id) {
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
	var rec desktopRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, "", fmt.Errorf("read state of vm %q: %w", id, err)
	}
	return &rec, dir, nil
}

func (b *desktopBackend) save(dir string, rec *desktopRecord) error {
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

// endpoint is the host end of the VM's agent channel.
func (b *desktopBackend) endpoint(id, dir string) string {
	if b.pipes {
		return `\\.\pipe\backroom-` + b.ctl.Name() + "-" + id
	}
	return filepath.Join(dir, "agent.sock")
}

func (b *desktopBackend) agentClient(id, dir string) agent.Client {
	ep := b.endpoint(id, dir)
	if b.pipes {
		return agent.Client{Dial: func(ctx context.Context) (io.ReadWriteCloser, error) { return b.dial(ctx, ep) }}
	}
	return agent.Client{Socket: ep}
}

// checkDesktopMounts refuses what a desktop hypervisor cannot bring in: only
// copies, because a share needs Guest Additions or VMware Tools in the image.
func checkDesktopMounts(guestOS string, mounts []config.Mount, driver string) error {
	if err := checkMounts(guestOS, mounts, ", and "+driver+" shares need its guest tools in the image"); err != nil {
		return err
	}
	for i, m := range mounts {
		if m.Mode != config.MountCopy {
			return fmt.Errorf("mounts[%d]: %s has no share mounts (they need its guest tools in the image); use mode: copy: %w", i, driver, ErrNotSupported)
		}
	}
	return nil
}

// Create defines the VM and its disk. It does not start it.
func (b *desktopBackend) Create(ctx context.Context, spec CreateSpec) (VM, error) {
	c := spec.Config
	switch {
	case !desktopNamePattern.MatchString(c.Name):
		return VM{}, fmt.Errorf("invalid vm name %q", c.Name)
	case spec.ImagePath == "":
		return VM{}, errors.New("create: no image path")
	}
	manifest, err := image.LoadManifest(spec.ImagePath)
	if err != nil {
		return VM{}, err
	}
	if err := b.ctl.CheckImage(manifest); err != nil {
		return VM{}, err
	}
	if err := b.ctl.CheckConfig(c); err != nil {
		return VM{}, err
	}
	if err := checkDisplay("the "+b.ctl.Name()+" driver", c.Display, guestPicksSize, 1); err != nil {
		return VM{}, err
	}
	if err := checkDesktopMounts(manifest.GuestOS(), c.Mounts, b.ctl.Name()); err != nil {
		return VM{}, err
	}
	if err := checkProvision(manifest.GuestOS(), c.Provision); err != nil {
		return VM{}, err
	}
	mounts, err := resolveMounts(c.Mounts)
	if err != nil {
		return VM{}, err
	}
	dir := b.vmDir(c.Name)
	if !b.pipes && len(b.endpoint(c.Name, dir)) > desktopMaxSocketPath {
		return VM{}, fmt.Errorf("the state directory %q is too long for the agent socket (%d chars max); set BACKROOM_HOME to a shorter path", dir, desktopMaxSocketPath)
	}
	states, err := b.ctl.States(ctx)
	if err != nil {
		return VM{}, err
	}
	if _, taken := states[c.Name]; taken {
		return VM{}, fmt.Errorf("%w: %q", ErrExists, c.Name)
	}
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

	disk := filepath.Join(dir, b.ctl.DiskFile(manifest))
	if err := b.ctl.MakeDisk(ctx, filepath.Join(spec.ImagePath, manifest.Disk), disk, manifest); err != nil {
		return VM{}, fmt.Errorf("create disk: %w", err)
	}
	def := desktop.Spec{
		Ref: b.ref(c.Name), Disk: disk, CPUs: c.Resources.CPUs, MemoryMiB: uint64(c.Resources.Memory / config.MiB),
		Arch: manifest.Arch, GuestOS: manifest.GuestOS(), NoNetwork: c.Network.Mode == config.NetworkNone,
		Agent: b.endpoint(c.Name, dir), Forwards: c.Forwards(),
	}
	if err := b.ctl.Define(ctx, def); err != nil {
		return VM{}, fmt.Errorf("create vm: %w", err)
	}
	rec := &desktopRecord{
		ID: c.Name, Created: time.Now().UTC(), ImagePath: spec.ImagePath, GuestOS: manifest.GuestOS(),
		CPUs: c.Resources.CPUs, MemoryMiB: def.MemoryMiB, Exec: c.ExecDefaults(), State: StateCreated,
		Mounts: mounts, Ports: c.Ports, Provision: c.Provision,
	}
	if err := b.save(dir, rec); err != nil {
		_ = b.ctl.Remove(context.WithoutCancel(ctx), b.ref(c.Name))
		return VM{}, err
	}
	ok = true
	return VM{ID: c.Name, Name: c.Name}, nil
}

// hostState is the hypervisor's state of the VM, or "" when it has none.
func (b *desktopBackend) hostState(ctx context.Context, id string) (desktop.State, error) {
	states, err := b.ctl.States(ctx)
	if err != nil {
		return "", err
	}
	return states[id], nil
}

// Start boots the VM and returns once the guest agent answers. It is a no-op
// for a VM that is already running.
func (b *desktopBackend) Start(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	state, err := b.hostState(ctx, id)
	if err != nil {
		return err
	}
	switch state {
	case desktop.StateRunning:
		return nil
	case "":
		return fmt.Errorf("vm %q is missing from %s; delete it with `backroom down` and run `backroom up` again", id, b.ctl.Name())
	case desktop.StateOther:
		return fmt.Errorf("vm %q is paused, saved or changing state in %s; make it stop there, then start it again", id, b.ctl.Name())
	}
	if err := b.ctl.Start(ctx, b.ref(id)); err != nil {
		return fmt.Errorf("start vm: %w", err)
	}

	// Stop waiting early if the VM turns itself off (for example a crash).
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		for {
			select {
			case <-waitCtx.Done():
				return
			case <-time.After(b.statePoll):
			}
			if s, err := b.hostState(waitCtx, id); err == nil && s == desktop.StateOff {
				cancel()
				return
			}
		}
	}()
	client := b.agentClient(id, dir)
	if err := client.WaitReady(waitCtx, bootTimeout()); err != nil {
		_ = b.Stop(context.WithoutCancel(ctx), id)
		return Booted(fmt.Errorf("guest did not become ready: %w\nthe image must run the backroom agent on the first serial port (COM1 or ttyS0); see docs/backends", err))
	}
	if err := b.setup(ctx, rec, dir, client); err != nil {
		_ = b.Stop(context.WithoutCancel(ctx), id)
		return Booted(err)
	}
	rec.State = StateRunning
	return Booted(b.save(dir, rec))
}

// setup makes the copy mounts and runs the provision steps, on the first boot
// only. The first failure fails Start, which stops the VM; the next Start
// repeats whatever was not recorded as done.
func (b *desktopBackend) setup(ctx context.Context, rec *desktopRecord, dir string, client agent.Client) error {
	if !rec.Copied {
		copied := false
		for _, mt := range rec.Mounts {
			copied = true
			if err := copyMount(ctx, client, rec.GuestOS, mt); err != nil {
				return fmt.Errorf("copy %s to %s: %w", mt.Source, mt.Target, err)
			}
		}
		if copied {
			rec.Copied = true
			if err := b.save(dir, rec); err != nil {
				return err
			}
		}
	}
	if rec.Provisioned || len(rec.Provision) == 0 {
		return nil
	}
	if err := runProvision(ctx, client, rec.GuestOS, rec.Provision); err != nil {
		return err
	}
	rec.Provisioned = true
	return b.save(dir, rec)
}

// Stop turns the VM off immediately, like pulling the plug; VMs are
// ephemeral, so the guest gets no chance to flush.
func (b *desktopBackend) Stop(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if err := b.ctl.PowerOff(ctx, b.ref(id)); err != nil {
		return fmt.Errorf("stop vm: %w", err)
	}
	if rec.State != StateStopped {
		rec.State = StateStopped
		return b.save(dir, rec)
	}
	return nil
}

// StopGraceful asks the guest to shut down, waits up to grace for the
// hypervisor to report it off, then turns it off. A guest that ignores the
// request (no ACPI handler, no VMware Tools) is turned off when grace ends.
func (b *desktopBackend) StopGraceful(ctx context.Context, id string, grace time.Duration) error {
	if _, _, err := b.load(id); err != nil {
		return err
	}
	if state, err := b.hostState(ctx, id); err != nil {
		return err
	} else if state == desktop.StateRunning && b.ctl.Shutdown(ctx, b.ref(id)) == nil {
		deadline := time.Now().Add(grace)
		for time.Now().Before(deadline) {
			if s, err := b.hostState(ctx, id); err == nil && s != desktop.StateRunning {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(min(b.statePoll, time.Until(deadline))):
			}
		}
	}
	return b.Stop(ctx, id)
}

// Delete removes the VM from the hypervisor and deletes all of its files.
func (b *desktopBackend) Delete(ctx context.Context, id string) error {
	if _, _, err := b.load(id); err != nil {
		return err
	}
	if state, err := b.hostState(ctx, id); err != nil {
		return err
	} else if state != "" && state != desktop.StateOff {
		if err := b.ctl.PowerOff(ctx, b.ref(id)); err != nil {
			return fmt.Errorf("stop vm: %w", err)
		}
	}
	if err := b.ctl.Remove(ctx, b.ref(id)); err != nil {
		return fmt.Errorf("remove vm: %w", err)
	}
	return os.RemoveAll(b.vmDir(id))
}

func (b *desktopBackend) requireRunning(ctx context.Context, id string) (*desktopRecord, string, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return nil, "", err
	}
	state, err := b.hostState(ctx, id)
	if err != nil {
		return nil, "", err
	}
	if state != desktop.StateRunning {
		return nil, "", fmt.Errorf("vm %q is not running", id)
	}
	return rec, dir, nil
}

// Exec runs a command in the guest through the agent and waits for it.
func (b *desktopBackend) Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error) {
	rec, dir, err := b.requireRunning(ctx, id)
	if err != nil {
		return ExecResult{}, err
	}
	if req, err = applyExecDefaults(rec.Exec, req); err != nil {
		return ExecResult{}, err
	}
	resp, err := b.agentClient(id, dir).Exec(ctx, req.Command, req.Env, req.Dir, req.User)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ExitCode: resp.ExitCode, Stdout: resp.Stdout, Stderr: resp.Stderr}, nil
}

// ExecStream runs a command in the guest through the agent and streams its output.
func (b *desktopBackend) ExecStream(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	rec, dir, err := b.requireRunning(ctx, id)
	if err != nil {
		return 0, err
	}
	if req, err = applyExecDefaults(rec.Exec, req); err != nil {
		return 0, err
	}
	return execStreamIO(ctx, b.agentClient(id, dir), req, stdout, stderr)
}

// Copy copies a file or directory between the host and a running guest through
// the agent, with the rules of cp.
func (b *desktopBackend) Copy(ctx context.Context, id string, req CopyRequest) error {
	_, dir, err := b.requireRunning(ctx, id)
	if err != nil {
		return err
	}
	if req.ToGuest {
		return b.agentClient(id, dir).Put(ctx, req.HostPath, req.GuestPath)
	}
	return b.agentClient(id, dir).Get(ctx, req.GuestPath, req.HostPath)
}

// Status reports the VM's state, checking that a "running" VM still is.
func (b *desktopBackend) Status(ctx context.Context, id string) (Status, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return Status{}, err
	}
	state, err := b.hostState(ctx, id)
	if err != nil {
		return Status{}, err
	}
	return b.reconcile(rec, dir, state)
}

// reconcile merges the hypervisor's state into the saved record.
func (b *desktopBackend) reconcile(rec *desktopRecord, dir string, host desktop.State) (Status, error) {
	if host == desktop.StateRunning {
		rec.State = StateRunning
	} else if rec.State == StateRunning {
		rec.State = StateStopped // the VM went away without a Stop
		if err := b.save(dir, rec); err != nil {
			return Status{}, err
		}
	}
	return Status{VM: VM{ID: rec.ID, Name: rec.ID}, State: rec.State}, nil
}

// List returns every VM, sorted by name. The hypervisor is asked once, and not
// at all when backroom has no VM of this driver, so a host without the tool
// can still list.
func (b *desktopBackend) List(ctx context.Context) ([]Status, error) {
	entries, err := os.ReadDir(b.root())
	if errors.Is(err, os.ErrNotExist) {
		return []Status{}, nil
	}
	if err != nil {
		return nil, err
	}
	type found struct {
		rec *desktopRecord
		dir string
	}
	var recs []found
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
		recs = append(recs, found{rec, dir})
	}
	out := []Status{}
	if len(recs) == 0 {
		return out, nil
	}
	states, err := b.ctl.States(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range recs {
		st, err := b.reconcile(f.rec, f.dir, states[f.rec.ID])
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].VM.Name < out[j].VM.Name })
	return out, nil
}

// Screenshot returns a PNG of the guest display, where the hypervisor can.
func (b *desktopBackend) Screenshot(ctx context.Context, id string) ([]byte, error) {
	if _, _, err := b.requireRunning(ctx, id); err != nil {
		return nil, err
	}
	png, err := b.ctl.Screenshot(ctx, b.ref(id))
	if err != nil {
		return nil, fmt.Errorf("screenshot: %w", err)
	}
	return png, nil
}

// Input sends keyboard or pointer input to the guest through the hypervisor's
// virtual devices, where it can. It never touches the host's input devices.
func (b *desktopBackend) Input(ctx context.Context, id string, ev InputEvent) error {
	if err := validateInput(ev); err != nil {
		return err
	}
	var presses []input.Press
	switch ev.Kind {
	case input.KindKey:
		p, err := input.ParseKey(ev.Keys)
		if err != nil {
			return err
		}
		presses = []input.Press{p}
	case input.KindType:
		var err error
		if presses, err = input.Text(ev.Keys); err != nil {
			return err
		}
	}
	button := 0
	if ev.Kind == input.KindClick {
		button = map[string]int{"": 1, input.ButtonLeft: 1, input.ButtonRight: 2, input.ButtonMiddle: 3}[ev.Button]
	}
	if _, _, err := b.requireRunning(ctx, id); err != nil {
		return err
	}
	var err error
	switch ev.Kind {
	case input.KindKey, input.KindType:
		err = b.ctl.Keys(ctx, b.ref(id), presses)
	default:
		err = b.ctl.Pointer(ctx, b.ref(id), ev.X, ev.Y, button)
	}
	if err != nil {
		return fmt.Errorf("input: %w", err)
	}
	return nil
}

// requireOff refuses unless the hypervisor reports the VM off. A saved or
// paused VM holds memory that a changed disk would invalidate.
func (b *desktopBackend) requireOff(ctx context.Context, id string) error {
	state, err := b.hostState(ctx, id)
	if err != nil {
		return err
	}
	switch state {
	case desktop.StateOff:
		return nil
	case "":
		return fmt.Errorf("vm %q is missing from %s; delete it with `backroom down` and run `backroom up` again", id, b.ctl.Name())
	}
	return fmt.Errorf("%w: %q is %s and must be stopped first", ErrRunning, id, state)
}

// Snapshot records the VM's disk state under name. The VM must be off.
func (b *desktopBackend) Snapshot(ctx context.Context, id, name string) (Snapshot, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return Snapshot{}, err
	}
	if err := checkSnapshotName(name); err != nil {
		return Snapshot{}, err
	}
	if _, ok := rec.find(name); ok {
		return Snapshot{}, fmt.Errorf("%w: %q; delete it first or pick another name", ErrSnapshotExists, name)
	}
	if err := b.requireOff(ctx, id); err != nil {
		return Snapshot{}, err
	}
	if err := b.ctl.Snapshot(ctx, b.ref(id), name); err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: %w", err)
	}
	now := time.Now().UTC()
	rec.Snapshots = append(rec.Snapshots, snapshotRec{Name: name, Created: now, Provisioned: rec.Provisioned, Copied: rec.Copied})
	if err := b.save(dir, rec); err != nil {
		return Snapshot{}, err
	}
	return Snapshot{ID: name, Name: name, Created: now}, nil
}

// Snapshots lists the VM's snapshots, oldest first.
func (b *desktopBackend) Snapshots(_ context.Context, id string) ([]Snapshot, error) {
	rec, _, err := b.load(id)
	if err != nil {
		return nil, err
	}
	return rec.list(), nil
}

// Restore resets the VM's disk to snapshot name. The VM must be off.
func (b *desktopBackend) Restore(ctx context.Context, id, name string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	i, ok := rec.find(name)
	if !ok {
		return fmt.Errorf("%w: %q", ErrSnapshotNotFound, name)
	}
	if err := b.requireOff(ctx, id); err != nil {
		return err
	}
	if err := b.ctl.Restore(ctx, b.ref(id), name); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	rec.Provisioned, rec.Copied = rec.Snapshots[i].Provisioned, rec.Snapshots[i].Copied
	return b.save(dir, rec)
}

// DeleteSnapshot forgets snapshot name and frees what only it held.
func (b *desktopBackend) DeleteSnapshot(ctx context.Context, id, name string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if _, ok := rec.find(name); !ok {
		return fmt.Errorf("%w: %q", ErrSnapshotNotFound, name)
	}
	if err := b.ctl.DeleteSnapshot(ctx, b.ref(id), name); err != nil {
		return fmt.Errorf("delete snapshot: %w", err)
	}
	if err := rec.remove(name); err != nil {
		return err
	}
	return b.save(dir, rec)
}

// Clone branches the VM into name with a full copy of its current disk. The
// source must be off; the branch starts off and has no snapshots or port
// forwards.
func (b *desktopBackend) Clone(ctx context.Context, id, name string) (VM, error) {
	rec, _, err := b.load(id)
	if err != nil {
		return VM{}, err
	}
	if !desktopNamePattern.MatchString(name) {
		return VM{}, fmt.Errorf("invalid vm name %q", name)
	}
	if err := b.requireOff(ctx, id); err != nil {
		return VM{}, err
	}
	states, err := b.ctl.States(ctx)
	if err != nil {
		return VM{}, err
	}
	if _, taken := states[name]; taken {
		return VM{}, fmt.Errorf("%w: %q", ErrExists, name)
	}
	childDir := b.vmDir(name)
	if !b.pipes && len(b.endpoint(name, childDir)) > desktopMaxSocketPath {
		return VM{}, fmt.Errorf("the state directory %q is too long for the agent socket (%d chars max)", childDir, desktopMaxSocketPath)
	}
	if err := os.Mkdir(childDir, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return VM{}, fmt.Errorf("%w: %q", ErrExists, name)
		}
		return VM{}, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(childDir)
		}
	}()
	var inherited []config.Forward
	for _, p := range rec.Ports {
		inherited = append(inherited, p.Forwards()...)
	}
	dst := desktop.Spec{Ref: b.ref(name), Agent: b.endpoint(name, childDir), Inherited: inherited}
	if err := b.ctl.Clone(ctx, b.ref(id), dst); err != nil {
		return VM{}, fmt.Errorf("clone vm: %w", err)
	}
	child := *rec
	child.ID, child.Created, child.State = name, time.Now().UTC(), StateCreated
	child.Snapshots = nil
	child.Ports = nil
	if err := b.save(childDir, &child); err != nil {
		_ = b.ctl.Remove(context.WithoutCancel(ctx), b.ref(name))
		return VM{}, err
	}
	ok = true
	return VM{ID: name, Name: name}, nil
}
