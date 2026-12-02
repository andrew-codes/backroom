package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/registry"
	"github.com/andrew-codes/backroom/internal/savedstate"
	"github.com/andrew-codes/backroom/internal/vzctl"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// The vz driver is pure Go and compiles on every OS so its logic is unit-tested
// everywhere; only Default (vz_darwin.go) selects it. Each running VM is owned
// by a separate backroom-vzhost process (cgo, Code-Hex/vz) that outlives the
// CLI and serves a unix control socket in the VM directory; see
// agent-docs/decisions/0009-macos-vz-driver.md.

// vzSys is the part of the driver that touches the operating system.
type vzSys interface {
	// Clone copies src to dst copy-on-write where the filesystem allows.
	Clone(src, dst string) error
	// PIDAlive reports whether a process exists.
	PIDAlive(pid int) bool
	// HostBinary locates backroom-vzhost.
	HostBinary() (string, error)
	// Spawn starts the host process detached, with output to log. A non-empty
	// restore is a saved state file the guest continues from instead of
	// booting. The channel receives its exit status.
	Spawn(host, dir, restore string, log *os.File) (<-chan error, error)
	// Run runs the host binary to completion, streaming each stderr line to
	// onLine (may be nil), and returns stdout.
	Run(ctx context.Context, host string, args []string, onLine func(string)) ([]byte, error)
}

func newVZ(st *vzstore.Store, sys vzSys) *vz {
	return &vz{store: st, sys: sys, stub: stub{name: "vz"}, timeouts: defaultVZTimeouts}
}

type vzTimeouts struct{ hostStart, agentReady, stop, poll, agentPoll time.Duration }

var defaultVZTimeouts = vzTimeouts{
	hostStart:  30 * time.Second,
	agentReady: 5 * time.Minute,
	stop:       2 * time.Minute,
	poll:       250 * time.Millisecond,
	agentPoll:  time.Second,
}

type vz struct {
	stub
	store    *vzstore.Store
	sys      vzSys
	timeouts vzTimeouts
	// httpClient downloads restore images; nil means http.DefaultClient.
	httpClient *http.Client
	// hasBundle reports whether ref is in the shared image bundle store, where
	// arm64 Linux guests keep their base image. Nil means no bundle store.
	hasBundle func(ref config.ImageRef) bool
}

var (
	_ Backend     = (*vz)(nil)
	_ ImagePuller = (*vz)(nil)
	_ StateSaver  = (*vz)(nil)
)

func (v *vz) Name() string { return "vz" }

// OwnsImages is true for macOS base images, which live in the vz store (built
// from restore images). An image that is only in the shared bundle store is a
// Linux guest's, so the CLI resolves it and passes the bundle directory.
func (v *vz) OwnsImages(cfg config.Config) bool {
	if _, err := v.store.Resolve(cfg.Image.Name, cfg.Image.Tag); err == nil {
		return true
	}
	if registry.LooksLikeRegistryRef(cfg.Image.Name) {
		// Not cached yet: the CLI pulls it into the bundle store first.
		return false
	}
	return v.hasBundle == nil || !v.hasBundle(cfg.Image)
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// load reads a VM's spec, mapping the store's not-found error to ErrNotFound.
func (v *vz) load(id string) (vzstore.Spec, error) {
	sp, err := v.store.LoadSpec(id)
	if errors.Is(err, vzstore.ErrNotFound) {
		return sp, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	return sp, err
}

func (v *vz) id(name string) (string, error) {
	if !vzstore.ValidName(name) {
		return "", fmt.Errorf("invalid vm name %q", name)
	}
	return name, nil
}

// Create defines a VM from the base image: a copy-on-write clone of its disk
// and auxiliary storage plus a fresh machine identifier.
func (v *vz) Create(ctx context.Context, spec CreateSpec) (VM, error) {
	c := spec.Config
	id, err := v.id(c.Name)
	if err != nil {
		return VM{}, err
	}
	if _, err := v.store.LoadSpec(id); err == nil {
		return VM{}, fmt.Errorf("%w: %q; remove it with `backroom down %s`", ErrExists, id, id)
	}
	imgDir := spec.ImagePath
	if imgDir == "" {
		if imgDir, err = v.store.Resolve(c.Image.Name, c.Image.Tag); err != nil {
			return VM{}, fmt.Errorf("%w (an arm64 Linux image comes from `backroom image import`; see docs/backends/linux-on-macos.md)", err)
		}
	}
	if fileExists(filepath.Join(imgDir, image.ManifestFile)) {
		return v.createLinux(id, imgDir, c)
	}
	var img vzstore.Image
	if err := vzstore.ReadJSON(filepath.Join(imgDir, vzstore.ImageFile), &img); err != nil && !errors.Is(err, os.ErrNotExist) {
		return VM{}, fmt.Errorf("read image metadata in %s: %w", imgDir, err)
	}

	if err := checkVZDisplay(c, guestMacOS); err != nil {
		return VM{}, err
	}
	if err := FirstDefinitionError(config.BackendVZ, Guest{OS: guestMacOS, AgentReady: img.AgentReady}, c); err != nil {
		return VM{}, err
	}
	if img.MinCPUs > 0 && c.Resources.CPUs >= 0 && uint64(c.Resources.CPUs) < img.MinCPUs {
		return VM{}, fmt.Errorf("image %s:%s needs at least %d CPUs, config has %d; set resources.cpus", c.Image.Name, orDefault(c.Image.Tag), img.MinCPUs, c.Resources.CPUs)
	}
	if img.MinMemory > 0 && uint64(c.Resources.Memory) < img.MinMemory {
		return VM{}, fmt.Errorf("image %s:%s needs at least %d MiB of memory, config has %d MiB; set resources.memory", c.Image.Name, orDefault(c.Image.Tag), (img.MinMemory+1<<20-1)>>20, uint64(c.Resources.Memory)>>20)
	}

	dir, done, err := v.newVMDir(id)
	if err != nil {
		return VM{}, err
	}
	ok := false
	defer func() { done(ok) }()
	for _, f := range []string{vzstore.DiskFile, vzstore.AuxFile} {
		if err := v.sys.Clone(filepath.Join(imgDir, f), filepath.Join(dir, f)); err != nil {
			return VM{}, fmt.Errorf("clone %s: %w", f, err)
		}
	}
	if err := copyFile(filepath.Join(imgDir, vzstore.HWModelFile), filepath.Join(dir, vzstore.HWModelFile)); err != nil {
		return VM{}, err
	}
	host, err := v.sys.HostBinary()
	if err != nil {
		return VM{}, err
	}
	if _, err := v.sys.Run(ctx, host, []string{"newid", "--out", filepath.Join(dir, vzstore.MachineIDFile)}, nil); err != nil {
		return VM{}, fmt.Errorf("new machine identifier: %w", err)
	}
	if want := uint64(c.Resources.Disk); want > img.DiskBytes && img.DiskBytes > 0 {
		if err := os.Truncate(filepath.Join(dir, vzstore.DiskFile), int64(want)); err != nil { //nolint:gosec // bounded by config validation
			return VM{}, err
		}
	}
	sp := vzstore.Spec{
		ID: id, Name: c.Name,
		CPUs: uint(max(c.Resources.CPUs, 1)), Memory: uint64(c.Resources.Memory),
		Width: 1920, Height: 1080, PPI: 144,
		Image:   c.Image.Name + ":" + orDefault(c.Image.Tag),
		Exec:    c.ExecDefaults(),
		Network: c.Network.Mode,
	}
	if err := applyVZDefinition(&sp, c); err != nil {
		return VM{}, err
	}
	if err := vzstore.WriteJSON(filepath.Join(dir, vzstore.SpecFile), sp); err != nil {
		return VM{}, err
	}
	ok = true
	return VM{ID: id, Name: c.Name}, nil
}

// PreflightStart refuses, before Create writes anything, a macOS guest that
// Start would refuse for Apple's two-guest limit. Anything it cannot decide
// (an image that does not resolve, a Linux guest) is left to Create and Start.
func (v *vz) PreflightStart(_ context.Context, spec CreateSpec) error {
	c := spec.Config
	id, err := v.id(c.Name)
	if err != nil {
		return nil //nolint:nilerr // Create reports the invalid name
	}
	imgDir := spec.ImagePath
	if imgDir == "" {
		if imgDir, err = v.store.Resolve(c.Image.Name, c.Image.Tag); err != nil {
			return nil //nolint:nilerr // Create reports the missing image
		}
	}
	if fileExists(filepath.Join(imgDir, image.ManifestFile)) {
		return nil
	}
	return v.store.CheckGuestLimit(id, v.sys.PIDAlive)
}

// newVMDir creates the directory of VM id after checking that its unix socket
// paths fit. The returned func finishes the creation: pass false to remove the
// directory again when Create fails.
func (v *vz) newVMDir(id string) (string, func(ok bool), error) {
	dir := v.store.VMDir(id)
	if n := len(filepath.Join(dir, vzstore.AgentSockFile)); n >= maxSockPath {
		return "", nil, fmt.Errorf("socket path %q is %d bytes, over the %d-byte unix socket limit; use a shorter vm name or BACKROOM_HOME", filepath.Join(dir, vzstore.AgentSockFile), n, maxSockPath)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	return dir, func(ok bool) {
		if !ok {
			_ = os.RemoveAll(dir)
		}
	}, nil
}

// maxSockPath is macOS sun_path (104) minus the terminating NUL.
const maxSockPath = 104

func orDefault(s string) string {
	if s == "" {
		return "latest"
	}
	return s
}

// Start boots the VM headless and waits until the guest agent answers. It is a
// no-op for a VM that is already running, like the other drivers.
func (v *vz) Start(ctx context.Context, id string) error {
	sp, err := v.load(id)
	if err != nil {
		return err
	}
	if v.store.PIDAlive(id, v.sys.PIDAlive) {
		if v.paused(id) {
			return pausedErr(id)
		}
		return nil
	}
	restore, err := v.savedToRestore(sp)
	if err != nil {
		return err
	}
	if !sp.Linux() {
		if err := v.store.CheckGuestLimit(id, v.sys.PIDAlive); err != nil {
			return err
		}
	}
	host, err := v.sys.HostBinary()
	if err != nil {
		return err
	}
	dir := v.store.VMDir(id)
	logf, err := os.OpenFile(filepath.Join(dir, vzstore.LogFile), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // store path
	if err != nil {
		return err
	}
	defer func() { _ = logf.Close() }()
	exited, err := v.sys.Spawn(host, dir, restore, logf)
	if err != nil {
		return err
	}

	if err := v.waitHost(ctx, id, exited); err != nil {
		if restore != "" {
			return Booted(fmt.Errorf("start %s from its saved state: %w%s%s", sp.Name, err, v.logTail(id), restoreHint(id)))
		}
		return Booted(fmt.Errorf("start %s: %w%s", sp.Name, err, v.logTail(id)))
	}
	if !v.agentExpected(sp) {
		return nil
	}
	if err := v.waitAgent(ctx, sp, exited); err != nil {
		return Booted(fmt.Errorf("vm %q is running but %w; stop it with `backroom down %s`%s", id, err, id, v.logTail(id)))
	}
	if restore != "" {
		stepGuestClock(ctx, v.agent(id), sp.Name, vzGuestOS(sp))
	}
	if err := v.setup(ctx, &sp); err != nil {
		// Like qemu: a half-set-up VM is stopped, and the next Start repeats it.
		if stopErr := v.Stop(context.WithoutCancel(ctx), id); stopErr != nil {
			err = errors.Join(err, fmt.Errorf("stopping the VM failed: %w", stopErr))
		}
		return Booted(fmt.Errorf("start %s: %w", sp.Name, err))
	}
	return nil
}

func (v *vz) agentExpected(sp vzstore.Spec) bool {
	if sp.Linux() {
		return true
	}
	name, tag, _ := strings.Cut(sp.Image, ":")
	var img vzstore.Image
	if err := vzstore.ReadJSON(filepath.Join(v.store.ImageDir(name, tag), vzstore.ImageFile), &img); err != nil {
		return true
	}
	return img.AgentReady
}

func (v *vz) logTail(id string) string {
	return v.fileTail(id, vzstore.LogFile, "host log")
}

// consoleTail is the end of a Linux guest's serial console, which shows why a
// guest that booted never started its agent.
func (v *vz) consoleTail(id string) string {
	return v.fileTail(id, vzstore.ConsoleFile, "guest console")
}

func (v *vz) fileTail(id, name, label string) string {
	b, err := os.ReadFile(filepath.Join(v.store.VMDir(id), name)) //nolint:gosec // store path
	if err != nil || len(bytes.TrimSpace(b)) == 0 {
		return ""
	}
	if len(b) > 2000 {
		b = b[len(b)-2000:]
	}
	return "\n" + label + ":\n" + strings.TrimSpace(string(b))
}

func (v *vz) waitHost(ctx context.Context, id string, exited <-chan error) error {
	deadline := time.Now().Add(v.timeouts.hostStart)
	for {
		if resp, err := v.call(id, vzctl.Request{Op: vzctl.OpStatus}); err == nil && resp.OK {
			return nil
		}
		select {
		case err := <-exited:
			return exitErr("host process exited early", err)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(v.timeouts.poll):
		}
		if time.Now().After(deadline) {
			return errors.New("timed out waiting for the host process")
		}
	}
}

func (v *vz) waitAgent(ctx context.Context, sp vzstore.Spec, exited <-chan error) error {
	id := sp.ID
	deadline := time.Now().Add(v.timeouts.agentReady)
	for {
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := v.agent(id).Ping(pctx)
		cancel()
		if err == nil {
			return nil
		}
		select {
		case err := <-exited:
			return exitErr("the guest stopped before the agent came up", err)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(v.timeouts.agentPoll):
		}
		if time.Now().After(deadline) {
			if sp.Linux() {
				return errors.New("the guest agent did not answer in time (does the image run `backroom-agent -vsock-port 1024`? see docs/backends/linux-on-macos.md)" + v.consoleTail(id))
			}
			return errors.New("the guest agent did not answer in time (is it installed in the image? see docs/backends/macos.md)")
		}
	}
}

// call sends req to the VM's host process.
func (v *vz) call(id string, req vzctl.Request) (vzctl.Response, error) {
	return vzctl.Call(filepath.Join(v.store.VMDir(id), vzstore.SockFile), req)
}

// Stop shuts the guest down and waits for its host process to exit.
func (v *vz) Stop(ctx context.Context, id string) error {
	return v.stop(ctx, id, 0)
}

// StopGraceful is Stop with the guest given grace to shut down cleanly before
// the host process forces it off.
func (v *vz) StopGraceful(ctx context.Context, id string, grace time.Duration) error {
	return v.stop(ctx, id, grace)
}

// stop asks the host process to stop the guest. A zero grace keeps the host's
// own default; otherwise the wait for the process to exit covers grace plus
// the usual stop allowance.
func (v *vz) stop(ctx context.Context, id string, grace time.Duration) error {
	if _, err := v.load(id); err != nil {
		return err
	}
	if !v.store.PIDAlive(id, v.sys.PIDAlive) {
		// A saved VM is not running; stopping it discards the saved memory,
		// which is what powering it off means.
		return savedstate.Discard(vzstore.SavedPath(v.store.VMDir(id)))
	}
	req := vzctl.Request{Op: vzctl.OpStop}
	wait := v.timeouts.stop
	if grace > 0 {
		req.GraceMS = grace.Milliseconds()
		wait += grace
	}
	if resp, err := v.call(id, req); err != nil {
		return fmt.Errorf("stop: %w", err)
	} else if err := resp.Err(); err != nil {
		return err
	}
	deadline := time.Now().Add(wait)
	for v.store.PIDAlive(id, v.sys.PIDAlive) {
		if time.Now().After(deadline) {
			return errors.New("timed out waiting for the VM to stop")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(v.timeouts.poll):
		}
	}
	return nil
}

// Delete stops the VM if it is running, then removes it and its disk.
func (v *vz) Delete(ctx context.Context, id string) error {
	if _, err := v.load(id); err != nil {
		return err
	}
	if err := v.Stop(ctx, id); err != nil {
		return err
	}
	return os.RemoveAll(v.store.VMDir(id))
}

func (v *vz) running(id string) error {
	if _, err := v.load(id); err != nil {
		return err
	}
	if !v.store.PIDAlive(id, v.sys.PIDAlive) {
		if savedstate.Has(vzstore.SavedPath(v.store.VMDir(id))) {
			return savedErr(id)
		}
		return fmt.Errorf("vm %q is not running; start it with `backroom up`", id)
	}
	return nil
}

// agent returns the client for the guest agent of VM id. The host process
// proxies this unix socket to the guest's vsock port.
func (v *vz) agent(id string) agent.Client {
	return agent.Client{Socket: filepath.Join(v.store.VMDir(id), vzstore.AgentSockFile)}
}

// Exec runs a command in the guest through the guest agent.
func (v *vz) Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error) {
	if err := v.active(id); err != nil {
		return ExecResult{}, err
	}
	sp, err := v.store.LoadSpec(id)
	if err != nil {
		return ExecResult{}, err
	}
	if req, err = applyExecDefaults(sp.Exec, req); err != nil {
		return ExecResult{}, err
	}
	resp, err := v.agent(id).Exec(ctx, req.Command, req.Env, req.Dir, req.User)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ExitCode: resp.ExitCode, Stdout: resp.Stdout, Stderr: resp.Stderr}, nil
}

// ExecStream runs a command in the guest through the guest agent and streams its output.
func (v *vz) ExecStream(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	if err := v.active(id); err != nil {
		return 0, err
	}
	sp, err := v.store.LoadSpec(id)
	if err != nil {
		return 0, err
	}
	if req, err = applyExecDefaults(sp.Exec, req); err != nil {
		return 0, err
	}
	return execStreamIO(ctx, v.agent(id), req, stdout, stderr)
}

// Screenshot returns a PNG of the guest display, rendered offscreen.
func (v *vz) Screenshot(_ context.Context, id string) ([]byte, error) {
	if err := v.running(id); err != nil {
		return nil, err
	}
	resp, err := v.call(id, vzctl.Request{Op: vzctl.OpScreenshot})
	if err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	return resp.PNG, nil
}

// Input sends keyboard or pointer events to the guest display only.
func (v *vz) Input(_ context.Context, id string, ev InputEvent) error {
	if ev.Kind == "click" && ev.Button != "" && ev.Button != "left" {
		return fmt.Errorf("vz backend: input: only the left button is supported, not %q", ev.Button)
	}
	if err := v.active(id); err != nil {
		return err
	}
	resp, err := v.call(id, vzctl.Request{Op: vzctl.OpInput, Kind: ev.Kind, Keys: ev.Keys, X: ev.X, Y: ev.Y})
	if err != nil {
		return err
	}
	return resp.Err()
}

// Status reports the state of one VM.
func (v *vz) Status(_ context.Context, id string) (Status, error) {
	sp, err := v.load(id)
	if err != nil {
		return Status{}, err
	}
	return v.status(sp), nil
}

func (v *vz) status(sp vzstore.Spec) Status {
	st := Status{VM: VM{ID: sp.ID, Name: sp.Name}, State: StateStopped}
	if !v.store.PIDAlive(sp.ID, v.sys.PIDAlive) {
		if savedstate.Has(vzstore.SavedPath(v.store.VMDir(sp.ID))) {
			st.State = StateSaved
			return st
		}
		if !fileExists(filepath.Join(v.store.VMDir(sp.ID), vzstore.LogFile)) {
			st.State = StateCreated
		}
		return st
	}
	resp, err := v.call(sp.ID, vzctl.Request{Op: vzctl.OpStatus})
	if err != nil || !resp.OK {
		st.State = StateUnknown
		return st
	}
	switch resp.State {
	case "running":
		st.State = StateRunning
	case "stopped":
		st.State = StateStopped
	default:
		st.State = State(resp.State)
	}
	return st
}

// List reports every VM in the store.
func (v *vz) List(context.Context) ([]Status, error) {
	ids, err := v.store.ListIDs()
	if err != nil {
		return nil, err
	}
	out := []Status{}
	for _, id := range ids {
		sp, err := v.load(id)
		if err != nil {
			continue
		}
		out = append(out, v.status(sp))
	}
	return out, nil
}

// exitErr describes a process exit; err is nil for a clean exit.
func exitErr(msg string, err error) error {
	if err == nil {
		return errors.New(msg)
	}
	return fmt.Errorf("%s: %w", msg, err)
}
