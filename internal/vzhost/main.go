package vzhost

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/andrew-codes/backroom/internal/portfwd"
	"github.com/andrew-codes/backroom/internal/savedstate"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// RestoreInfo describes a macOS restore image (IPSW).
type RestoreInfo struct {
	HWModel []byte // VZMacHardwareModel data representation
	MinCPUs uint64
	MinMem  uint64
	Build   string
	Version string
	URL     string
	CanBoot bool // false if this host cannot run the image
}

// Framework is the Apple Virtualization side, implemented with cgo in
// cmd/backroom-vzhost. It holds no logic worth testing beyond calling the
// framework; everything around it lives in this package.
type Framework interface {
	// LatestRestoreURL returns Apple's newest restore image for this Mac.
	LatestRestoreURL() (string, error)
	// NewMachineID returns a fresh machine identifier (data representation).
	NewMachineID() ([]byte, error)
	// LoadRestore reads the restore image at path.
	LoadRestore(path string) (RestoreInfo, error)
	// CreateAux creates the auxiliary storage file for a hardware model.
	CreateAux(path string, hwModel []byte) error
	// Install installs the restore image onto the machine in dir (disk, aux,
	// hwmodel and machine-id already written), reporting progress in [0,1].
	Install(ipsw, dir string, spec vzstore.Spec, progress func(float64)) error
	// Boot builds and starts the machine in dir. With from set it does not
	// start the guest but restores the saved state in that file and then
	// continues it, calling commit after the restore succeeded and before the
	// guest runs again: from then on the guest changes its disk, so the caller
	// must have invalidated the saved state by then. A failed restore leaves
	// the files alone and the guest never ran.
	Boot(dir string, spec vzstore.Spec, from string, commit func() error) (Machine, error)
	// Loop runs the platform event loop on the main thread, with a window if
	// gui is set. It normally never returns; the process exits when the guest stops.
	Loop(m Machine, spec vzstore.Spec, gui bool) error
	// HostVersion returns the macOS version this Mac runs, such as "27.3".
	HostVersion() (string, error)
	// BootProvisioned starts the freshly restored machine in dir and has macOS
	// create account, sign it in automatically and turn on Remote Login.
	BootProvisioned(dir string, spec vzstore.Spec, account Account) (Machine, error)
}

// Env is the process environment, injectable for tests.
type Env struct {
	Stdout, Stderr io.Writer
	Exit           func(int)
	Signals        <-chan os.Signal
	Grace, Poll    time.Duration
	ProgressEvery  time.Duration
	// LeaseFile is the DHCP lease file port forwards find the guest in; empty
	// means DefaultLeaseFile.
	LeaseFile string
	// LockWait bounds the wait for the auxiliary storage before a start; zero
	// means imageLockWait or vmLockWait.
	LockWait time.Duration
	Getenv   func(string) string
	// HostUser and HostFullName name the account running the process, which a
	// provisioned guest must not copy.
	HostUser, HostFullName string
}

func (e Env) leaseFile() string {
	if e.LeaseFile == "" {
		return DefaultLeaseFile
	}
	return e.LeaseFile
}

// DefaultEnv returns the real process environment.
func DefaultEnv() Env {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
	env := Env{Stdout: os.Stdout, Stderr: os.Stderr, Exit: os.Exit, Signals: ch,
		Grace: 60 * time.Second, Poll: 500 * time.Millisecond, ProgressEvery: 5 * time.Second,
		Getenv: os.Getenv}
	if u, err := user.Current(); err == nil {
		env.HostUser, env.HostFullName = u.Username, u.Name
	}
	return env
}

// Main runs one backroom-vzhost invocation and returns its exit code.
func Main(fw Framework, env Env, args []string) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(env.Stderr, "usage: backroom-vzhost latest|newid|install|setup-way|provision|prepare|run [flags]")
		return 2
	}
	var err error
	switch args[0] {
	case "latest":
		var u string
		if u, err = fw.LatestRestoreURL(); err == nil {
			_, _ = fmt.Fprintln(env.Stdout, u)
		}
	case "newid":
		err = cmdNewID(fw, args[1:])
	case "install":
		err = cmdInstall(fw, env, args[1:])
	case "setup-way":
		err = cmdSetupWay(fw, env, args[1:])
	case "provision":
		err = cmdProvision(fw, env, args[1:])
	case "prepare":
		err = cmdPrepare(fw, env, args[1:])
	case "run":
		err = cmdRun(fw, env, args[1:])
	default:
		err = fmt.Errorf("unknown command %q", args[0])
	}
	if err != nil {
		_, _ = fmt.Fprintf(env.Stderr, "backroom-vzhost: %v\n", err)
		return 1
	}
	return 0
}

func newFlags(name string, env Env) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	return fs
}

func cmdNewID(fw Framework, args []string) error {
	fs := newFlags("newid", Env{Stderr: io.Discard})
	out := fs.String("out", "", "file to write")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("newid: --out is required")
	}
	id, err := fw.NewMachineID()
	if err != nil {
		return err
	}
	return os.WriteFile(*out, id, 0o600)
}

func cmdInstall(fw Framework, env Env, args []string) error {
	fs := newFlags("install", Env{Stderr: io.Discard})
	ipsw := fs.String("ipsw", "", "restore image (.ipsw) to install")
	out := fs.String("out", "", "image directory to create")
	cpus := fs.Uint("cpus", 4, "cpus used during install")
	memGiB := fs.Uint64("memory-gib", 8, "memory in GiB used during install")
	diskGiB := fs.Int64("disk-gib", 64, "disk size in GiB")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *ipsw == "" || *out == "" {
		return errors.New("install: --ipsw and --out are required")
	}
	if *diskGiB < 1 {
		return errors.New("install: --disk-gib must be positive")
	}
	if err := os.MkdirAll(*out, 0o700); err != nil {
		return err
	}
	info, err := fw.LoadRestore(*ipsw)
	if err != nil {
		return fmt.Errorf("load restore image: %w", err)
	}
	if !info.CanBoot {
		return fmt.Errorf("restore image %s is not supported on this host", info.Build)
	}
	if uint64(*cpus) < info.MinCPUs {
		*cpus = uint(info.MinCPUs)
	}
	mem := max(*memGiB<<30, info.MinMem)

	id, err := fw.NewMachineID()
	if err != nil {
		return err
	}
	files := []struct {
		name string
		data []byte
	}{{vzstore.HWModelFile, info.HWModel}, {vzstore.MachineIDFile, id}}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(*out, f.name), f.data, 0o600); err != nil {
			return err
		}
	}
	if err := fw.CreateAux(filepath.Join(*out, vzstore.AuxFile), info.HWModel); err != nil {
		return fmt.Errorf("create auxiliary storage: %w", err)
	}
	if err := createSparse(filepath.Join(*out, vzstore.DiskFile), *diskGiB<<30); err != nil {
		return fmt.Errorf("create disk: %w", err)
	}
	sp := vzstore.Spec{ID: "install", Name: "install", CPUs: *cpus, Memory: mem, Width: 1920, Height: 1080, PPI: 144}
	last := time.Now()
	progress := func(f float64) {
		if time.Since(last) >= env.ProgressEvery {
			last = time.Now()
			_, _ = fmt.Fprintf(env.Stderr, "install: %.1f%%\n", f*100)
		}
	}
	if err := fw.Install(*ipsw, *out, sp, progress); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	_, _ = fmt.Fprintf(env.Stderr, "install: done (macOS %s, build %s)\n", info.Version, info.Build)
	return vzstore.WriteJSON(filepath.Join(*out, vzstore.ImageFile), vzstore.Image{
		Build: info.Build, OSVersion: info.Version, IPSWURL: info.URL, DiskBytes: uint64(*diskGiB) << 30, MinCPUs: info.MinCPUs, MinMemory: info.MinMem, //nolint:gosec // validated positive above
	})
}

// createSparse creates a raw, sparse disk image of size bytes.
func createSparse(path string, size int64) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // path under the image dir
	if err != nil {
		return err
	}
	if err := f.Truncate(size); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// cmdPrepare boots a base image once with a visible window so a person can
// finish Setup Assistant and install the guest agent. --share is mounted
// read-only in the guest under /Volumes/My Shared Files/<basename>.
// This is the by-hand way; see provision.go for the other.
func cmdPrepare(fw Framework, env Env, args []string) error {
	fs := newFlags("prepare", Env{Stderr: io.Discard})
	image := fs.String("image", "", "base image directory")
	share := fs.String("share", "", "host directory to share into the guest")
	cpus := fs.Uint("cpus", 4, "cpus")
	memGiB := fs.Uint64("memory-gib", 8, "memory in GiB")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *image == "" || *share == "" {
		return errors.New("prepare: --image and --share are required")
	}
	abs, err := filepath.Abs(*share)
	if err != nil {
		return err
	}
	sp := vzstore.Spec{
		ID: "prepare", Name: "prepare", CPUs: *cpus, Memory: *memGiB << 30,
		Width: 1920, Height: 1080, PPI: 144,
		Mounts: []vzstore.Mount{{Source: abs, ReadOnly: true}},
	}
	specPath := filepath.Join(*image, vzstore.SpecFile)
	if err := vzstore.WriteJSON(specPath, sp); err != nil {
		return err
	}
	defer func() { _ = os.Remove(specPath) }()
	return run(fw, env, guest{
		dir: *image, gui: true, remove: []string{specPath},
		firstStart: true,
	})
}

func cmdRun(fw Framework, env Env, args []string) error {
	fs := newFlags("run", Env{Stderr: io.Discard})
	dir := fs.String("dir", "", "VM directory")
	gui := fs.Bool("gui", false, "show a window (one-time image setup only)")
	restore := fs.String("restore", "", "continue from this saved state file instead of booting")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("run: --dir is required")
	}
	return run(fw, env, guest{dir: *dir, gui: *gui, restore: *restore})
}

// LinuxGrace caps how long a Linux guest gets to shut down cleanly. It acts on
// the stop request only if its init handles the power button, and the images
// backroom builds do not. VMs are ephemeral, so after this the guest is powered
// off, like the other drivers.
const LinuxGrace = 5 * time.Second

// graceFor is the clean-shutdown time allowed for the guest described by sp.
func graceFor(sp vzstore.Spec, grace time.Duration) time.Duration {
	if sp.Linux() {
		return min(grace, LinuxGrace)
	}
	return grace
}

// shutdownCommand is what the agent of the guest described by sp runs to shut
// it down, or nil for a guest that is asked through the framework only. The
// agent runs as root in a macOS guest. halt and "shutdown -h now" have launchd
// do the same shutdown, but shutdown leaves no time between the entry it logs
// and launchd ending syslogd, which stores that entry: a guest then often lists
// a clean stop as a crash. halt flushes the disks in between.
func shutdownCommand(sp vzstore.Spec) []string {
	if sp.Linux() {
		return nil
	}
	return []string{"/sbin/halt"}
}

// guest is one machine for run to host.
type guest struct {
	dir     string
	gui     bool
	restore string   // saved state file to continue from
	remove  []string // files to delete when the guest stops
	// boot replaces Framework.Boot when set.
	boot func(dir string, sp vzstore.Spec) (Machine, error)
	// firstStart marks dir as a base image, whose first start can happen once.
	firstStart bool
	// started is called once the guest has started.
	started func(Machine)
}

// run boots the VM of g and serves its control socket until the guest stops.
func run(fw Framework, env Env, g guest) error {
	dir, gui, restore := g.dir, g.gui, g.restore
	var sp vzstore.Spec
	if err := vzstore.ReadJSON(filepath.Join(dir, vzstore.SpecFile), &sp); err != nil {
		return err
	}
	sockPath := filepath.Join(dir, vzstore.SockFile)
	_ = os.Remove(sockPath)
	l, err := net.Listen("unix", sockPath)
	if err != nil {
		return err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = l.Close()
		return err
	}
	agentPath := filepath.Join(dir, vzstore.AgentSockFile)
	_ = os.Remove(agentPath)
	al, err := net.Listen("unix", agentPath)
	if err != nil {
		_ = l.Close()
		return err
	}
	fwd, err := startForwards(sp, env)
	if err != nil {
		_ = l.Close()
		_ = al.Close()
		return err
	}
	pidPath := filepath.Join(dir, vzstore.PIDFile)
	cleanup := func() {
		if fwd != nil {
			fwd.Close()
		}
		_ = l.Close()
		_ = al.Close()
		_ = os.Remove(sockPath)
		_ = os.Remove(agentPath)
		_ = os.Remove(pidPath)
		for _, p := range g.remove {
			_ = os.Remove(p)
		}
	}
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		cleanup()
		return err
	}
	var commit func() error
	if restore != "" {
		commit = func() error { return invalidateSaved(dir) }
	}
	boot := g.boot
	if boot == nil {
		boot = func(dir string, sp vzstore.Spec) (Machine, error) { return fw.Boot(dir, sp, restore, commit) }
	}
	lockWait := vmLockWait
	if g.firstStart {
		boot, lockWait = recordingStart(boot), imageLockWait
	}
	// Waiting comes before the start is recorded: a crash while waiting must
	// leave the image never started.
	boot = afterAuxiliaryStorage(env, lockWait, boot)
	m, err := boot(dir, sp)
	if err != nil {
		cleanup()
		return fmt.Errorf("start: %w", err)
	}
	if g.started != nil {
		g.started(m)
	}
	if restore != "" {
		// The guest runs again; the state it came from is spent.
		_ = os.RemoveAll(vzstore.SavedPath(dir))
	}
	h := &Host{M: m, Grace: graceFor(sp, env.Grace), Poll: env.Poll, Shutdown: shutdownCommand(sp), FrameWait: frameWait}
	go h.Serve(l)
	go h.ServeAgent(al)
	go func() { <-m.Stopped(); h.Finish() }()
	go func() {
		select {
		case <-env.Signals:
			h.Stop()
		case <-h.Done():
		}
	}()
	go func() {
		<-h.Done()
		cleanup()
		env.Exit(0)
	}()
	return fw.Loop(m, sp, gui)
}

// invalidateSaved removes the manifest of the saved state in dir, which is what
// makes the state unusable, before the restored guest writes to its disk.
func invalidateSaved(dir string) error {
	err := os.Remove(filepath.Join(vzstore.SavedPath(dir), savedstate.ManifestFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// startForwards binds the spec's port forwards on 127.0.0.1, before the guest
// boots, so a port that is taken fails the start at once. Connections find the
// guest's NAT address through the DHCP leases, by the MAC address fixed at create.
func startForwards(sp vzstore.Spec, env Env) (*portfwd.Forwarder, error) {
	if len(sp.Ports) == 0 {
		return nil, nil
	}
	if sp.MAC == "" {
		return nil, errors.New("port forwards need the guest's MAC address, which this VM was created without; delete it and run `backroom up` again")
	}
	fs := make([]portfwd.Forward, len(sp.Ports))
	for i, p := range sp.Ports {
		fs[i] = portfwd.Forward{Host: p.Host, Guest: p.Guest, Protocol: p.Protocol}
	}
	return portfwd.Start(fs, LeaseResolver(env.leaseFile(), sp.MAC))
}
