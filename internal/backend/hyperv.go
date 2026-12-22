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
	"github.com/andrew-codes/backroom/internal/hyperv"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/paths"
	"github.com/andrew-codes/backroom/internal/savedstate"
)

// EnvHyperVSwitch names the Hyper-V virtual switch guests connect to. Unset,
// guests use the "Default Switch" when the host has one.
const EnvHyperVSwitch = "BACKROOM_HYPERV_SWITCH"

// hypervNamePattern is the same DNS-label rule the other drivers use.
var hypervNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// hypervControl is the slice of Hyper-V the driver needs. hyperv.PowerShell
// implements it; tests substitute a fake, so the driver logic runs on any OS.
type hypervControl interface {
	NewDisk(ctx context.Context, d hyperv.DiskSpec) error
	DiskSize(ctx context.Context, path string) (uint64, error)
	CreateVM(ctx context.Context, s hyperv.VMSpec) error
	StartVM(ctx context.Context, name string) error
	StartVMWithReplacementDisk(ctx context.Context, name, path string) error
	StopVM(ctx context.Context, name string) error
	PauseVM(ctx context.Context, name string) error
	ResumeVM(ctx context.Context, name string) error
	// SaveVM writes the VM's memory to disk and leaves it Saved; StartVM
	// restores it. DiscardSavedState deletes that state, leaving the VM Off.
	SaveVM(ctx context.Context, name string) error
	DiscardSavedState(ctx context.Context, name string) error
	ShutdownVM(ctx context.Context, name string) error
	RemoveVM(ctx context.Context, name string) error
	VMStates(ctx context.Context) (map[string]string, error)
	Screenshot(ctx context.Context, name string) (hyperv.Thumbnail, error)
	SendKeys(ctx context.Context, name string, acts []hyperv.KeyAction) error
	SendPointer(ctx context.Context, name string, x, y, button int) error
	// GuestAddr is the guest's IPv4 address, "" until it reports one.
	GuestAddr(ctx context.Context, name string) (string, error)
	// HostAddr is the host's address on the VM's switch.
	HostAddr(ctx context.Context, name string) (string, error)
	Share(ctx context.Context, s hyperv.ShareSpec) error
	Unshare(ctx context.Context, vm string, paths []string) error
	Forward(ctx context.Context, guestAddr string, fwds []hyperv.Forward) error
	Unforward(ctx context.Context, fwds []hyperv.Forward) error
}

var _ hypervControl = hyperv.PowerShell{}

// pipeDialer opens the host end of a guest's COM1 named pipe.
type pipeDialer func(ctx context.Context, path string) (io.ReadWriteCloser, error)

// hypervBackend runs each VM as a Hyper-V generation 2 VM named
// "backroom-<name>", with a differencing VHDX over the image's base disk. Its
// own files live in <home>/vms/<name>/. Operations it does not implement come
// from the embedded stub.
type hypervBackend struct {
	stub
	home      string
	vmSwitch  string
	ctl       hypervControl
	dial      pipeDialer
	statePoll time.Duration
	// addrWait is how long Start waits for the guest to report its address.
	addrWait time.Duration
}

func newHyperV(home, vmSwitch string, ctl hypervControl, dial pipeDialer) *hypervBackend {
	return &hypervBackend{
		stub: stub{name: "hyperv"}, home: home, vmSwitch: vmSwitch, ctl: ctl, dial: dial,
		statePoll: 2 * time.Second, addrWait: time.Minute,
	}
}

type hypervRecord struct {
	ID        string    `json:"id"`
	Created   time.Time `json:"created"`
	ImagePath string    `json:"image_path"`
	CPUs      int       `json:"cpus"`
	MemoryMiB uint64    `json:"memory_mib"`
	// Exec holds the definition's exec defaults: secret references, not values.
	Exec config.ExecDefaults `json:"exec,omitzero"`
	// Mounts are the host directories brought into the guest, with absolute
	// sources. Shares are mounted on every boot; copies are made once.
	Mounts []vmMount `json:"mounts,omitempty"`
	// Copied is set once the copy mounts were made on first boot.
	Copied bool          `json:"copied,omitempty"`
	Ports  []config.Port `json:"ports,omitempty"`
	// Display is the definition's display section, kept so a branch gets the same screen.
	Display config.Display `json:"display,omitzero"`
	// Provision are the first-boot steps; Provisioned is set once they all ran.
	Provision   []config.Provision `json:"provision,omitempty"`
	Provisioned bool               `json:"provisioned,omitempty"`
	State       State              `json:"state"`
	// diskChain is the snapshot and branch state of the disk (layers.go).
	diskChain
}

func (b *hypervBackend) vmDir(id string) string { return filepath.Join(paths.VMs(b.home), id) }

func (b *hypervBackend) load(id string) (*hypervRecord, string, error) {
	if !hypervNamePattern.MatchString(id) {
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
	var rec hypervRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, "", fmt.Errorf("read state of vm %q: %w", id, err)
	}
	return &rec, dir, nil
}

func (b *hypervBackend) save(dir string, rec *hypervRecord) error {
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "vm.json.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	// Rename over an existing file is atomic on every OS Go supports.
	return os.Rename(tmp, filepath.Join(dir, "vm.json"))
}

// agentClient reaches the guest agent over the VM's COM1 pipe. COM1 loses host
// to guest lines over about 4 KB on a Windows guest (decisions 0046 and 0047).
// A Linux guest got no answer to a 256 KB put line in 30 minutes, 2.5 times
// what its measured 370 B/s needs, while 2 KB chunks arrived (decision 0049),
// so every guest gets small chunks for put, copy mounts and stdin.
func (b *hypervBackend) agentClient(id string) agent.Client {
	return agent.Client{
		Chunk: agent.COMChunk,
		Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
			return b.dial(ctx, hyperv.PipePath(id))
		},
		Paused: pausedCheck(b.Status, id),
	}
}

// Create defines the VM and its differencing disk. It does not start it.
func (b *hypervBackend) Create(ctx context.Context, spec CreateSpec) (VM, error) {
	c := spec.Config
	switch {
	case !hypervNamePattern.MatchString(c.Name):
		return VM{}, fmt.Errorf("invalid vm name %q", c.Name)
	case spec.ImagePath == "":
		return VM{}, errors.New("create: no image path")
	}
	manifest, err := image.LoadManifest(spec.ImagePath)
	if err != nil {
		return VM{}, err
	}
	if manifest.Disk == "" || manifest.DiskFormat != "vhdx" {
		return VM{}, errors.New("hyper-v needs an image with a vhdx disk (disk_format \"vhdx\"); it cannot boot a bare kernel or a qcow2 or raw disk")
	}
	guest := BundleGuest(manifest)
	if err := FirstDefinitionError(config.BackendHyperV, guest, c); err != nil {
		return VM{}, err
	}
	mounts, err := resolveMounts(c.Mounts)
	if err != nil {
		return VM{}, err
	}
	base := filepath.Join(spec.ImagePath, manifest.Disk)
	size, err := b.ctl.DiskSize(ctx, base)
	if err != nil {
		return VM{}, fmt.Errorf("read base disk: %w", err)
	}
	guest.DiskBytes = size
	if err := checkHyperVDisk(guest, c.Resources); err != nil {
		return VM{}, err
	}
	if err := b.checkNameFree(ctx, c.Name); err != nil {
		return VM{}, err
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

	disk := filepath.Join(dir, "disk.vhdx")
	if err := b.ctl.NewDisk(ctx, hyperv.DiskSpec{Path: disk, Parent: base}); err != nil {
		return VM{}, fmt.Errorf("create disk: %w", err)
	}
	vm := hyperv.VMSpec{
		Name: c.Name, Dir: filepath.Join(dir, "hv"), DiskPath: disk, CPUs: c.Resources.CPUs,
		MemoryBytes: uint64(c.Resources.Memory), Switch: b.vmSwitch,
		NoNetwork: c.Network.Mode == config.NetworkNone,
		Width:     c.Display.Width, Height: c.Display.Height,
	}
	if err := b.ctl.CreateVM(ctx, vm); err != nil {
		return VM{}, fmt.Errorf("create vm: %w", err)
	}
	rec := &hypervRecord{
		ID: c.Name, Created: time.Now().UTC(), ImagePath: spec.ImagePath,
		CPUs: c.Resources.CPUs, MemoryMiB: uint64(c.Resources.Memory / config.MiB), Exec: c.ExecDefaults(), State: StateCreated,
		Mounts: mounts, Ports: c.Ports, Provision: c.Provision, Display: c.Display,
	}
	if err := b.save(dir, rec); err != nil {
		_ = b.ctl.RemoveVM(context.WithoutCancel(ctx), c.Name)
		return VM{}, err
	}
	ok = true
	return VM{ID: c.Name, Name: c.Name}, nil
}

func formatSize(s config.Size) string {
	switch {
	case s%config.GiB == 0:
		return fmt.Sprintf("%dGiB", s/config.GiB)
	case s%config.MiB == 0:
		return fmt.Sprintf("%dMiB", s/config.MiB)
	}
	return fmt.Sprintf("%d bytes", uint64(s))
}

// Start boots the VM and returns once the guest agent answers, so exec works
// as soon as it returns. It is a no-op for a VM that is already running.
func (b *hypervBackend) Start(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	state, err := b.hostState(ctx, id)
	if err != nil {
		return err
	}
	if state == hypervPaused {
		return pausedErr(id)
	}
	if state == "Running" {
		return nil
	}
	if state == "" {
		return fmt.Errorf("vm %q is missing from Hyper-V; delete it with `backroom down` and run `backroom up` again", id)
	}
	restoring := state == hypervSaved
	if restoring {
		if err := b.checkSaved(id, rec, dir); err != nil {
			return err
		}
	} else {
		// A manifest beside a VM that is not Saved is leftover of a restore
		// that finished before it could be removed; it must not outlive it.
		_ = savedstate.Discard(b.savedDir(dir))
	}
	var startErr error
	if state == "Off" && rec.Base != "" {
		startErr = b.ctl.StartVMWithReplacementDisk(ctx, id, filepath.Join(dir, "disk.vhdx"))
	} else {
		startErr = b.ctl.StartVM(ctx, id)
	}
	if startErr != nil {
		if restoring {
			return fmt.Errorf("start vm from its saved state: %w%s", startErr, restoreHint(id))
		}
		return fmt.Errorf("start vm: %w", startErr)
	}
	if restoring {
		// Hyper-V consumed the saved state and the guest runs again, so the
		// manifest that vouched for it goes.
		_ = savedstate.Discard(b.savedDir(dir))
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
			if s, err := b.hostState(waitCtx, id); err == nil && s != "Running" && s != "Starting" {
				cancel()
				return
			}
		}
	}()
	// An unreadable manifest leaves the default wait and does not stop the
	// boot here: a restore does not need it, and setup fails on it on any other boot.
	manifest, manifestErr := image.LoadManifest(rec.ImagePath)
	guestOS := ""
	if manifestErr == nil {
		guestOS = manifest.GuestOS()
	}
	if err := b.agentClient(id).WaitReady(waitCtx, bootTimeoutFor(guestOS)); err != nil {
		_ = b.Stop(context.WithoutCancel(ctx), id)
		return Booted(fmt.Errorf("guest did not become ready: %w\nthe image must run the backroom agent on COM1; see docs/backends", err))
	}

	if restoring {
		// Hyper-V's time synchronization service sets a Windows guest's clock
		// as soon as it runs again. The step only made the start wait for
		// PowerShell, and timed out in 2 of 3 measured restores (decision 0066).
		if manifestErr == nil && guestOS != image.OSWindows {
			stepGuestClock(ctx, b.agentClient(id), id, guestOS)
		}
		// The guest's mounts, copies and provisioning are in its memory; only
		// the host side of the port forwards, removed at save, is made again.
		if err := b.restoreForwards(ctx, rec, id); err != nil {
			_ = b.Stop(context.WithoutCancel(ctx), id)
			return Booted(err)
		}
	} else if err := b.setup(ctx, rec, dir, id); err != nil {
		_ = b.Stop(context.WithoutCancel(ctx), id)
		return Booted(err)
	}

	rec.State = StateRunning
	return Booted(b.save(dir, rec))
}

// hypervPaused is the state Hyper-V reports after Suspend-VM.
const hypervPaused = "Paused"

// Pause suspends the VM with Suspend-VM. The guest's memory stays in the host,
// so Resume continues where it left off; nothing is written to disk.
func (b *hypervBackend) Pause(ctx context.Context, id string) error {
	_, err := b.setPaused(ctx, id, true)
	return err
}

// Resume continues a VM that Pause suspended, then sets the clock of a Linux
// guest. Hyper-V's time synchronization service sets a Windows guest's clock:
// one was at most 0.22 seconds behind after a plain pause (decision 0066).
func (b *hypervBackend) Resume(ctx context.Context, id string) error {
	rec, _, err := b.load(id)
	if err != nil {
		return err
	}
	resumed, err := b.setPaused(ctx, id, false)
	if err != nil || !resumed {
		return err
	}
	// The guest runs either way, so an unreadable image does not fail the resume.
	if manifest, err := image.LoadManifest(rec.ImagePath); err == nil && manifest.GuestOS() != image.OSWindows {
		stepPausedGuestClock(ctx, b.agentClient(id), id, manifest.GuestOS())
	}
	return nil
}

// setPaused reports whether it changed the VM's state.
func (b *hypervBackend) setPaused(ctx context.Context, id string, pause bool) (bool, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return false, err
	}
	state, err := b.hostState(ctx, id)
	if err != nil {
		return false, err
	}
	verb, from, to, run, want := "resume", hypervPaused, "Running", b.ctl.ResumeVM, StateRunning
	if pause {
		verb, from, to, run, want = "pause", "Running", hypervPaused, b.ctl.PauseVM, StatePaused
	}
	switch state {
	case to:
		return false, nil // already there
	case from:
	default:
		return false, fmt.Errorf("vm %q is not running", id)
	}
	if err := run(ctx, id); err != nil {
		return false, fmt.Errorf("%s vm: %w", verb, err)
	}
	rec.State = want
	return true, b.save(dir, rec)
}

// hostState is the Hyper-V state of the VM, or "" when Hyper-V has no such VM.
func (b *hypervBackend) hostState(ctx context.Context, id string) (string, error) {
	states, err := b.ctl.VMStates(ctx)
	if err != nil {
		return "", err
	}
	return states[id], nil
}

// Stop turns the VM off immediately, like pulling the plug; VMs are
// ephemeral, so the guest gets no chance to flush.
func (b *hypervBackend) Stop(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if state, err := b.hostState(ctx, id); err == nil && state == hypervSaved {
		// Stopping a saved VM discards the saved memory, which is what powering it off means.
		if err := b.ctl.DiscardSavedState(ctx, id); err != nil {
			return fmt.Errorf("discard the saved state: %w", err)
		}
	}
	_ = savedstate.Discard(b.savedDir(dir))
	if err := b.ctl.StopVM(ctx, id); err != nil {
		return fmt.Errorf("stop vm: %w", err)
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

// StopGraceful asks Hyper-V to shut the guest down through its integration
// services, waits up to grace, then turns it off. A guest without the shutdown
// service fails the request at once and is turned off.
func (b *hypervBackend) StopGraceful(ctx context.Context, id string, grace time.Duration) error {
	if _, _, err := b.load(id); err != nil {
		return err
	}
	if state, err := b.hostState(ctx, id); err == nil && state == hypervPaused {
		_ = b.ctl.ResumeVM(ctx, id)
	}
	sctx, cancel := context.WithTimeout(ctx, grace)
	_ = b.ctl.ShutdownVM(sctx, id)
	cancel()
	return b.Stop(ctx, id)
}

// Delete removes the VM from Hyper-V and deletes all of its files.
func (b *hypervBackend) Delete(ctx context.Context, id string) error {
	rec, _, err := b.load(id)
	if err != nil {
		return err
	}
	if err := b.ctl.RemoveVM(ctx, id); err != nil {
		return fmt.Errorf("remove vm: %w", err)
	}
	if err := b.teardown(ctx, rec); err != nil {
		return err
	}
	if err := os.RemoveAll(b.vmDir(id)); err != nil {
		return err
	}
	b.collectLayers()
	return nil
}

func (b *hypervBackend) requireRunning(ctx context.Context, id string) error {
	if _, _, err := b.load(id); err != nil {
		return err
	}
	state, err := b.hostState(ctx, id)
	if err != nil {
		return err
	}
	if state == hypervPaused {
		return pausedErr(id)
	}
	if state == hypervSaved {
		return savedErr(id)
	}
	if state != "Running" {
		return fmt.Errorf("vm %q is not running", id)
	}
	return nil
}

// Exec runs a command in the guest through the agent and waits for it.
func (b *hypervBackend) Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error) {
	if err := b.requireRunning(ctx, id); err != nil {
		return ExecResult{}, err
	}
	rec, _, err := b.load(id)
	if err != nil {
		return ExecResult{}, err
	}
	if req, err = applyExecDefaults(rec.Exec, req); err != nil {
		return ExecResult{}, err
	}
	resp, err := b.agentClient(id).Exec(ctx, req.Command, req.Env, req.Dir, req.User)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ExitCode: resp.ExitCode, Stdout: resp.Stdout, Stderr: resp.Stderr}, nil
}

// ExecStream runs a command in the guest through the agent and streams its output.
func (b *hypervBackend) ExecStream(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	if err := b.requireRunning(ctx, id); err != nil {
		return 0, err
	}
	rec, _, err := b.load(id)
	if err != nil {
		return 0, err
	}
	if req, err = applyExecDefaults(rec.Exec, req); err != nil {
		return 0, err
	}
	return execStreamIO(ctx, b.agentClient(id), req, stdout, stderr)
}

// Copy copies a file or directory between the host and a running guest through
// the agent, with the rules of cp.
func (b *hypervBackend) Copy(ctx context.Context, id string, req CopyRequest) error {
	if err := b.requireRunning(ctx, id); err != nil {
		return err
	}
	if req.ToGuest {
		return b.agentClient(id).Put(ctx, req.HostPath, req.GuestPath)
	}
	return b.agentClient(id).Get(ctx, req.GuestPath, req.HostPath)
}

// Status reports the VM's state, checking that a "running" VM still is.
func (b *hypervBackend) Status(ctx context.Context, id string) (Status, error) {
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

// reconcile merges the Hyper-V state into the saved record.
func (b *hypervBackend) reconcile(rec *hypervRecord, dir, hostState string) (Status, error) {
	switch {
	case hostState == "Running":
		rec.State = StateRunning
	case hostState == hypervPaused:
		rec.State = StatePaused
	case hostState == hypervSaved:
		rec.State = StateSaved
	case rec.State == StateRunning || rec.State == StatePaused || rec.State == StateSaved:
		rec.State = StateStopped // the VM went away without a Stop
		if err := b.save(dir, rec); err != nil {
			return Status{}, err
		}
	}
	return Status{VM: VM{ID: rec.ID, Name: rec.ID}, State: rec.State}, nil
}

// List returns every VM, sorted by name, asking Hyper-V once.
func (b *hypervBackend) List(ctx context.Context) ([]Status, error) {
	entries, err := os.ReadDir(paths.VMs(b.home))
	if errors.Is(err, os.ErrNotExist) {
		return []Status{}, nil
	}
	if err != nil {
		return nil, err
	}
	states, err := b.ctl.VMStates(ctx)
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
		st, err := b.reconcile(rec, dir, states[e.Name()])
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].VM.Name < out[j].VM.Name })
	return out, nil
}

// Screenshot captures the guest display as PNG from the video console. It
// never opens a window or touches the host screen.
func (b *hypervBackend) Screenshot(ctx context.Context, id string) ([]byte, error) {
	if err := b.requireRunning(ctx, id); err != nil {
		return nil, err
	}
	thumb, err := b.ctl.Screenshot(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("screenshot: %w", err)
	}
	return hyperv.ThumbnailToPNG(thumb)
}
