// Package vmware drives VMware Fusion and Workstation through vmrun. It builds
// the .vmx file and the vmrun command lines and parses what vmrun prints;
// running them is hostcmd's job, so tests use a fake Runner.
package vmware

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/desktop"
	"github.com/andrew-codes/backroom/internal/hostcmd"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/input"
)

// Prefix starts the display name of every VM backroom defines in VMware.
const Prefix = "backroom-"

// HostName is the VMware display name of the backroom VM id.
func HostName(id string) string { return Prefix + id }

// Environment variables that override discovery.
const (
	// EnvBin names the vmrun binary.
	EnvBin = "BACKROOM_VMRUN"
	// EnvProduct is the vmrun -T value: ws (Workstation) or fusion.
	EnvProduct = "BACKROOM_VMWARE_PRODUCT"
)

// InstallPaths are where VMware puts vmrun when it is not on PATH.
func InstallPaths(goos string) []string {
	switch goos {
	case "windows":
		return []string{
			`C:\Program Files (x86)\VMware\VMware Workstation\vmrun.exe`,
			`C:\Program Files\VMware\VMware Workstation\vmrun.exe`,
		}
	case "darwin":
		return []string{"/Applications/VMware Fusion.app/Contents/Library/vmrun"}
	}
	return []string{"/usr/bin/vmrun", "/usr/local/bin/vmrun"}
}

// DefaultProduct is the vmrun -T value for a host OS.
func DefaultProduct(goos string) string {
	if goos == "darwin" {
		return "fusion"
	}
	return "ws"
}

// Vmrun is VMware, driven through vmrun.
type Vmrun struct {
	Runner hostcmd.Runner
	// Bin is the vmrun path; empty means "vmrun" on PATH.
	Bin string
	// Product is the vmrun -T value: ws or fusion.
	Product string
	// VMs is the directory that holds one directory per backroom VM.
	VMs string
}

var _ desktop.Control = (*Vmrun)(nil)

func (v *Vmrun) run(ctx context.Context, args ...string) (string, error) {
	bin := v.Bin
	if bin == "" {
		bin = "vmrun"
	}
	product := v.Product
	if product == "" {
		product = "ws"
	}
	out, err := v.Runner.Run(ctx, bin, append([]string{"-T", product}, args...)...)
	return string(out), err
}

// VMX is the path of a VM's .vmx file.
func VMX(r desktop.Ref) string { return filepath.Join(r.Dir, r.ID+".vmx") }

// Name implements desktop.Control.
func (v *Vmrun) Name() string { return config.BackendVMware }

// HoldAgent implements desktop.Control: with serial0.tryNoRxLoss on, VMware
// stops reading its client while the guest's port is full (decision 0087).
func (v *Vmrun) HoldAgent() bool { return true }

// DiskFile implements desktop.Control.
func (v *Vmrun) DiskFile(*image.Manifest) string { return "disk.vmdk" }

// CheckImage implements desktop.Control.
func (v *Vmrun) CheckImage(m *image.Manifest) error {
	if m.Disk == "" {
		return errors.New("vmware boots a disk; this image has none (a bare kernel and initramfs needs the qemu backend)")
	}
	if m.DiskFormat != "vmdk" {
		return fmt.Errorf("vmware needs an image with a single-file vmdk disk (disk_format \"vmdk\"), not %q; convert with `qemu-img convert -O vmdk -o subformat=monolithicSparse`", m.DiskFormat)
	}
	return nil
}

// MakeDisk implements desktop.Control with a plain copy of the base disk.
func (v *Vmrun) MakeDisk(ctx context.Context, base, dest string, _ *image.Manifest) error {
	return copyFile(ctx, base, dest)
}

func copyFile(ctx context.Context, from, to string) (err error) {
	in, err := os.Open(from) //nolint:gosec // the image's base disk
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // inside the VM's directory
	if err != nil {
		return err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(to)
		}
	}()
	_, err = io.Copy(out, &ctxReader{ctx: ctx, r: in})
	return err
}

type ctxReader struct {
	ctx context.Context //nolint:containedctx // a reader has no other way to see cancellation
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func guestID(arch, guestOS string) string {
	switch {
	case guestOS == image.OSWindows && arch == "arm64":
		return "arm-windows11-64"
	case guestOS == image.OSWindows:
		return "windows11-64"
	case arch == "arm64":
		return "arm-other5xlinux-64"
	}
	return "other5xlinux-64"
}

// BuildVMX returns the .vmx file for s. Every value is quoted, and a value
// that could end the quote or the line is refused.
func BuildVMX(s desktop.Spec) (string, error) {
	var b strings.Builder
	var bad error
	set := func(k, v string) {
		if strings.ContainsAny(v, "\"\r\n") {
			bad = fmt.Errorf("vmx %s: value %q has a quote or a line break", k, v)
		}
		fmt.Fprintf(&b, "%s = \"%s\"\n", k, v)
	}
	set(".encoding", "UTF-8")
	set("config.version", "8")
	set("virtualHW.version", "19")
	set("displayName", HostName(s.ID))
	set("guestOS", guestID(s.Arch, s.GuestOS))
	set("memsize", fmt.Sprint(s.MemoryMiB))
	set("numvcpus", fmt.Sprint(max(s.CPUs, 1)))
	if s.Arch == "arm64" || s.GuestOS == image.OSWindows {
		set("firmware", "efi")
	}
	// Seconds between the hardware clock and UTC at power on; without it VMware
	// starts a new VM on the host's local time. Linux reads that clock as UTC,
	// and Windows as the local time of its own zone, UTC in backroom's images.
	set("rtc.diffFromUTC", "0")
	if s.Arch == "arm64" {
		set("nvme0.present", "TRUE")
		set("nvme0:0.present", "TRUE")
		set("nvme0:0.fileName", s.Disk)
	} else {
		set("sata0.present", "TRUE")
		set("sata0:0.present", "TRUE")
		set("sata0:0.fileName", s.Disk)
	}
	if !s.NoNetwork {
		set("ethernet0.present", "TRUE")
		set("ethernet0.connectionType", "nat")
		set("ethernet0.virtualDev", "e1000e")
	}
	// The agent rides on COM1 as on every other driver. VMware is the server
	// end of the socket (a named pipe on Windows) and creates it on power on.
	// Without tryNoRxLoss it can drop what the guest does not read in time, and a
	// request that lost a byte is no request. With it a client that leaves
	// before the guest reads is not noticed: see HoldAgent.
	set("serial0.present", "TRUE")
	set("serial0.fileType", "pipe")
	set("serial0.fileName", s.Agent)
	set("serial0.pipe.endPoint", "server")
	set("serial0.tryNoRxLoss", "TRUE")
	// Never stop at a question: a headless VM cannot answer one.
	set("uuid.action", "keep")
	set("msg.autoAnswer", "TRUE")
	set("tools.upgrade.policy", "manual")
	if bad != nil {
		return "", bad
	}
	return b.String(), nil
}

// SetKey returns vmx text with key set to value, replacing an existing line.
func SetKey(vmx, key, value string) string {
	var out []string
	done := false
	sc := bufio.NewScanner(strings.NewReader(vmx))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		k, _, ok := strings.Cut(sc.Text(), "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), key) {
			if !done {
				out = append(out, fmt.Sprintf("%s = \"%s\"", key, value))
			}
			done = true
			continue
		}
		out = append(out, sc.Text())
	}
	if !done {
		out = append(out, fmt.Sprintf("%s = \"%s\"", key, value))
	}
	return strings.Join(out, "\n") + "\n"
}

// Define implements desktop.Control: write the .vmx next to the disk.
func (v *Vmrun) Define(_ context.Context, s desktop.Spec) error {
	vmx, err := BuildVMX(s)
	if err != nil {
		return err
	}
	return os.WriteFile(VMX(s.Ref), []byte(vmx), 0o600)
}

// Start implements desktop.Control: no GUI, so no window opens.
func (v *Vmrun) Start(ctx context.Context, r desktop.Ref) error {
	_, err := v.run(ctx, "start", VMX(r), "nogui")
	return err
}

// PowerOff implements desktop.Control.
func (v *Vmrun) PowerOff(ctx context.Context, r desktop.Ref) error {
	st, err := v.running(ctx, r)
	if err != nil || !st {
		return err
	}
	_, err = v.run(ctx, "stop", VMX(r), "hard")
	return err
}

// Shutdown implements desktop.Control; it needs VMware Tools in the guest.
func (v *Vmrun) Shutdown(ctx context.Context, r desktop.Ref) error {
	_, err := v.run(ctx, "stop", VMX(r), "soft")
	return err
}

// Remove implements desktop.Control: power off, then `deleteVM`.
func (v *Vmrun) Remove(ctx context.Context, r desktop.Ref) error {
	if err := v.PowerOff(ctx, r); err != nil {
		return err
	}
	if _, err := os.Stat(VMX(r)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	_, err := v.run(ctx, "deleteVM", VMX(r))
	return err
}

// ParseList returns the .vmx paths in `vmrun list` output.
func ParseList(out string) []string {
	var paths []string
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "Total running VMs") {
			continue
		}
		paths = append(paths, line)
	}
	return paths
}

// samePath compares two paths after resolving links, because vmrun prints the
// real path (/private/var on macOS) where the driver holds the one it made.
func samePath(a, b string) bool {
	if a == b {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA != nil || errB != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ra, rb)
	}
	return ra == rb
}

func (v *Vmrun) running(ctx context.Context, r desktop.Ref) (bool, error) {
	out, err := v.run(ctx, "list")
	if err != nil {
		return false, err
	}
	for _, p := range ParseList(out) {
		if samePath(p, VMX(r)) {
			return true, nil
		}
	}
	return false, nil
}

// States implements desktop.Control: a VM is every <VMs>/<id>/<id>.vmx, and it
// is running when `vmrun list` names that file.
func (v *Vmrun) States(ctx context.Context) (map[string]desktop.State, error) {
	out, err := v.run(ctx, "list")
	if err != nil {
		return nil, err
	}
	live := ParseList(out)
	entries, err := os.ReadDir(v.VMs)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]desktop.State{}, nil
	}
	if err != nil {
		return nil, err
	}
	states := map[string]desktop.State{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		vmx := VMX(desktop.Ref{ID: e.Name(), Dir: filepath.Join(v.VMs, e.Name())})
		if _, err := os.Stat(vmx); err != nil {
			continue
		}
		st := desktop.StateOff
		for _, p := range live {
			if samePath(p, vmx) {
				st = desktop.StateRunning
			}
		}
		states[e.Name()] = st
	}
	return states, nil
}

// Snapshot implements desktop.Control.
func (v *Vmrun) Snapshot(ctx context.Context, r desktop.Ref, name string) error {
	_, err := v.run(ctx, "snapshot", VMX(r), name)
	return err
}

// Restore implements desktop.Control.
func (v *Vmrun) Restore(ctx context.Context, r desktop.Ref, name string) error {
	_, err := v.run(ctx, "revertToSnapshot", VMX(r), name)
	return err
}

// DeleteSnapshot implements desktop.Control.
func (v *Vmrun) DeleteSnapshot(ctx context.Context, r desktop.Ref, name string) error {
	_, err := v.run(ctx, "deleteSnapshot", VMX(r), name)
	return err
}

// Clone implements desktop.Control with a full clone: own disk, no snapshots.
// The clone keeps the source's .vmx settings, so the agent socket is set again.
func (v *Vmrun) Clone(ctx context.Context, src desktop.Ref, dst desktop.Spec) error {
	if _, err := v.run(ctx, "clone", VMX(src), VMX(dst.Ref), "full", "-cloneName="+HostName(dst.ID)); err != nil {
		return err
	}
	data, err := os.ReadFile(VMX(dst.Ref)) //nolint:gosec // the clone vmrun just made
	if err != nil {
		return err
	}
	return os.WriteFile(VMX(dst.Ref), []byte(SetKey(string(data), "serial0.fileName", dst.Agent)), 0o600)
}

// Screenshot implements desktop.Control. vmrun's captureScreen needs VMware
// Tools and a guest user's password, which backroom never holds.
func (v *Vmrun) Screenshot(context.Context, desktop.Ref) ([]byte, error) {
	return nil, fmt.Errorf("vmware: screenshot: vmrun can only capture through VMware Tools with a guest login: %w", desktop.ErrNotSupported)
}

// Keys implements desktop.Control. vmrun has no keyboard command.
func (v *Vmrun) Keys(context.Context, desktop.Ref, []input.Press) error {
	return fmt.Errorf("vmware: input: vmrun has no keyboard command: %w", desktop.ErrNotSupported)
}

// Pointer implements desktop.Control. vmrun has no pointer command.
func (v *Vmrun) Pointer(context.Context, desktop.Ref, int, int, int) error {
	return fmt.Errorf("vmware: input: vmrun has no pointer command: %w", desktop.ErrNotSupported)
}
