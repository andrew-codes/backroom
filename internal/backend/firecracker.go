//go:build linux || darwin

package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/firecracker"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/paths"
)

// The firecracker driver boots Linux guests as Firecracker microVMs. See
// agent-docs/decisions/0026-firecracker-driver.md for what it can and cannot
// do and why.

// EnvFirecrackerBin names the firecracker binary when it is not on PATH.
const EnvFirecrackerBin = "BACKROOM_FIRECRACKER_BIN"

// fcStopWait is how long Stop waits for a killed firecracker to disappear.
var fcStopWait = 5 * time.Second

// fcNet sets up the host side of a guest's network.
type fcNet interface {
	Up(ctx context.Context, n firecracker.Net, nat bool) (warning string, err error)
	Down(ctx context.Context, n firecracker.Net) error
}

// fcForwarder serves a guest's port forwards from a process that outlives the
// command that started the VM.
type fcForwarder interface {
	// Start binds the forwards on 127.0.0.1 and returns the pid of the process
	// serving them. dir is the VM directory, for the log and ready files.
	Start(ctx context.Context, dir, guestIP string, forwards []config.Forward) (int, error)
}

// firecrackerBackend runs each VM as a detached firecracker process and keeps
// its files in <home>/firecracker/vms/<name>/.
type firecrackerBackend struct {
	home string
	// bin locates the firecracker binary.
	bin func() (string, error)
	net fcNet
	fwd fcForwarder
}

var (
	_ Backend         = (*firecrackerBackend)(nil)
	_ GracefulStopper = (*firecrackerBackend)(nil)
)

// newFirecrackerDefault returns the driver with state under paths.Home.
func newFirecrackerDefault() (Backend, error) {
	home, err := paths.Home()
	if err != nil {
		return nil, err
	}
	return newFirecracker(home), nil
}

func newFirecracker(home string) *firecrackerBackend {
	return &firecrackerBackend{
		home: home,
		bin:  findFirecracker,
		net:  firecracker.NewTaps(),
		fwd:  execForwarder{},
	}
}

// Name is the driver name.
func (b *firecrackerBackend) Name() string { return config.BackendFirecracker }

func findFirecracker() (string, error) {
	if p := os.Getenv(EnvFirecrackerBin); p != "" {
		return p, nil
	}
	p, err := exec.LookPath("firecracker")
	if err != nil {
		return "", fmt.Errorf("firecracker not found on PATH; install it from https://github.com/firecracker-microvm/firecracker/releases or set %s", EnvFirecrackerBin)
	}
	return p, nil
}

// fcRecord is the persisted definition and last known state of one VM.
type fcRecord struct {
	ID        string        `json:"id"`
	Created   time.Time     `json:"created"`
	ImagePath string        `json:"image_path"`
	CPUs      int           `json:"cpus"`
	MemoryMiB uint64        `json:"memory_mib"`
	Ports     []config.Port `json:"ports,omitempty"`
	// Network is the definition's network mode; empty means nat.
	Network string `json:"network,omitempty"`
	// NetIndex is the guest's subnet (see firecracker.NetFor); nil with no network.
	NetIndex *int                `json:"net_index,omitempty"`
	Exec     config.ExecDefaults `json:"exec,omitzero"`
	// Mounts are copy mounts only: made once on first boot.
	Mounts      []vmMount          `json:"mounts,omitempty"`
	Copied      bool               `json:"copied,omitempty"`
	Provision   []config.Provision `json:"provision,omitempty"`
	Provisioned bool               `json:"provisioned,omitempty"`
	State       State              `json:"state"`
	Snapshots   []fcSnapshot       `json:"snapshots,omitempty"`
	// BootMillis is how long the last Start took, from launching firecracker
	// to the guest agent answering.
	BootMillis int64 `json:"boot_ms,omitempty"`
}

// fcSnapshot is one snapshot: the disk copy lives in snapshots/<name>/disk.img.
type fcSnapshot struct {
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
	// Provisioned and Copied are the VM's first-boot state at the time.
	Provisioned bool `json:"provisioned,omitempty"`
	Copied      bool `json:"copied,omitempty"`
}

func (b *firecrackerBackend) root() string           { return filepath.Join(b.home, config.BackendFirecracker) }
func (b *firecrackerBackend) vmsDir() string         { return filepath.Join(b.root(), "vms") }
func (b *firecrackerBackend) vmDir(id string) string { return filepath.Join(b.vmsDir(), id) }

func (b *firecrackerBackend) load(id string) (*fcRecord, string, error) {
	if !vmIDPattern.MatchString(id) {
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
	var rec fcRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, "", fmt.Errorf("read state of vm %q: %w", id, err)
	}
	return &rec, dir, nil
}

func (b *firecrackerBackend) save(dir string, rec *fcRecord) error {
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

// hostGuestArch is the host CPU architecture in image manifest naming: a
// microVM runs natively only.
var hostGuestArch = func() string {
	if runtime.GOARCH == "arm64" {
		return "arm64"
	}
	return "amd64"
}

// checkFirecrackerImage rejects images the driver cannot boot, so the
// mistake shows at create.
func checkFirecrackerImage(m *image.Manifest, ref string) error {
	switch {
	case m.GuestOS() != image.OSLinux:
		return fmt.Errorf("image %s is a %s image; firecracker runs Linux guests only", ref, m.GuestOS())
	case m.Arch != hostGuestArch():
		return fmt.Errorf("image %s is %s but this host is %s; a microVM runs natively and cannot emulate another architecture", ref, m.Arch, hostGuestArch())
	case m.Kernel == "":
		return fmt.Errorf("image %s has no kernel; firecracker has no firmware, so it boots a kernel directly (see docs/backends/firecracker.md)", ref)
	case m.Disk != "" && m.DiskFormat != "raw":
		return fmt.Errorf("image %s has a %s disk; firecracker attaches raw disks only (convert with `qemu-img convert -O raw`)", ref, m.DiskFormat)
	}
	return nil
}

const fcShareWhy = ", Firecracker has no virtio-fs or 9p device"

// checkFirecrackerMounts allows copy mounts only. A host directory cannot be
// shared into a microVM, so a share is a typed not-supported error.
func checkFirecrackerMounts(mounts []config.Mount) error {
	for i, m := range mounts {
		if m.Mode != config.MountCopy {
			return fmt.Errorf("mounts[%d]: mode share is %w%s; use mode: copy", i, ErrNotSupported, fcShareWhy)
		}
	}
	return checkMounts(image.OSLinux, mounts, fcShareWhy)
}

// Create defines the VM and copies its disk. It does not start it.
func (b *firecrackerBackend) Create(_ context.Context, spec CreateSpec) (VM, error) {
	c := spec.Config
	if !vmIDPattern.MatchString(c.Name) {
		return VM{}, fmt.Errorf("invalid vm name %q", c.Name)
	}
	if spec.ImagePath == "" {
		return VM{}, errors.New("create: no image path")
	}
	manifest, err := image.LoadManifest(spec.ImagePath)
	if err != nil {
		return VM{}, err
	}
	ref := c.Image.Name + ":" + orDefault(c.Image.Tag)
	if err := checkFirecrackerImage(manifest, ref); err != nil {
		return VM{}, err
	}
	if err := checkDisplay("the firecracker driver", c.Display, "a microVM has no display", 1); err != nil {
		return VM{}, err
	}
	if err := checkFirecrackerMounts(c.Mounts); err != nil {
		return VM{}, err
	}
	if err := checkProvision(image.OSLinux, c.Provision); err != nil {
		return VM{}, err
	}
	mounts, err := resolveMounts(c.Mounts)
	if err != nil {
		return VM{}, err
	}

	dir := b.vmDir(c.Name)
	if len(filepath.Join(dir, "vsock.sock")) > maxSocketPath {
		return VM{}, fmt.Errorf("state path %q is too long for unix sockets; set BACKROOM_HOME to a shorter directory", dir)
	}
	if err := os.MkdirAll(b.vmsDir(), 0o700); err != nil {
		return VM{}, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return VM{}, fmt.Errorf("%w: %q", ErrExists, c.Name)
		}
		return VM{}, err
	}
	ok := false
	netIndex := -1
	defer func() {
		if !ok {
			_ = os.RemoveAll(dir)
			b.releaseNet(netIndex, c.Name)
		}
	}()

	if manifest.Disk != "" {
		disk := filepath.Join(dir, "disk.img")
		if err := cloneFile(filepath.Join(spec.ImagePath, manifest.Disk), disk); err != nil {
			return VM{}, fmt.Errorf("copy image disk: %w", err)
		}
		if err := growDisk(disk, uint64(c.Resources.Disk)); err != nil {
			return VM{}, err
		}
	}
	rec := &fcRecord{
		ID:        c.Name,
		Created:   time.Now().UTC(),
		ImagePath: spec.ImagePath,
		CPUs:      max(c.Resources.CPUs, 1),
		MemoryMiB: uint64(c.Resources.Memory / config.MiB),
		Ports:     c.Ports,
		Network:   c.Network.Mode,
		Exec:      c.ExecDefaults(),
		Mounts:    mounts,
		Provision: c.Provision,
		State:     StateCreated,
	}
	if c.Network.Mode != config.NetworkNone {
		if netIndex, err = b.allocNet(c.Name); err != nil {
			return VM{}, err
		}
		rec.NetIndex = &netIndex
	}
	if err := b.save(dir, rec); err != nil {
		return VM{}, err
	}
	ok = true
	return VM{ID: c.Name, Name: c.Name}, nil
}

// bootArgs is the kernel command line: the image's own, plus what a
// Firecracker guest needs when the image did not say. Options the image sets
// are never overridden.
func fcBootArgs(m *image.Manifest, hasDisk bool, n *firecracker.Net) string {
	args := strings.Fields(m.Cmdline)
	has := func(prefix string) bool {
		for _, a := range args {
			if a == prefix || strings.HasPrefix(a, prefix+"=") {
				return true
			}
		}
		return false
	}
	add := func(key, full string) {
		if !has(key) {
			args = append(args, full)
		}
	}
	add("console", "console=ttyS0")
	add("reboot", "reboot=k")
	add("panic", "panic=1")
	if m.Arch == "amd64" {
		add("pci", "pci=off")
	}
	if hasDisk {
		add("root", "root=/dev/vda")
		add("rw", "rw")
	}
	if n != nil {
		add("ip", n.KernelIPArg())
	}
	return strings.Join(args, " ")
}

// netOf returns the addressing of the VM's network, nil when it has none.
func (rec *fcRecord) netOf() (*firecracker.Net, error) {
	if rec.NetIndex == nil {
		return nil, nil
	}
	n, err := firecracker.NetFor(*rec.NetIndex)
	if err != nil {
		return nil, err
	}
	return &n, nil
}

func (b *firecrackerBackend) client(dir string) agent.Client {
	uds := filepath.Join(dir, "vsock.sock")
	// A microVM is up in a fraction of a second, so poll often: the default
	// pause would be a visible part of the boot time.
	return agent.Client{Poll: 20 * time.Millisecond, Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
		return firecracker.DialVsock(ctx, uds, firecracker.AgentPort)
	}}
}

// Start boots the VM and returns once the guest agent answers, so exec works
// as soon as it returns. It is a no-op for a VM that is already running.
func (b *firecrackerBackend) Start(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if _, running := b.livePID(dir); running {
		if rec.State == StatePaused {
			return pausedErr(id)
		}
		return nil
	}
	manifest, err := image.LoadManifest(rec.ImagePath)
	if err != nil {
		return err
	}
	bin, err := b.bin()
	if err != nil {
		return err
	}
	n, err := rec.netOf()
	if err != nil {
		return err
	}
	if err := b.releaseStale(ctx, rec, dir); err != nil {
		return err
	}
	logPath := filepath.Join(dir, "firecracker.log")
	_ = os.Remove(logPath) // each boot has its own log; the driver's notes and firecracker's output share it

	// From here on a failure must undo what was set up.
	ok := false
	defer func() {
		if !ok {
			_ = b.Stop(context.WithoutCancel(ctx), id)
		}
	}()

	if n != nil {
		warn, err := b.net.Up(ctx, *n, rec.Network != config.NetworkNone)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "net.up"), []byte(n.Tap), 0o600); err != nil {
			return err
		}
		if warn != "" {
			appendLog(logPath, "backroom: "+warn)
		}
	}
	if fw := portsForwards(rec.Ports); len(fw) > 0 && n != nil {
		pid, err := b.fwd.Start(ctx, dir, n.GuestIP.String(), fw)
		if err != nil {
			return fmt.Errorf("port forwards: %w", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "portfwd.pid"), []byte(strconv.Itoa(pid)), 0o600); err != nil {
			return err
		}
	}

	started := time.Now() // boot time starts when firecracker is launched, after the host side is ready
	pid, exited, err := startDetached(bin, []string{"--api-sock", filepath.Join(dir, "api.sock"), "--id", id}, nil, logPath)
	if err != nil {
		return fmt.Errorf("start firecracker: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "firecracker.pid"), []byte(strconv.Itoa(pid)), 0o600); err != nil {
		return err
	}
	api := firecracker.NewClient(filepath.Join(dir, "api.sock"))
	alive := func() bool {
		select {
		case <-exited:
			return false
		default:
			return true
		}
	}
	if err := api.WaitReady(ctx, 10*time.Second, alive); err != nil {
		return fmt.Errorf("%w\nfirecracker log %s:\n%s", err, logPath, tail(logPath))
	}
	cfg := firecracker.Config{
		Kernel:    filepath.Join(rec.ImagePath, manifest.Kernel),
		BootArgs:  fcBootArgs(manifest, manifest.Disk != "", n),
		CPUs:      rec.CPUs,
		MemoryMiB: rec.MemoryMiB,
		VsockUDS:  filepath.Join(dir, "vsock.sock"),
	}
	if manifest.Initrd != "" {
		cfg.Initrd = filepath.Join(rec.ImagePath, manifest.Initrd)
	}
	if manifest.Disk != "" {
		cfg.Disk = filepath.Join(dir, "disk.img")
	}
	if n != nil {
		cfg.Net = &firecracker.NetDevice{Tap: n.Tap, MAC: n.MAC}
	}
	if err := api.Boot(ctx, cfg); err != nil {
		return Booted(fmt.Errorf("%w\nfirecracker log %s:\n%s", err, logPath, tail(logPath)))
	}

	// Stop waiting early if the process dies (for example a guest kernel panic).
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-exited:
			cancel()
		case <-waitCtx.Done():
		}
	}()
	client := b.client(dir)
	if err := client.WaitReady(waitCtx, bootTimeout()); err != nil {
		return Booted(fmt.Errorf("guest did not become ready: %w\nfirecracker log %s:\n%s", err, logPath, tail(logPath)))
	}
	rec.BootMillis = time.Since(started).Milliseconds()

	if err := b.setup(ctx, rec, dir, client); err != nil {
		return Booted(err)
	}
	rec.State = StateRunning
	if err := b.save(dir, rec); err != nil {
		return Booted(err)
	}
	ok = true
	return nil
}

// setup runs what the definition asks for once the guest agent answers: the
// copy mounts, then the provision steps, both on the first boot only. A
// failure fails Start, which stops the VM; the next Start tries again.
func (b *firecrackerBackend) setup(ctx context.Context, rec *fcRecord, dir string, client agent.Client) error {
	if !rec.Copied {
		copied := false
		for _, mt := range rec.Mounts {
			copied = true
			if err := copyMount(ctx, client, image.OSLinux, mt); err != nil {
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
	if err := runProvision(ctx, client, image.OSLinux, rec.Provision); err != nil {
		return err
	}
	rec.Provisioned = true
	return b.save(dir, rec)
}

// Stop powers the VM off immediately, like pulling the plug; VMs are
// ephemeral, so the guest gets no chance to flush.
func (b *firecrackerBackend) Stop(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	var stopErr error
	if pid, running := b.livePID(dir); running {
		killPID(pid)
		if !waitGone(pid, dir, fcStopWait) {
			stopErr = fmt.Errorf("vm %q: firecracker process %d did not exit", id, pid)
		}
	}
	if err := b.releaseStale(ctx, rec, dir); err != nil && stopErr == nil {
		stopErr = err
	}
	if stopErr != nil {
		return stopErr
	}
	if rec.State != StateStopped {
		rec.State = StateStopped
		return b.save(dir, rec)
	}
	return nil
}

// StopGraceful sends Ctrl+Alt+Del to the guest and waits up to grace for
// firecracker to exit on its own, then falls back to Stop. Firecracker has no
// ACPI power button, and only implements Ctrl+Alt+Del on amd64, so on arm64
// this is Stop.
func (b *firecrackerBackend) StopGraceful(ctx context.Context, id string, grace time.Duration) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if pid, running := b.livePID(dir); running && hostGuestArch() == "amd64" {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		api := firecracker.NewClient(filepath.Join(dir, "api.sock"))
		if rec.State == StatePaused {
			_ = api.SetPaused(cctx, false) // a frozen guest cannot act on Ctrl+Alt+Del
		}
		err := api.CtrlAltDel(cctx)
		cancel()
		if err == nil {
			waitGone(pid, dir, grace)
		}
	}
	return b.Stop(ctx, id)
}

// Delete stops the VM if needed and removes all of its files.
func (b *firecrackerBackend) Delete(ctx context.Context, id string) error {
	rec, _, err := b.load(id)
	if err != nil {
		return err
	}
	if err := b.Stop(ctx, id); err != nil {
		return err
	}
	if err := os.RemoveAll(b.vmDir(id)); err != nil {
		return err
	}
	if rec.NetIndex != nil {
		b.releaseNet(*rec.NetIndex, id)
	}
	return nil
}

// running loads the VM and requires it to be running.
func (b *firecrackerBackend) running(id string) (*fcRecord, string, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return nil, "", err
	}
	if _, running := b.livePID(dir); !running {
		return nil, "", fmt.Errorf("vm %q is not running", id)
	}
	return rec, dir, nil
}

// active is running plus not paused: what an operation needs when it talks to
// the guest.
func (b *firecrackerBackend) active(id string) (*fcRecord, string, error) {
	rec, dir, err := b.running(id)
	if err != nil {
		return nil, "", err
	}
	if rec.State == StatePaused {
		return nil, "", pausedErr(id)
	}
	return rec, dir, nil
}

// Exec runs a command in the guest through the agent and waits for it.
func (b *firecrackerBackend) Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error) {
	rec, dir, err := b.active(id)
	if err != nil {
		return ExecResult{}, err
	}
	if req, err = applyExecDefaults(rec.Exec, req); err != nil {
		return ExecResult{}, err
	}
	resp, err := b.client(dir).Exec(ctx, req.Command, req.Env, req.Dir, req.User)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ExitCode: resp.ExitCode, Stdout: resp.Stdout, Stderr: resp.Stderr}, nil
}

// ExecStream runs a command in the guest through the agent and streams its output.
func (b *firecrackerBackend) ExecStream(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	rec, dir, err := b.active(id)
	if err != nil {
		return 0, err
	}
	if req, err = applyExecDefaults(rec.Exec, req); err != nil {
		return 0, err
	}
	return execStreamIO(ctx, b.client(dir), req, stdout, stderr)
}

// Copy copies a file or directory between the host and a running guest through
// the agent, with the rules of cp.
func (b *firecrackerBackend) Copy(ctx context.Context, id string, req CopyRequest) error {
	_, dir, err := b.active(id)
	if err != nil {
		return err
	}
	if req.ToGuest {
		return b.client(dir).Put(ctx, req.HostPath, req.GuestPath)
	}
	return b.client(dir).Get(ctx, req.GuestPath, req.HostPath)
}

// Status reports the VM's state, checking that a "running" VM still is. Addr is
// the guest's address on the host's tap.
func (b *firecrackerBackend) Status(ctx context.Context, id string) (Status, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return Status{}, err
	}
	if _, running := b.livePID(dir); running {
		if rec.State != StatePaused {
			rec.State = StateRunning
		}
	} else if rec.State == StateRunning || rec.State == StatePaused {
		rec.State = StateStopped          // firecracker went away without a Stop
		_ = b.releaseStale(ctx, rec, dir) // net.up stays on failure so Start or Stop retries the tap removal
		if err := b.save(dir, rec); err != nil {
			return Status{}, err
		}
	}
	st := Status{VM: VM{ID: rec.ID, Name: rec.ID}, State: rec.State}
	if n, _ := rec.netOf(); n != nil && rec.State == StateRunning {
		st.Addr = n.GuestIP.String()
	}
	return st, nil
}

// List returns every VM, sorted by name.
func (b *firecrackerBackend) List(ctx context.Context) ([]Status, error) {
	entries, err := os.ReadDir(b.vmsDir())
	if errors.Is(err, os.ErrNotExist) {
		return []Status{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Status{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		st, err := b.Status(ctx, e.Name())
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].VM.Name < out[j].VM.Name })
	return out, nil
}

// Screenshot is not supported: a microVM has no display device.
func (b *firecrackerBackend) Screenshot(_ context.Context, id string) ([]byte, error) {
	if _, _, err := b.load(id); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%s backend: screenshot: %w (a Firecracker microVM has no display device; use exec to inspect the guest)", config.BackendFirecracker, ErrNotSupported)
}

// Input is not supported: a microVM has no keyboard or pointer device.
func (b *firecrackerBackend) Input(_ context.Context, id string, _ InputEvent) error {
	if _, _, err := b.load(id); err != nil {
		return err
	}
	return fmt.Errorf("%s backend: input: %w (a Firecracker microVM has no keyboard or pointer device; use exec to drive the guest)", config.BackendFirecracker, ErrNotSupported)
}

// livePID returns the firecracker pid recorded for the VM and whether it is alive.
func (b *firecrackerBackend) livePID(dir string) (int, bool) {
	return readLivePID(filepath.Join(dir, "firecracker.pid"), dir)
}

func (b *firecrackerBackend) cleanRuntimeFiles(dir string) {
	for _, f := range []string{"api.sock", "vsock.sock", "firecracker.pid", "portfwd.pid", "portfwd.ready", "net.up"} {
		_ = os.Remove(filepath.Join(dir, f))
	}
}

// releaseStale frees what a firecracker that died without Stop left behind:
// the port forward helper and the tap, then the runtime files.
func (b *firecrackerBackend) releaseStale(ctx context.Context, rec *fcRecord, dir string) error {
	b.stopForwarder(dir)
	err := b.netDown(ctx, rec, dir)
	keep, _ := os.ReadFile(filepath.Join(dir, "net.up")) //nolint:gosec // inside the vm dir
	b.cleanRuntimeFiles(dir)
	if err != nil {
		_ = os.WriteFile(filepath.Join(dir, "net.up"), keep, 0o600) //nolint:gosec // inside the vm dir, built by the driver
	}
	return err
}

// stopForwarder ends the port forward helper of the VM, if any.
func (b *firecrackerBackend) stopForwarder(dir string) {
	if pid, ok := readLivePID(filepath.Join(dir, "portfwd.pid"), dir); ok {
		killPID(pid)
		waitGone(pid, dir, fcStopWait)
	}
}

// netDown removes the tap and rules, if Start set them up.
func (b *firecrackerBackend) netDown(ctx context.Context, rec *fcRecord, dir string) error {
	if _, err := os.Stat(filepath.Join(dir, "net.up")); err != nil {
		return nil
	}
	n, err := rec.netOf()
	if err != nil || n == nil {
		return err
	}
	if err := b.net.Down(ctx, *n); err != nil {
		return fmt.Errorf("remove tap %s: %w", n.Tap, err)
	}
	return nil
}

// readLivePID reads a pid file and reports whether the process is alive and
// belongs to the VM at dir.
func readLivePID(file, dir string) (int, bool) {
	data, err := os.ReadFile(file) //nolint:gosec // inside the vm dir
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return 0, false
	}
	return pid, pidAlive(pid, dir)
}

func portsForwards(ports []config.Port) []config.Forward {
	var out []config.Forward
	for _, p := range ports {
		out = append(out, p.Forwards()...)
	}
	return out
}
