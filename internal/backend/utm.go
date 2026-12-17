package backend

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/input"
	"github.com/andrew-codes/backroom/internal/paths"
	"github.com/andrew-codes/backroom/internal/utm"
)

// utmControl is what the utm driver needs of UTM; *utm.Client implements it
// and tests use a fake.
type utmControl interface {
	List(ctx context.Context) ([]utm.Info, error)
	Get(ctx context.Context, name string) (utm.Info, error)
	Create(ctx context.Context, m utm.Machine) (string, error)
	GrowDisk(ctx context.Context, name string, mib uint64) error
	SetSerialPort(ctx context.Context, name string, port int) error
	ClearPortForwards(ctx context.Context, name string) error
	Start(ctx context.Context, name string) error
	Stop(ctx context.Context, name, method string) error
	Delete(ctx context.Context, name string) error
	BundlePath(ctx context.Context, name string) (string, error)
	Duplicate(ctx context.Context, src, dst string) error
	Snapshots(ctx context.Context, name string) ([]utm.Snapshot, error)
	CreateSnapshot(ctx context.Context, vm, name string) error
	RestoreSnapshot(ctx context.Context, vm, name string) error
	DeleteSnapshot(ctx context.Context, vm, name string) error
	CaptureScreen(ctx context.Context, name, path string) error
	ScanCodes(ctx context.Context, name string, codes []int) error
	Click(ctx context.Context, name string, x, y int, button string) error
}

var _ utmControl = utm.Client{}

// utmHost is the host side the driver reaches through: a free TCP port, the
// TCP dial to the guest agent and the host architecture. Tests replace it.
type utmHost interface {
	FreePort() (int, error)
	// PortFree reports whether nothing listens on the localhost port.
	PortFree(port int) bool
	DialAgent(ctx context.Context, port int) (io.ReadWriteCloser, error)
	Arch() string
}

type systemUTMHost struct{}

func (systemUTMHost) FreePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func (systemUTMHost) PortFree(port int) bool {
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}

func (systemUTMHost) DialAgent(ctx context.Context, port int) (io.ReadWriteCloser, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(port))
}

func (systemUTMHost) Arch() string { return runtime.GOARCH }

// Timeouts of the utm driver; variables so tests can shorten them.
var (
	utmStartTimeout = 90 * time.Second
	utmStopGrace    = 20 * time.Second
	utmPoll         = 500 * time.Millisecond
	// utmAgentAnswer is how long a command waits for the guest agent to answer
	// a ping before it gives up. A started guest answers at once, so a silence
	// is a guest whose agent is not running or not on the port backroom dials.
	utmAgentAnswer = 60 * time.Second
	// utmStablePings answers in a row, utmStableGap apart, are what `up` waits
	// for after the first one: a guest that answers once and then reboots or
	// restarts its agent (after a restore, or a power-off) is not up yet.
	utmStablePings = 3
	utmStableGap   = time.Second
)

var utmNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// utmBackend runs each VM as a UTM virtual machine on UTM's QEMU backend and
// keeps backroom's record of it in <home>/utm/<name>/. The guest agent speaks
// over the VM's first serial port, which UTM serves as a localhost TCP port,
// so exec, copy, mounts and provision work as on the qemu driver. UTM owns the
// disk, the emulator process and the display; the driver never touches them
// except through UTM's scripting interface.
type utmBackend struct {
	home string
	ctl  utmControl
	host utmHost
}

var _ Backend = (*utmBackend)(nil)
var _ GracefulStopper = (*utmBackend)(nil)

func newUTM(home string, ctl utmControl, host utmHost) *utmBackend {
	return &utmBackend{home: home, ctl: ctl, host: host}
}

// utmRecord is backroom's stored side of one UTM VM.
type utmRecord struct {
	ID        string        `json:"id"`
	Created   time.Time     `json:"created"`
	ImagePath string        `json:"image_path"`
	Arch      string        `json:"arch"`
	CPUs      int           `json:"cpus"`
	MemoryMiB uint64        `json:"memory_mib"`
	Ports     []config.Port `json:"ports,omitempty"`
	// SerialPort is the localhost TCP port of the guest agent channel.
	SerialPort int                 `json:"serial_port"`
	Exec       config.ExecDefaults `json:"exec,omitzero"`
	Mounts     []vmMount           `json:"mounts,omitempty"`
	Copied     bool                `json:"copied,omitempty"`
	Provision  []config.Provision  `json:"provision,omitempty"`
	// Provisioned is set once every provision step ran.
	Provisioned bool  `json:"provisioned,omitempty"`
	State       State `json:"state"`
}

func (b *utmBackend) Name() string { return config.BackendUTM }

func (b *utmBackend) vmDir(id string) string { return filepath.Join(paths.UTM(b.home), id) }

func (b *utmBackend) load(id string) (*utmRecord, string, error) {
	if !utmNamePattern.MatchString(id) {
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
	var rec utmRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, "", fmt.Errorf("read state of vm %q: %w", id, err)
	}
	return &rec, dir, nil
}

func (b *utmBackend) save(dir string, rec *utmRecord) error {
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

func utmArch(arch string) (string, error) {
	switch arch {
	case "amd64":
		return "x86_64", nil
	case "arm64":
		return "aarch64", nil
	}
	return "", fmt.Errorf("guest architecture %q is not supported by the utm driver", arch)
}

// utmDisplay is the emulated display card UTM's own defaults use per
// architecture; the screen needs one to be captured.
func utmDisplay(utmArch string) string {
	if utmArch == "aarch64" {
		return "virtio-ramfb"
	}
	return "virtio-vga"
}

// utmCheckImage rejects the bundles UTM cannot boot: its scripting interface
// has no kernel, initrd or command line, so the image must boot from its disk
// under UEFI, and the guest agent must run in the guest OS on the first serial
// port.
func utmCheckImage(m *image.Manifest) error {
	switch {
	case m.GuestOS() != image.OSLinux:
		return fmt.Errorf("%w: the utm driver runs Linux guests only; use backend: qemu for a Windows guest", ErrNotSupported)
	case m.Kernel != "" || m.Disk == "":
		return fmt.Errorf("%w: UTM cannot direct-boot a kernel; the utm driver needs an image whose disk boots under UEFI (a bundle with disk and no kernel)", ErrNotSupported)
	case m.DiskFormat != "qcow2" && m.DiskFormat != "raw":
		return fmt.Errorf("%w: the utm driver boots qcow2 or raw disks, this image has %q", ErrNotSupported, m.DiskFormat)
	}
	return nil
}

// diskVirtualSize is the size the guest sees for a qcow2 or raw disk file.
func diskVirtualSize(path, format string) (uint64, error) {
	f, err := os.Open(path) //nolint:gosec // inside the resolved image bundle
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	if format == "raw" {
		st, err := f.Stat()
		if err != nil {
			return 0, err
		}
		return uint64(max(st.Size(), 0)), nil //nolint:gosec // clamped non-negative
	}
	hdr := make([]byte, 32)
	if _, err := io.ReadFull(f, hdr); err != nil {
		return 0, fmt.Errorf("read qcow2 header of %s: %w", path, err)
	}
	if string(hdr[:4]) != "QFI\xfb" {
		return 0, fmt.Errorf("%s is not a qcow2 image", path)
	}
	return binary.BigEndian.Uint64(hdr[24:32]), nil
}

// Create defines the VM in UTM. It does not start it.
func (b *utmBackend) Create(ctx context.Context, spec CreateSpec) (VM, error) {
	c := spec.Config
	if !utmNamePattern.MatchString(c.Name) {
		return VM{}, fmt.Errorf("invalid vm name %q", c.Name)
	}
	if spec.ImagePath == "" {
		return VM{}, errors.New("create: no image path")
	}
	manifest, err := image.LoadManifest(spec.ImagePath)
	if err != nil {
		return VM{}, err
	}
	if err := utmCheckImage(manifest); err != nil {
		return VM{}, err
	}
	arch, err := utmArch(manifest.Arch)
	if err != nil {
		return VM{}, err
	}
	if c.Network.Mode == config.NetworkNone {
		return VM{}, fmt.Errorf("%w: UTM cannot create a VM without a network device; use network.mode: nat", ErrNotSupported)
	}
	if err := checkDisplay("the utm driver", c.Display, "UTM's scripting has no screen size setting", 1); err != nil {
		return VM{}, err
	}
	for i, m := range c.Mounts {
		if m.Mode != config.MountCopy {
			return VM{}, fmt.Errorf("mounts[%d]: %w: UTM scripting cannot attach a share; use mode: copy", i, ErrNotSupported)
		}
	}
	if err := checkMounts(manifest.GuestOS(), c.Mounts, ""); err != nil {
		return VM{}, err
	}
	if err := checkProvision(manifest.GuestOS(), c.Provision); err != nil {
		return VM{}, err
	}
	mounts, err := resolveMounts(c.Mounts)
	if err != nil {
		return VM{}, err
	}
	diskPath := filepath.Join(spec.ImagePath, manifest.Disk)
	virt, err := diskVirtualSize(diskPath, manifest.DiskFormat)
	if err != nil {
		return VM{}, err
	}

	// UTM grows qcow2 drives only. A raw image is refused a larger disk the
	// user asked for, but the default disk size is no request: it is applied to
	// every definition that omits resources.disk, so a raw image keeps its size.
	growDisk := uint64(c.Resources.Disk) > virt
	if growDisk && manifest.DiskFormat != "qcow2" {
		if uint64(c.Resources.Disk) != uint64(config.DefaultDisk) {
			return VM{}, fmt.Errorf("%w: UTM grows qcow2 drives only; resources.disk (%d MiB) is larger than this image's raw disk (%d MiB)", ErrNotSupported,
				uint64(c.Resources.Disk)/uint64(config.MiB), virt/uint64(config.MiB))
		}
		growDisk = false
	}

	host := utm.HostName(c.Name)
	if err := b.requireFreeName(ctx, c.Name); err != nil {
		return VM{}, err
	}
	dir := b.vmDir(c.Name)
	if err := b.clearLeftovers(c.Name); err != nil {
		return VM{}, err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return VM{}, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return VM{}, fmt.Errorf("%w: %q (backroom's state directory %s exists)", ErrExists, c.Name, dir)
		}
		return VM{}, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(dir)
		}
	}()

	port, err := b.host.FreePort()
	if err != nil {
		return VM{}, fmt.Errorf("pick a port for the guest agent: %w", err)
	}
	m := utm.Machine{
		Name: host, Arch: arch, CPUs: c.Resources.CPUs, MemoryMiB: uint64(c.Resources.Memory / config.MiB),
		Disk: diskPath, Hypervisor: manifest.Arch == utmHostArch(b.host), SerialPort: port,
		Display: utmDisplay(arch), Ports: utmForwards(c.Ports),
	}
	if _, err := b.ctl.Create(ctx, m); err != nil {
		return VM{}, fmt.Errorf("create utm vm: %w", err)
	}
	defer func() {
		if !ok {
			_ = b.ctl.Delete(context.WithoutCancel(ctx), host)
		}
	}()
	if want := uint64(c.Resources.Disk); growDisk {
		if err := b.ctl.GrowDisk(ctx, host, (want+uint64(config.MiB)-1)/uint64(config.MiB)); err != nil {
			return VM{}, fmt.Errorf("size the disk: %w", err)
		}
	}

	rec := &utmRecord{
		ID: c.Name, Created: time.Now().UTC(), ImagePath: spec.ImagePath, Arch: manifest.Arch,
		CPUs: c.Resources.CPUs, MemoryMiB: m.MemoryMiB, Ports: c.Ports, SerialPort: port,
		Exec: c.ExecDefaults(), Mounts: mounts, Provision: c.Provision, State: StateCreated,
	}
	if err := b.save(dir, rec); err != nil {
		return VM{}, err
	}
	ok = true
	return VM{ID: c.Name, Name: c.Name}, nil
}

// utmHostArch is the host architecture in the guest bundle's naming.
func utmHostArch(h utmHost) string {
	if h.Arch() == "arm64" {
		return "arm64"
	}
	return "amd64"
}

func utmForwards(ports []config.Port) []utm.PortForward {
	var out []utm.PortForward
	for _, p := range ports {
		for _, f := range p.Forwards() {
			out = append(out, utm.PortForward{Protocol: f.Protocol, Host: f.Host, Guest: f.Guest})
		}
	}
	return out
}

// utmStatus is the UTM status of the VM, or ErrNotFound when UTM lost it.
func (b *utmBackend) utmStatus(ctx context.Context, id string) (utm.Info, error) {
	info, err := b.ctl.Get(ctx, utm.HostName(id))
	if errors.Is(err, utm.ErrNotFound) {
		return utm.Info{}, fmt.Errorf("%w: %q is not in UTM any more (remove backroom's leftover record with: backroom down %s)", ErrNotFound, id, id)
	}
	return info, err
}

func (b *utmBackend) agentClient(rec *utmRecord) agent.Client {
	return agent.Client{Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
		return b.host.DialAgent(ctx, rec.SerialPort)
	}}
}

// requireAgent is requireRunning plus a ping of the guest agent under
// utmAgentAnswer, so a guest that does not answer ends a command with an error
// naming the port instead of blocking it on a silent serial connection.
func (b *utmBackend) requireAgent(ctx context.Context, id string) (*utmRecord, error) {
	rec, _, err := b.requireRunning(ctx, id)
	if err != nil {
		return nil, err
	}
	pctx, cancel := context.WithTimeout(ctx, utmAgentAnswer)
	defer cancel()
	if err := b.agentClient(rec).Ping(pctx); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("the guest agent of %q does not answer on 127.0.0.1:%d within %s: %w (UTM reports the VM started; the agent must run on the guest's first serial port, and backroom down %s then up starts it again)", id, rec.SerialPort, utmAgentAnswer, err, id)
	}
	return rec, nil
}

// requireRunning loads the VM and checks UTM reports it started.
func (b *utmBackend) requireRunning(ctx context.Context, id string) (*utmRecord, string, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return nil, "", err
	}
	info, err := b.utmStatus(ctx, id)
	if err != nil {
		return nil, "", err
	}
	if info.Status != utm.StatusStarted {
		return nil, "", fmt.Errorf("vm %q is not running", id)
	}
	return rec, dir, nil
}

func (b *utmBackend) waitStatus(ctx context.Context, id, want string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	for {
		info, err := b.utmStatus(ctx, id)
		if err == nil {
			last = info.Status
			if last == want {
				return nil
			}
		} else if ctx.Err() == nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("vm %q did not reach %s in %s (UTM says %q)", id, want, timeout, last)
		case <-time.After(utmPoll):
		}
	}
}

// Start boots the VM and returns once the guest agent answers. It is a no-op
// for a VM that is already running.
func (b *utmBackend) Start(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	info, err := b.utmStatus(ctx, id)
	if err != nil {
		return err
	}
	if info.Status == utm.StatusStarted {
		return nil
	}
	host := utm.HostName(id)
	// The agent port was free when picked; move it if something took it since.
	if !b.host.PortFree(rec.SerialPort) {
		port, err := b.host.FreePort()
		if err != nil {
			return fmt.Errorf("pick a port for the guest agent: %w", err)
		}
		if err := b.ctl.SetSerialPort(ctx, host, port); err != nil {
			return fmt.Errorf("move the guest agent port: %w", err)
		}
		rec.SerialPort = port
		if err := b.save(dir, rec); err != nil {
			return err
		}
	}
	if err := b.ctl.Start(ctx, host); err != nil {
		return fmt.Errorf("start utm vm: %w", err)
	}
	fail := func(err error) error {
		_ = b.Stop(context.WithoutCancel(ctx), id)
		return Booted(err)
	}
	if err := b.waitStatus(ctx, id, utm.StatusStarted, utmStartTimeout); err != nil {
		return fail(err)
	}
	client := b.agentClient(rec)
	manifest, err := image.LoadManifest(rec.ImagePath)
	if err != nil {
		return fail(err)
	}
	if err := client.WaitReady(ctx, bootTimeout()); err != nil {
		return fail(fmt.Errorf("guest did not become ready: %w (the image must run backroom-agent on its first serial port)", err))
	}
	if err := waitStableAgent(ctx, client, bootTimeout()); err != nil {
		return fail(fmt.Errorf("guest answered, then stopped answering: %w (a guest that restarts its agent or reboots after boot is not up yet; port 127.0.0.1:%d)", err, rec.SerialPort))
	}
	if err := b.setup(ctx, rec, dir, client, manifest); err != nil {
		return fail(err)
	}
	rec.State = StateRunning
	return Booted(b.save(dir, rec))
}

// waitStableAgent waits until the agent has answered utmStablePings pings in a
// row, utmStableGap apart. An answer followed by silence starts the count over,
// until timeout.
func waitStableAgent(ctx context.Context, c agent.Client, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ok := 0
	var last error
	for ok < utmStablePings {
		pctx, pcancel := context.WithTimeout(ctx, 5*time.Second)
		err := c.Ping(pctx)
		pcancel()
		if err == nil {
			ok++
		} else {
			ok, last = 0, err
		}
		if ok >= utmStablePings {
			break
		}
		select {
		case <-ctx.Done():
			if last == nil {
				last = ctx.Err()
			}
			return last
		case <-time.After(utmStableGap):
		}
	}
	return nil
}

// setup copies the copy mounts in on the first boot and runs the provision
// steps on the first boot only, like the qemu driver (decision 0014).
func (b *utmBackend) setup(ctx context.Context, rec *utmRecord, dir string, client agent.Client, m *image.Manifest) error {
	if !rec.Copied {
		copied := false
		for _, mt := range rec.Mounts {
			if !mt.isCopy() {
				continue
			}
			copied = true
			if err := copyMount(ctx, client, m.GuestOS(), mt); err != nil {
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
	if err := runProvision(ctx, client, m.GuestOS(), rec.Provision); err != nil {
		return err
	}
	rec.Provisioned = true
	return b.save(dir, rec)
}

// Stop powers the VM off immediately, like pulling the plug.
func (b *utmBackend) Stop(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	info, err := b.utmStatus(ctx, id)
	if err != nil {
		return err
	}
	if info.Status != utm.StatusStopped {
		host := utm.HostName(id)
		if err := b.ctl.Stop(ctx, host, utm.StopForce); err != nil {
			return fmt.Errorf("stop utm vm: %w", err)
		}
		if err := b.waitStatus(ctx, id, utm.StatusStopped, utmStopGrace); err != nil {
			if err := b.ctl.Stop(ctx, host, utm.StopKill); err != nil {
				return fmt.Errorf("kill utm vm: %w", err)
			}
			if err := b.waitStatus(ctx, id, utm.StatusStopped, utmStopGrace); err != nil {
				return err
			}
		}
	}
	if rec.State != StateStopped {
		rec.State = StateStopped
		return b.save(dir, rec)
	}
	return nil
}

// StopGraceful asks the guest OS to power down, waits up to grace, then stops it.
func (b *utmBackend) StopGraceful(ctx context.Context, id string, grace time.Duration) error {
	if _, _, err := b.load(id); err != nil {
		return err
	}
	info, err := b.utmStatus(ctx, id)
	if err != nil {
		return err
	}
	if info.Status == utm.StatusStarted {
		if err := b.ctl.Stop(ctx, utm.HostName(id), utm.StopRequest); err == nil {
			_ = b.waitStatus(ctx, id, utm.StatusStopped, grace)
		}
	}
	return b.Stop(ctx, id)
}

// Delete stops the VM if needed and removes it from UTM and from backroom.
func (b *utmBackend) Delete(ctx context.Context, id string) error {
	if _, _, err := b.load(id); errors.Is(err, ErrNotFound) && b.leftover(ctx, id) {
		return b.clearLeftovers(id)
	} else if err != nil {
		return err
	}
	host := utm.HostName(id)
	if _, err := b.utmStatus(ctx, id); err == nil {
		if err := b.Stop(ctx, id); err != nil {
			return err
		}
		if err := b.ctl.Delete(ctx, host); err != nil {
			return fmt.Errorf("delete utm vm: %w", err)
		}
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	return os.RemoveAll(b.vmDir(id))
}

// Exec runs a command in the guest through the agent and waits for it.
func (b *utmBackend) Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error) {
	rec, err := b.requireAgent(ctx, id)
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

// ExecStream runs a command in the guest through the agent and streams its output.
func (b *utmBackend) ExecStream(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	rec, err := b.requireAgent(ctx, id)
	if err != nil {
		return 0, err
	}
	if req, err = applyExecDefaults(rec.Exec, req); err != nil {
		return 0, err
	}
	return execStreamIO(ctx, b.agentClient(rec), req, stdout, stderr)
}

// Copy copies a file or directory between host and a running guest through the agent.
func (b *utmBackend) Copy(ctx context.Context, id string, req CopyRequest) error {
	rec, err := b.requireAgent(ctx, id)
	if err != nil {
		return err
	}
	if req.ToGuest {
		return b.agentClient(rec).Put(ctx, req.HostPath, req.GuestPath)
	}
	return b.agentClient(rec).Get(ctx, req.GuestPath, req.HostPath)
}

// requireStopped loads the VM and returns ErrRunning unless UTM reports it stopped.
func (b *utmBackend) requireStopped(ctx context.Context, id string) (*utmRecord, string, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return nil, "", err
	}
	info, err := b.utmStatus(ctx, id)
	if err != nil {
		return nil, "", err
	}
	if info.Status != utm.StatusStopped {
		return nil, "", fmt.Errorf("%w: %q", ErrRunning, id)
	}
	return rec, dir, nil
}

// Snapshot records the stopped VM's disk under name with a UTM snapshot.
func (b *utmBackend) Snapshot(ctx context.Context, id, name string) (Snapshot, error) {
	if _, _, err := b.requireStopped(ctx, id); err != nil {
		return Snapshot{}, err
	}
	snaps, err := b.ctl.Snapshots(ctx, utm.HostName(id))
	if err != nil {
		return Snapshot{}, err
	}
	for _, s := range snaps {
		if s.Name == name {
			return Snapshot{}, fmt.Errorf("%w: %q", ErrSnapshotExists, name)
		}
	}
	if err := b.ctl.CreateSnapshot(ctx, utm.HostName(id), name); err != nil {
		return Snapshot{}, err
	}
	snaps, err = b.ctl.Snapshots(ctx, utm.HostName(id))
	if err != nil {
		return Snapshot{}, err
	}
	for _, s := range snaps {
		if s.Name == name {
			return Snapshot{ID: s.Name, Name: s.Name, Created: s.Created}, nil
		}
	}
	return Snapshot{}, fmt.Errorf("utm did not keep snapshot %q", name)
}

// Snapshots lists the VM's snapshots, oldest first.
func (b *utmBackend) Snapshots(ctx context.Context, id string) ([]Snapshot, error) {
	if _, _, err := b.load(id); err != nil {
		return nil, err
	}
	if _, err := b.utmStatus(ctx, id); err != nil {
		return nil, err
	}
	snaps, err := b.ctl.Snapshots(ctx, utm.HostName(id))
	if err != nil {
		return nil, err
	}
	out := make([]Snapshot, 0, len(snaps))
	for _, s := range snaps {
		out = append(out, Snapshot{ID: s.Name, Name: s.Name, Created: s.Created})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out, nil
}

func (b *utmBackend) hasSnapshot(ctx context.Context, id, name string) error {
	snaps, err := b.ctl.Snapshots(ctx, utm.HostName(id))
	if err != nil {
		return err
	}
	for _, s := range snaps {
		if s.Name == name {
			return nil
		}
	}
	return fmt.Errorf("%w: %q", ErrSnapshotNotFound, name)
}

// Restore returns the stopped VM to the named snapshot.
func (b *utmBackend) Restore(ctx context.Context, id, name string) error {
	rec, dir, err := b.requireStopped(ctx, id)
	if err != nil {
		return err
	}
	if err := b.hasSnapshot(ctx, id, name); err != nil {
		return err
	}
	if err := b.ctl.RestoreSnapshot(ctx, utm.HostName(id), name); err != nil {
		return err
	}
	rec.State = StateStopped
	return b.save(dir, rec)
}

// DeleteSnapshot removes a snapshot.
func (b *utmBackend) DeleteSnapshot(ctx context.Context, id, name string) error {
	if _, _, err := b.load(id); err != nil {
		return err
	}
	if _, err := b.utmStatus(ctx, id); err != nil {
		return err
	}
	if err := b.hasSnapshot(ctx, id, name); err != nil {
		return err
	}
	return b.ctl.DeleteSnapshot(ctx, utm.HostName(id), name)
}

// Clone duplicates the stopped VM under a new name and gives the copy its own
// agent port.
func (b *utmBackend) Clone(ctx context.Context, id, name string) (VM, error) {
	rec, _, err := b.requireStopped(ctx, id)
	if err != nil {
		return VM{}, err
	}
	if !utmNamePattern.MatchString(name) {
		return VM{}, fmt.Errorf("invalid vm name %q", name)
	}
	dst := utm.HostName(name)
	if err := b.requireFreeName(ctx, name); err != nil {
		return VM{}, err
	}
	dir := b.vmDir(name)
	if err := b.clearLeftovers(name); err != nil {
		return VM{}, err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return VM{}, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return VM{}, fmt.Errorf("%w: %q (backroom's state directory %s exists)", ErrExists, name, dir)
		}
		return VM{}, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(dir)
		}
	}()
	if err := b.ctl.Duplicate(ctx, utm.HostName(id), dst); err != nil {
		return VM{}, fmt.Errorf("duplicate utm vm: %w", err)
	}
	defer func() {
		if !ok {
			_ = b.ctl.Delete(context.WithoutCancel(ctx), dst)
		}
	}()
	port, err := b.host.FreePort()
	if err != nil {
		return VM{}, fmt.Errorf("pick a port for the guest agent: %w", err)
	}
	if err := b.ctl.SetSerialPort(ctx, dst, port); err != nil {
		return VM{}, fmt.Errorf("give the clone its own agent port: %w", err)
	}
	if err := b.ctl.ClearPortForwards(ctx, dst); err != nil {
		return VM{}, fmt.Errorf("drop the clone's port forwards: %w", err)
	}
	cp := *rec
	cp.Ports = nil
	cp.ID, cp.Created, cp.SerialPort, cp.State = name, time.Now().UTC(), port, StateCreated
	if err := b.save(dir, &cp); err != nil {
		return VM{}, err
	}
	ok = true
	return VM{ID: name, Name: name}, nil
}

// Pause implements Backend: the utm driver does not drive UTM's suspend.
func (b *utmBackend) Pause(context.Context, string) error {
	return fmt.Errorf("pause: %w: the utm driver cannot freeze a guest; use stop, or the qemu or vz backend", ErrNotSupported)
}

// Resume implements Backend: see Pause.
func (b *utmBackend) Resume(context.Context, string) error {
	return fmt.Errorf("resume: %w: the utm driver cannot freeze a guest, so there is nothing to resume", ErrNotSupported)
}

// Status reports the VM's state as UTM sees it.
func (b *utmBackend) Status(ctx context.Context, id string) (Status, error) {
	rec, dir, err := b.load(id)
	if errors.Is(err, ErrNotFound) && b.leftover(ctx, id) {
		return Status{VM: VM{ID: id, Name: id}, State: StateUnknown}, nil
	}
	if err != nil {
		return Status{}, err
	}
	info, err := b.utmStatus(ctx, id)
	if errors.Is(err, ErrNotFound) {
		// UTM lost the VM (deleted in its window, or an interrupted run): the
		// record is still here, so report it, as the router finds a VM by its
		// status and `down` must be able to reach it to remove the record.
		return Status{VM: VM{ID: rec.ID, Name: rec.ID}, State: StateUnknown}, nil
	}
	if err != nil {
		return Status{}, err
	}
	return b.statusOf(dir, rec, info)
}

func (b *utmBackend) statusOf(dir string, rec *utmRecord, info utm.Info) (Status, error) {
	state := StateUnknown
	switch info.Status {
	case utm.StatusStarted, utm.StatusStarting, utm.StatusResuming:
		state = StateRunning
	case utm.StatusStopped:
		state = StateStopped
		if rec.State == StateCreated {
			state = StateCreated
		}
	}
	if state != StateUnknown && state != rec.State {
		rec.State = state
		if err := b.save(dir, rec); err != nil {
			return Status{}, err
		}
	}
	return Status{VM: VM{ID: rec.ID, Name: rec.ID}, State: state}, nil
}

// List returns every VM, sorted by name, with one query to UTM.
func (b *utmBackend) List(ctx context.Context) ([]Status, error) {
	entries, err := os.ReadDir(paths.UTM(b.home))
	if errors.Is(err, os.ErrNotExist) {
		return []Status{}, nil
	}
	if err != nil {
		return nil, err
	}
	infos, err := b.ctl.List(ctx)
	if err != nil {
		return nil, err
	}
	byName := map[string]utm.Info{}
	for _, i := range infos {
		byName[i.Name] = i
	}
	out := []Status{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		rec, dir, err := b.load(e.Name())
		if errors.Is(err, ErrNotFound) {
			// A directory without a record and without a VM in UTM is what an
			// interrupted create leaves: list it so it can be removed.
			if _, ok := byName[utm.HostName(e.Name())]; !ok && utmNamePattern.MatchString(e.Name()) {
				out = append(out, Status{VM: VM{ID: e.Name(), Name: e.Name()}, State: StateUnknown})
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		info, ok := byName[utm.HostName(rec.ID)]
		if !ok {
			out = append(out, Status{VM: VM{ID: rec.ID, Name: rec.ID}, State: StateUnknown})
			continue
		}
		st, err := b.statusOf(dir, rec, info)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].VM.Name < out[j].VM.Name })
	return out, nil
}

// Screenshot has UTM save the guest display as PNG. UTM renders it from the
// emulator's framebuffer, so the host screen is never captured.
func (b *utmBackend) Screenshot(ctx context.Context, id string) ([]byte, error) {
	_, dir, err := b.requireRunning(ctx, id)
	if err != nil {
		return nil, err
	}
	host := utm.HostName(id)
	// UTM is a sandboxed app: it may be unable to write into the state
	// directory, in which case the capture goes to a path inside UTM's own
	// container, which it can always write and the user can read.
	targets := []string{filepath.Join(dir, "screen.png")}
	if d := utmCaptureFallbackDir(); d != "" {
		targets = append(targets, filepath.Join(d, "backroom-"+id+"-screen.png"))
	}
	var errs []error
	for _, png := range targets {
		_ = os.Remove(png)
		err := b.ctl.CaptureScreen(ctx, host, png)
		if err == nil {
			data, rerr := os.ReadFile(png) //nolint:gosec // a path chosen above
			_ = os.Remove(png)
			if rerr == nil {
				return data, nil
			}
			err = fmt.Errorf("UTM reported success but %s is unreadable: %w", png, rerr)
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

// utmDocumentsDir is UTM's library, where it keeps one backroom-<name>.utm
// bundle per VM. UTM is sandboxed, so the library is inside its container.
// Empty when UTM has none. A variable so tests can set it.
var utmDocumentsDir = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Library", "Containers", "com.utmapp.UTM", "Data", "Documents")
}

// requireFreeName returns nil when UTM has no VM backroom-<name>. A listed VM
// is ErrExists, except a ghost: UTM 5 can keep listing a VM whose package was
// deleted outside UTM, and it cannot be reused. For a ghost (UTM's own path of
// its package does not exist) a delete through UTM's scripting is tried; if
// UTM refuses, the error names the ghost and how to clear it.
func (b *utmBackend) requireFreeName(ctx context.Context, name string) error {
	host := utm.HostName(name)
	_, err := b.ctl.Get(ctx, host)
	if errors.Is(err, utm.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	exists := fmt.Errorf("%w: %q (UTM lists a virtual machine named %s)", ErrExists, name, host)
	path, perr := b.ctl.BundlePath(ctx, host)
	if perr != nil || path == "" {
		return exists
	}
	if _, serr := os.Stat(path); serr == nil || !errors.Is(serr, os.ErrNotExist) {
		return exists
	}
	derr := b.ctl.Delete(ctx, host)
	if _, gerr := b.ctl.Get(ctx, host); errors.Is(gerr, utm.ErrNotFound) {
		return nil
	}
	reason := "UTM kept it"
	if derr != nil {
		reason = derr.Error()
	}
	return fmt.Errorf("%w: %q: UTM lists %s but its package %s is gone (a ghost entry); deleting it through UTM failed (%s); quit UTM, then reopen it and delete %s in its window, or choose another name (see docs/backends/utm.md, Clean up by hand)",
		ErrExists, name, host, path, reason, host)
}

// leftover reports whether backroom has a state directory for id that has no
// record while UTM has no VM of that name: what an interrupted create leaves.
func (b *utmBackend) leftover(ctx context.Context, id string) bool {
	if !utmNamePattern.MatchString(id) {
		return false
	}
	if st, err := os.Stat(b.vmDir(id)); err != nil || !st.IsDir() {
		return false
	}
	_, err := b.ctl.Get(ctx, utm.HostName(id))
	return errors.Is(err, utm.ErrNotFound)
}

// clearLeftovers removes what an interrupted create or a VM deleted inside UTM
// left behind for a name UTM does not list: backroom's own directory for it
// (an interrupted run can leave it without a record, which no command could
// remove) and UTM's orphaned bundle backroom-<name>.utm. The caller has
// checked that UTM has no VM of that name.
func (b *utmBackend) clearLeftovers(name string) error {
	if err := os.RemoveAll(b.vmDir(name)); err != nil {
		return fmt.Errorf("remove the leftover state of %q: %w", name, err)
	}
	if d := utmDocumentsDir(); d != "" {
		bundle := filepath.Join(d, utm.HostName(name)+".utm")
		if err := os.RemoveAll(bundle); err != nil {
			return fmt.Errorf("remove UTM's orphaned bundle %s (delete it by hand): %w", bundle, err)
		}
	}
	return nil
}

// utmCaptureFallbackDir is the directory inside UTM's sandbox container where
// a capture can be written when the state directory is out of its reach; empty
// when UTM is not sandboxed (no container). A variable so tests can set it.
var utmCaptureFallbackDir = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	d := filepath.Join(home, "Library", "Containers", "com.utmapp.UTM", "Data", "tmp")
	if st, err := os.Stat(filepath.Dir(d)); err != nil || !st.IsDir() {
		return ""
	}
	_ = os.MkdirAll(d, 0o700)
	return d
}

// utmTypeChunk is how many key presses go to UTM in one script.
const utmTypeChunk = 48

// Input sends keys, text or a click to the guest through UTM's input
// automation, which feeds the emulated keyboard and tablet; the host's focus
// and cursor are never involved. UTM has no pointer move without a click.
func (b *utmBackend) Input(ctx context.Context, id string, ev InputEvent) error {
	if err := validateInput(ev); err != nil {
		return err
	}
	if _, _, err := b.requireRunning(ctx, id); err != nil {
		return err
	}
	host := utm.HostName(id)
	switch ev.Kind {
	case input.KindKey:
		p, err := input.ParseKey(ev.Keys)
		if err != nil {
			return err
		}
		codes, err := utm.ScanCodes(p)
		if err != nil {
			return err
		}
		return b.ctl.ScanCodes(ctx, host, codes)
	case input.KindType:
		presses, err := input.Text(ev.Keys)
		if err != nil {
			return err
		}
		for start := 0; start < len(presses); start += utmTypeChunk {
			var codes []int
			for _, p := range presses[start:min(start+utmTypeChunk, len(presses))] {
				c, err := utm.ScanCodes(p)
				if err != nil {
					return err
				}
				codes = append(codes, c...)
			}
			if err := b.ctl.ScanCodes(ctx, host, codes); err != nil {
				return err
			}
		}
		return nil
	case input.KindClick:
		return b.ctl.Click(ctx, host, ev.X, ev.Y, ev.Button)
	}
	return fmt.Errorf("input move: %w: UTM can only click at a point, not move the pointer", ErrNotSupported)
}
