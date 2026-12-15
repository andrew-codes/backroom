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
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/paths"
	"github.com/andrew-codes/backroom/internal/qemu"
	"github.com/andrew-codes/backroom/internal/savedstate"
)

// maxSocketPath is the shortest sun_path limit among Linux and the BSDs, less
// the terminating NUL, so a VM directory that fits works everywhere.
const maxSocketPath = 100

// qemuStopGrace is how long Stop waits for qemu to exit after the QMP quit
// before it kills the process.
var qemuStopGrace = 10 * time.Second

var vmIDPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// newQEMUDefault returns the QEMU driver with state under paths.Home.
func newQEMUDefault() (Backend, error) {
	home, err := paths.Home()
	if err != nil {
		return nil, err
	}
	return newQEMU(home), nil
}

// qemuBackend runs each VM as a detached qemu-system process and keeps its
// files in <home>/vms/<name>/. Operations it does not implement come from the
// embedded stub. amd64 guests use KVM (Linux) or HVF (Intel Mac) when the host
// matches, else TCG. arm64 guests use KVM (arm64 Linux host) or HVF (Apple
// silicon Mac) when the host matches, else TCG, and are either Windows 11 on
// ARM (UEFI and a software TPM from swtpm) or Linux (direct kernel boot, or
// UEFI from the disk).
type qemuBackend struct {
	stub
	home string
}

func newQEMU(home string) *qemuBackend { return &qemuBackend{stub: stub{name: "qemu"}, home: home} }

// vmRecord is the persisted definition and last known state of one VM.
type vmRecord struct {
	ID        string        `json:"id"`
	Created   time.Time     `json:"created"`
	ImagePath string        `json:"image_path"`
	CPUs      int           `json:"cpus"`
	MemoryMiB uint64        `json:"memory_mib"`
	Ports     []config.Port `json:"ports,omitempty"`
	// Network is the definition's network mode; empty means nat.
	Network string `json:"network,omitempty"`
	// Display is the definition's display size; zero keeps the device default.
	Display config.Display `json:"display,omitzero"`
	// Exec holds the definition's exec defaults: secret references, not values.
	Exec config.ExecDefaults `json:"exec,omitzero"`
	// Mounts are the host directories brought into the guest, with absolute
	// sources. Shares are mounted on every boot; copies are made once.
	Mounts []vmMount `json:"mounts,omitempty"`
	// Copied is set once the copy mounts were made on first boot.
	Copied bool `json:"copied,omitempty"`
	// Provision are the first-boot steps; Provisioned is set once they all ran.
	Provision   []config.Provision `json:"provision,omitempty"`
	Provisioned bool               `json:"provisioned,omitempty"`
	// AgentOnCOM is set for a Windows amd64 guest, whose agent channel is the
	// COM1 serial port: it drops host to guest lines over about 4 KB.
	AgentOnCOM bool  `json:"agent_on_com,omitempty"`
	State      State `json:"state"`
	// diskChain is the snapshot and branch state of the disk (layers.go).
	diskChain
}

func (b *qemuBackend) vmDir(id string) string { return filepath.Join(paths.VMs(b.home), id) }

func (b *qemuBackend) load(id string) (*vmRecord, string, error) {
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
	var rec vmRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, "", fmt.Errorf("read state of vm %q: %w", id, err)
	}
	return &rec, dir, nil
}

func (b *qemuBackend) save(dir string, rec *vmRecord) error {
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

// Create defines the VM and its copy-on-write disk. It does not start it.
func (b *qemuBackend) Create(ctx context.Context, spec CreateSpec) (VM, error) {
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
	if manifest.DiskFormat == image.DiskRootFS {
		return VM{}, errors.New("this image is a WSL 2 root file system archive (disk_format \"rootfs\"); only the wsl2 backend runs it, on a Windows host")
	}
	if manifest.GuestOS() == image.OSWindows && c.Resources.Memory < 2*config.GiB {
		return VM{}, fmt.Errorf("a windows guest needs at least 2GiB of memory, got %s", c.Resources.Memory)
	}
	if err := checkDisplay("the qemu driver", c.Display, qemuDisplaySizeWhy(manifest), 1); err != nil {
		return VM{}, err
	}
	if err := FirstDefinitionError(config.BackendQEMU, Guest{OS: manifest.GuestOS(), AgentReady: true}, c); err != nil {
		return VM{}, err
	}
	mounts, err := resolveMounts(c.Mounts)
	if err != nil {
		return VM{}, err
	}
	qemuImg, err := exec.LookPath("qemu-img")
	if err != nil {
		return VM{}, errors.New("qemu-img not found on PATH; install QEMU (for example the qemu-utils package)")
	}

	dir := b.vmDir(c.Name)
	if len(filepath.Join(dir, "agent.sock")) > maxSocketPath {
		return VM{}, fmt.Errorf("state path %q is too long for unix sockets; set BACKROOM_HOME to a shorter directory", dir)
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

	args := []string{"create", "-f", "qcow2"}
	if manifest.Disk != "" {
		args = append(args, "-b", filepath.Join(spec.ImagePath, manifest.Disk), "-F", manifest.DiskFormat)
	}
	args = append(args, filepath.Join(dir, "disk.qcow2"), strconv.FormatUint(uint64(c.Resources.Disk), 10))
	if out, err := exec.CommandContext(ctx, qemuImg, args...).CombinedOutput(); err != nil { //nolint:gosec // fixed binary, validated args
		return VM{}, fmt.Errorf("create disk: %w: %s", err, strings.TrimSpace(string(out)))
	}

	// A Windows guest and an arm64 Linux guest that boots from its disk need UEFI.
	if needsUEFI(manifest) {
		if err := b.seedUEFIVars(dir, spec.ImagePath, manifest); err != nil {
			return VM{}, err
		}
	}

	rec := &vmRecord{
		ID:         c.Name,
		Created:    time.Now().UTC(),
		ImagePath:  spec.ImagePath,
		CPUs:       c.Resources.CPUs,
		MemoryMiB:  uint64(c.Resources.Memory / config.MiB),
		Ports:      c.Ports,
		Network:    c.Network.Mode,
		Display:    c.Display,
		Exec:       c.ExecDefaults(),
		Mounts:     mounts,
		Provision:  c.Provision,
		State:      StateCreated,
		AgentOnCOM: usesCOM(manifest),
	}
	if err := b.save(dir, rec); err != nil {
		return VM{}, err
	}
	ok = true
	return VM{ID: c.Name, Name: c.Name}, nil
}

// needsUEFI says whether the guest boots from UEFI firmware with its own
// variable store: every Windows guest, and an arm64 Linux guest with no kernel.
func needsUEFI(m *image.Manifest) bool {
	if m.GuestOS() == image.OSWindows {
		return true
	}
	return m.Arch == qemu.ArchARM64 && m.Kernel == ""
}

// qemuDisplaySizeWhy says why a guest's screen size cannot be set, or "" when
// it can. A Windows arm64 guest uses ramfb, whose mode the firmware picks. A
// Windows amd64 guest keeps the mode OVMF picks on the std VGA card, because
// Windows' basic display driver does not follow a size backroom could ask for.
// Every other guest has a display device with a size property.
func qemuDisplaySizeWhy(m *image.Manifest) string {
	if m.GuestOS() != image.OSWindows {
		return ""
	}
	if m.Arch == qemu.ArchARM64 {
		return "a Windows arm64 guest uses a ramfb framebuffer whose size the firmware picks"
	}
	return "backroom neither sets nor verifies a screen size for a Windows amd64 guest: its basic display driver keeps the mode the firmware picks"
}

// Start boots the VM and returns once the guest agent answers, so exec works
// as soon as it returns. It is a no-op for a VM that is already running.
func (b *qemuBackend) Start(ctx context.Context, id string) error {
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
	binName := qemu.BinaryFor(manifest.Arch)
	bin, err := exec.LookPath(binName)
	if err != nil {
		return fmt.Errorf("%s not found on PATH; install QEMU (for example the qemu package, or qemu-system-x86)", binName)
	}

	restore, err := b.savedToRestore(ctx, id, rec, dir, manifest, bin)
	if err != nil {
		return err
	}
	b.cleanRuntimeFiles(dir)
	m, err := b.buildMachine(ctx, id, rec, dir, manifest, bin, true)
	if err != nil {
		return err
	}
	if restore != nil {
		m.Incoming = restore.uri
	}

	logPath := filepath.Join(dir, "qemu.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // inside the vm dir
	if err != nil {
		b.stopSwtpm(dir)
		return err
	}
	defer func() { _ = logFile.Close() }()
	cmd := exec.CommandContext(ctx, bin, m.Args()...) //nolint:gosec // fixed binary, args built by qemu.Machine
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.Env = append(os.Environ(), qemuEnv...)
	if err := cmd.Run(); err != nil {
		b.stopSwtpm(dir)
		return fmt.Errorf("start qemu: %w\n%s", err, tail(logPath)) // refused to launch: the guest never ran
	}

	pid, ok := b.livePID(dir)
	if !ok {
		b.stopSwtpm(dir)
		return Booted(fmt.Errorf("qemu exited right after start\n%s", tail(logPath)))
	}

	if restore != nil {
		if err := b.continueRestored(ctx, dir, pid); err != nil {
			b.abortRestore(dir, pid)
			hint := restoreHint(id)
			if _, ok, rerr := savedstate.Read(b.savedDir(dir)); rerr != nil || !ok {
				hint = fmt.Sprintf("\nThe saved state was already used up. Boot the VM from its disk with `backroom up --fresh %s`.", id)
			}
			return Booted(fmt.Errorf("start %s from its saved state: %w\n%s%s", id, err, tail(logPath), hint))
		}
	}

	// Stop waiting early if the process dies (for example a guest kernel panic).
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		for waitCtx.Err() == nil {
			time.Sleep(500 * time.Millisecond)
			if !pidAlive(pid, dir) {
				cancel()
			}
		}
	}()
	client := b.agentClient(dir, usesCOM(manifest))
	if err := client.WaitReady(waitCtx, qemuBootTimeout(manifest)); err != nil {
		_ = b.Stop(context.WithoutCancel(ctx), id)
		return Booted(fmt.Errorf("guest did not become ready (accel %s): %w\nqemu log %s:\n%s", m.Accel, err, logPath, tail(logPath)))
	}

	if restore != nil {
		stepGuestClock(ctx, client, id, manifest.GuestOS())
	} else {
		// A restored guest has its mounts, copies and provisioning in memory already.
		if err := b.setup(ctx, rec, dir, client); err != nil {
			_ = b.Stop(context.WithoutCancel(ctx), id)
			return Booted(err)
		}
	}
	rec.State = StateRunning
	return Booted(b.save(dir, rec))
}

// buildMachine assembles the qemu machine of VM id from its record and image:
// the same command line for a boot, a save and a restore, which is why a saved
// state can be checked against it. launchTPM starts swtpm for a Windows guest;
// a caller that only needs the command line passes false.
func (b *qemuBackend) buildMachine(ctx context.Context, id string, rec *vmRecord, dir string, manifest *image.Manifest, bin string, launchTPM bool) (qemu.Machine, error) {
	m := qemu.Machine{
		Name:        id,
		Arch:        manifest.Arch,
		Accel:       detectAccel(manifest.Arch),
		CPUs:        rec.CPUs,
		MemoryMiB:   rec.MemoryMiB,
		Disk:        filepath.Join(dir, "disk.qcow2"),
		DiskFormat:  "qcow2",
		QMPSocket:   filepath.Join(dir, "qmp.sock"),
		AgentSocket: filepath.Join(dir, "agent.sock"),
		PIDFile:     filepath.Join(dir, "qemu.pid"),
		Ports:       rec.Ports,
		NoNetwork:   rec.Network == config.NetworkNone,
		Width:       rec.Display.Width,
		Height:      rec.Display.Height,
		OS:          manifest.GuestOS(),
	}
	for i, mt := range rec.Mounts {
		if mt.isCopy() {
			continue // copied in by setup, not shared
		}
		m.Shares = append(m.Shares, qemu.Share{Tag: qemu.ShareTag(i), Path: mt.Source, ReadOnly: mt.ReadOnly})
	}
	if manifest.Kernel != "" {
		m.Kernel = filepath.Join(rec.ImagePath, manifest.Kernel)
		m.Cmdline = manifest.Cmdline
		if manifest.Arch == qemu.ArchARM64 {
			m.Cmdline = strings.TrimSpace(m.Cmdline + " " + qemu.AgentCmdlineArg)
		}
		if manifest.Initrd != "" {
			m.Initrd = filepath.Join(rec.ImagePath, manifest.Initrd)
		}
	}
	if needsUEFI(manifest) {
		if err := b.prepareFirmware(ctx, dir, bin, manifest, &m, launchTPM); err != nil {
			return m, err
		}
	}
	return m, nil
}

// abortRestore ends a qemu that failed to load a saved state, leaving the
// saved state in place: the guest never ran, so the state is still valid.
func (b *qemuBackend) abortRestore(dir string, pid int) {
	if pidAlive(pid, dir) {
		killPID(pid)
		waitGone(pid, dir, 5*time.Second)
	}
	b.stopSwtpm(dir)
	b.cleanRuntimeFiles(dir)
}

// Stop powers the VM off immediately, like pulling the plug; VMs are
// ephemeral, so the guest gets no chance to flush.
func (b *qemuBackend) Stop(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	pid, running := b.livePID(dir)
	if !running {
		// A saved VM has no process; stopping it discards the saved memory,
		// which is what powering it off means.
		if err := savedstate.Discard(b.savedDir(dir)); err != nil {
			return err
		}
	}
	if running {
		if q, err := qemu.DialQMP(ctx, filepath.Join(dir, "qmp.sock")); err == nil {
			_, _ = q.Execute("quit", nil) // the connection drops as qemu exits
			_ = q.Close()
		}
		if !waitGone(pid, dir, qemuStopGrace) {
			killPID(pid)
			if !waitGone(pid, dir, 5*time.Second) {
				return fmt.Errorf("vm %q: qemu process %d did not exit", id, pid)
			}
		}
	}
	b.stopSwtpm(dir)
	b.cleanRuntimeFiles(dir)
	if rec.State != StateStopped {
		rec.State = StateStopped
		return b.save(dir, rec)
	}
	return nil
}

// StopGraceful sends an ACPI power-down to the guest, waits up to grace for
// qemu to exit on its own, then falls back to Stop.
func (b *qemuBackend) StopGraceful(ctx context.Context, id string, grace time.Duration) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if pid, running := b.livePID(dir); running {
		if q, err := qemu.DialQMP(ctx, filepath.Join(dir, "qmp.sock")); err == nil {
			if rec.State == StatePaused {
				// A frozen guest cannot act on the power-down, so let it run first.
				_, _ = q.Execute("cont", nil)
			}
			_, _ = q.Execute("system_powerdown", nil)
			_ = q.Close()
			waitGone(pid, dir, grace)
		}
	}
	return b.Stop(ctx, id)
}

// Delete stops the VM if needed and removes all of its files.
func (b *qemuBackend) Delete(ctx context.Context, id string) error {
	if err := b.Stop(ctx, id); err != nil {
		return err
	}
	if err := os.RemoveAll(b.vmDir(id)); err != nil {
		return err
	}
	b.collectLayers()
	return nil
}

// Exec runs a command in the guest through the agent and waits for it.
func (b *qemuBackend) Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return ExecResult{}, err
	}
	if _, running := b.livePID(dir); !running {
		return ExecResult{}, b.notRunning(id, dir)
	}
	if rec.State == StatePaused {
		return ExecResult{}, pausedErr(id)
	}
	if req, err = applyExecDefaults(rec.Exec, req); err != nil {
		return ExecResult{}, err
	}
	resp, err := b.agentClient(dir, rec.AgentOnCOM).Exec(ctx, req.Command, req.Env, req.Dir, req.User)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ExitCode: resp.ExitCode, Stdout: resp.Stdout, Stderr: resp.Stderr}, nil
}

// Copy copies a file or directory between the host and a running guest through
// the agent, with the rules of cp.
func (b *qemuBackend) Copy(ctx context.Context, id string, req CopyRequest) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if _, running := b.livePID(dir); !running {
		return b.notRunning(id, dir)
	}
	if rec.State == StatePaused {
		return pausedErr(id)
	}
	client := b.agentClient(dir, rec.AgentOnCOM)
	if req.ToGuest {
		return client.Put(ctx, req.HostPath, req.GuestPath)
	}
	return client.Get(ctx, req.GuestPath, req.HostPath)
}

// usesCOM says whether the guest's agent channel is a Windows COM port: a
// Windows amd64 guest, where the arm64 one uses virtio-serial.
func usesCOM(m *image.Manifest) bool {
	return m.GuestOS() == image.OSWindows && m.Arch != qemu.ArchARM64
}

// agentClient dials the VM's agent socket. A guest on COM1 loses host to guest
// lines over about 4 KB (decision 0047), so it gets small chunks.
func (b *qemuBackend) agentClient(dir string, onCOM bool) agent.Client {
	c := agent.Client{Socket: filepath.Join(dir, "agent.sock")}
	if onCOM {
		c.Chunk = agent.COMChunk
	}
	return c
}

// ExecStream runs a command in the guest through the agent and streams its output.
func (b *qemuBackend) ExecStream(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return 0, err
	}
	if _, running := b.livePID(dir); !running {
		return 0, b.notRunning(id, dir)
	}
	if rec.State == StatePaused {
		return 0, pausedErr(id)
	}
	if req, err = applyExecDefaults(rec.Exec, req); err != nil {
		return 0, err
	}
	return execStreamIO(ctx, b.agentClient(dir, rec.AgentOnCOM), req, stdout, stderr)
}

// Status reports the VM's state, checking that a "running" VM still is.
func (b *qemuBackend) Status(_ context.Context, id string) (Status, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return Status{}, err
	}
	if _, running := b.livePID(dir); running {
		if rec.State != StatePaused {
			rec.State = StateRunning
		}
	} else if savedstate.Has(b.savedDir(dir)) {
		rec.State = StateSaved
	} else if rec.State == StateRunning || rec.State == StatePaused || rec.State == StateSaved {
		rec.State = StateStopped // qemu went away without a Stop
		b.cleanRuntimeFiles(dir)
		if err := b.save(dir, rec); err != nil {
			return Status{}, err
		}
	}
	return Status{VM: VM{ID: rec.ID, Name: rec.ID}, State: rec.State}, nil
}

// List returns every VM, sorted by name.
func (b *qemuBackend) List(ctx context.Context) ([]Status, error) {
	entries, err := os.ReadDir(paths.VMs(b.home))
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

// Screenshot captures the guest display as PNG through QMP; it never touches
// the host screen.
func (b *qemuBackend) Screenshot(ctx context.Context, id string) ([]byte, error) {
	_, dir, err := b.load(id)
	if err != nil {
		return nil, err
	}
	if _, running := b.livePID(dir); !running {
		return nil, b.notRunning(id, dir)
	}
	q, err := qemu.DialQMP(ctx, filepath.Join(dir, "qmp.sock"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = q.Close() }()
	ppm := filepath.Join(dir, "screen.ppm")
	defer func() { _ = os.Remove(ppm) }()
	if _, err := q.Execute("screendump", map[string]any{"filename": ppm}); err != nil {
		return nil, err
	}
	f, err := os.Open(ppm) //nolint:gosec // inside the vm dir
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return qemu.PPMToPNG(f)
}

// livePID returns the qemu pid recorded for the VM and whether it is alive.
func (b *qemuBackend) livePID(dir string) (int, bool) {
	data, err := os.ReadFile(filepath.Join(dir, "qemu.pid")) //nolint:gosec // inside the vm dir
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return 0, false
	}
	return pid, pidAlive(pid, dir)
}

func waitGone(pid int, dir string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !pidAlive(pid, dir) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return !pidAlive(pid, dir)
}

func (b *qemuBackend) cleanRuntimeFiles(dir string) {
	for _, f := range []string{"qmp.sock", "agent.sock", "qemu.pid", "screen.ppm", "size.ppm", tpmSocket, swtpmPID} {
		_ = os.Remove(filepath.Join(dir, f))
	}
}

// detectAccel picks the hardware accelerator when the guest architecture
// matches the host: KVM on an amd64 Linux host with a usable /dev/kvm, HVF on
// macOS. Everything else falls back to software emulation (TCG).
func detectAccel(arch string) string {
	if arch == "" {
		arch = qemu.ArchAMD64
	}
	if hostArch() != arch {
		return qemu.AccelTCG
	}
	return hardwareAccel()
}

// hostArch is the host CPU architecture in the guest architecture's naming.
func hostArch() string {
	if runtime.GOARCH == "arm64" {
		return qemu.ArchARM64
	}
	return qemu.ArchAMD64
}

// qemuBootTimeout is how long Start waits for the guest agent: the
// BACKROOM_BOOT_TIMEOUT override if set, else longer for a Windows guest.
func qemuBootTimeout(m *image.Manifest) time.Duration {
	if m != nil {
		return bootTimeoutFor(m.GuestOS())
	}
	return bootTimeout()
}

// tail returns the last lines of a log file for error messages.
func tail(path string) string {
	data, err := os.ReadFile(path) //nolint:gosec // inside the vm dir
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	return strings.Join(lines, "\n")
}
