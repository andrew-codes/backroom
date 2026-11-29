// Package vbox drives VirtualBox through VBoxManage. It builds the command
// lines and parses what VBoxManage prints; running them is hostcmd's job, so
// tests use a fake Runner and check the exact arguments.
package vbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/desktop"
	"github.com/andrew-codes/backroom/internal/hostcmd"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/input"
)

// Prefix starts the name of every VM backroom defines in VirtualBox, so the
// driver never touches a VM it did not make.
const Prefix = "backroom-"

// HostName is the VirtualBox name of the backroom VM id.
func HostName(id string) string { return Prefix + id }

// EnvBin names the VBoxManage binary to use instead of searching for one.
const EnvBin = "BACKROOM_VBOXMANAGE"

// InstallPaths are where VirtualBox puts VBoxManage when it is not on PATH.
func InstallPaths(goos string) []string {
	switch goos {
	case "windows":
		return []string{`C:\Program Files\Oracle\VirtualBox\VBoxManage.exe`}
	case "darwin":
		return []string{"/usr/local/bin/VBoxManage", "/Applications/VirtualBox.app/Contents/MacOS/VBoxManage"}
	}
	return []string{"/usr/bin/VBoxManage", "/usr/local/bin/VBoxManage"}
}

// Manage is VirtualBox, driven through VBoxManage.
type Manage struct {
	Runner hostcmd.Runner
	// Bin is the VBoxManage path; empty means "VBoxManage" on PATH.
	Bin string
	// Wait is how long to pause before retrying a command that found the VM
	// locked by a session that is still closing; zero means half a second.
	Wait time.Duration
}

// lockedRetries bounds the retries of a command that found the VM locked.
const lockedRetries = 20

var _ desktop.Control = (*Manage)(nil)

func (m *Manage) run(ctx context.Context, args ...string) (string, error) {
	bin := m.Bin
	if bin == "" {
		bin = "VBoxManage"
	}
	for try := 0; ; try++ {
		out, err := m.Runner.Run(ctx, bin, args...)
		// A VM that was just powered off stays locked for a moment while its
		// session closes; commands that follow wait it out.
		if err == nil || try >= lockedRetries || !strings.Contains(hostcmd.Output(err), "is already locked") {
			return string(out), err
		}
		wait := m.Wait
		if wait == 0 {
			wait = 500 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return string(out), ctx.Err()
		case <-time.After(wait):
		}
	}
}

// Name implements desktop.Control.
func (m *Manage) Name() string { return config.BackendVirtualBox }

// Disk formats VirtualBox opens, by manifest disk_format, and the name VBoxManage
// gives each.
var formats = map[string]string{"vdi": "VDI", "vmdk": "VMDK", "vhd": "VHD"}

// DiskFile implements desktop.Control: the disk keeps the image's format.
func (m *Manage) DiskFile(mf *image.Manifest) string { return "disk." + mf.DiskFormat }

// CheckImage implements desktop.Control.
func (m *Manage) CheckImage(mf *image.Manifest) error {
	if mf.Disk == "" {
		return errors.New("virtualbox boots a disk; this image has none (a bare kernel and initramfs needs the qemu backend)")
	}
	if _, ok := formats[mf.DiskFormat]; !ok {
		return fmt.Errorf("virtualbox needs an image with a vdi, vmdk or vhd disk (disk_format), not %q; convert with `qemu-img convert -O vmdk`", mf.DiskFormat)
	}
	return nil
}

// CheckConfig implements desktop.Control. NAT port forwards work on VirtualBox.
func (m *Manage) CheckConfig(config.Config) error { return nil }

// MakeDisk implements desktop.Control with a full copy, `clonemedium`, which
// registers nothing and leaves the image's base disk untouched.
func (m *Manage) MakeDisk(ctx context.Context, base, dest string, mf *image.Manifest) error {
	_, err := m.run(ctx, "clonemedium", "disk", base, dest, "--format", formats[mf.DiskFormat])
	return err
}

func osType(arch, guestOS string) string {
	switch {
	case guestOS == image.OSWindows && arch == "arm64":
		return "Windows11_arm64"
	case guestOS == image.OSWindows:
		return "Windows11_64"
	case arch == "arm64":
		return "Linux_arm64"
	}
	return "Linux26_64"
}

// forwardRule is a NAT port forward rule on the loopback address only.
func forwardRule(i int, f config.Forward) string {
	proto := f.Protocol
	if proto == "" {
		proto = "tcp"
	}
	return fmt.Sprintf("bk%d,%s,127.0.0.1,%d,,%d", i, proto, f.Host, f.Guest)
}

// Define implements desktop.Control: create and register the VM under the
// VM's own directory, set its hardware, attach the disk and wire the agent's
// serial port.
func (m *Manage) Define(ctx context.Context, s desktop.Spec) error {
	name := HostName(s.ID)
	if _, err := m.run(ctx, "createvm", "--name", name, "--ostype", osType(s.Arch, s.GuestOS),
		"--basefolder", filepath.Join(s.Dir, "vbox"), "--register"); err != nil {
		return err
	}
	if err := m.configure(ctx, name, s); err != nil {
		// Do not leave a half-made VM registered.
		_, _ = m.run(context.WithoutCancel(ctx), "unregistervm", name, "--delete")
		return err
	}
	return nil
}

func (m *Manage) configure(ctx context.Context, name string, s desktop.Spec) error {
	mod := []string{"modifyvm", name, "--memory", strconv.FormatUint(s.MemoryMiB, 10), "--cpus", strconv.Itoa(max(s.CPUs, 1))}
	if s.Arch == "arm64" || s.GuestOS == image.OSWindows {
		mod = append(mod, "--firmware", "efi")
	}
	if s.GuestOS == image.OSWindows {
		mod = append(mod, "--tpm-type", "2.0")
	}
	// The agent rides on COM1, as on every other driver. VirtualBox creates the
	// socket (or pipe) in server mode when the VM starts.
	mod = append(mod, "--uart1", "0x3F8", "4", "--uartmode1", "server", s.Agent)
	if s.NoNetwork {
		mod = append(mod, "--nic1", "none")
	} else {
		mod = append(mod, "--nic1", "nat")
		for i, f := range s.Forwards {
			mod = append(mod, "--natpf1", forwardRule(i, f))
		}
	}
	steps := [][]string{
		mod,
		{"storagectl", name, "--name", "SATA", "--add", "sata", "--controller", "IntelAhci", "--portcount", "1", "--bootable", "on"},
		{"storageattach", name, "--storagectl", "SATA", "--port", "0", "--device", "0", "--type", "hdd", "--medium", s.Disk},
	}
	for _, a := range steps {
		if _, err := m.run(ctx, a...); err != nil {
			return err
		}
	}
	return nil
}

// Start implements desktop.Control: a headless VM, which opens no window.
func (m *Manage) Start(ctx context.Context, r desktop.Ref) error {
	_, err := m.run(ctx, "startvm", HostName(r.ID), "--type", "headless")
	return err
}

// PowerOff implements desktop.Control.
func (m *Manage) PowerOff(ctx context.Context, r desktop.Ref) error {
	_, err := m.run(ctx, "controlvm", HostName(r.ID), "poweroff")
	if err != nil && strings.Contains(hostcmd.Output(err), "is not currently running") {
		return nil
	}
	return err
}

// Shutdown implements desktop.Control with the ACPI power button.
func (m *Manage) Shutdown(ctx context.Context, r desktop.Ref) error {
	_, err := m.run(ctx, "controlvm", HostName(r.ID), "acpipowerbutton")
	return err
}

// Remove implements desktop.Control. It deletes the VM's files too.
func (m *Manage) Remove(ctx context.Context, r desktop.Ref) error {
	_, err := m.run(ctx, "unregistervm", HostName(r.ID), "--delete")
	if err != nil && strings.Contains(hostcmd.Output(err), "Could not find a registered machine") {
		return nil
	}
	return err
}

// States implements desktop.Control from `list vms` and `list runningvms`,
// then `showvminfo` for each backroom VM that is registered but not running,
// so a paused or saved VM is not mistaken for an off one.
func (m *Manage) States(ctx context.Context) (map[string]desktop.State, error) {
	all, err := m.run(ctx, "list", "vms")
	if err != nil {
		return nil, err
	}
	running, err := m.run(ctx, "list", "runningvms")
	if err != nil {
		return nil, err
	}
	on := map[string]bool{}
	for _, n := range ParseList(running) {
		on[n] = true
	}
	out := map[string]desktop.State{}
	for _, n := range ParseList(all) {
		id, ok := strings.CutPrefix(n, Prefix)
		if !ok {
			continue
		}
		if on[n] {
			out[id] = desktop.StateRunning
			continue
		}
		st, err := m.state(ctx, n)
		if err != nil {
			return nil, err
		}
		out[id] = st
	}
	return out, nil
}

func (m *Manage) state(ctx context.Context, name string) (desktop.State, error) {
	info, err := m.run(ctx, "showvminfo", name, "--machinereadable")
	if err != nil {
		return "", err
	}
	switch StateOf(info) {
	case "poweroff", "aborted", "aborted-saved":
		return desktop.StateOff, nil
	}
	return desktop.StateOther, nil
}

// ParseList returns the VM names in `VBoxManage list vms` output, whose lines
// look like `"name" {uuid}`.
func ParseList(out string) []string {
	var names []string
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, `"`) {
			continue
		}
		end := strings.LastIndex(line, `" {`)
		if end < 1 {
			continue
		}
		names = append(names, strings.ReplaceAll(line[1:end], `\"`, `"`))
	}
	return names
}

// kv parses `--machinereadable` output: key=value lines, values optionally quoted.
func kv(out string) [][2]string {
	var pairs [][2]string
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !ok {
			continue
		}
		pairs = append(pairs, [2]string{strings.Trim(k, `"`), strings.Trim(v, `"`)})
	}
	return pairs
}

// StateOf is the VMState value of `showvminfo --machinereadable` output.
func StateOf(out string) string {
	for _, p := range kv(out) {
		if p[0] == "VMState" {
			return p[1]
		}
	}
	return ""
}

// Snapshot implements desktop.Control.
func (m *Manage) Snapshot(ctx context.Context, r desktop.Ref, name string) error {
	_, err := m.run(ctx, "snapshot", HostName(r.ID), "take", name)
	return err
}

// Restore implements desktop.Control.
func (m *Manage) Restore(ctx context.Context, r desktop.Ref, name string) error {
	_, err := m.run(ctx, "snapshot", HostName(r.ID), "restore", name)
	return err
}

// DeleteSnapshot implements desktop.Control. VirtualBox merges the snapshot's
// disk into its neighbour, so nothing a branch or another snapshot holds
// changes.
func (m *Manage) DeleteSnapshot(ctx context.Context, r desktop.Ref, name string) error {
	_, err := m.run(ctx, "snapshot", HostName(r.ID), "delete", name)
	return err
}

// Clone implements desktop.Control with a full clone of the current state:
// own disk, no snapshots. A clone gets the source's settings, so the agent
// socket and the port forwards are set again for the new VM.
func (m *Manage) Clone(ctx context.Context, src desktop.Ref, dst desktop.Spec) error {
	srcName, dstName := HostName(src.ID), HostName(dst.ID)
	if _, err := m.run(ctx, "clonevm", srcName, "--name", dstName, "--basefolder", filepath.Join(dst.Dir, "vbox"), "--register"); err != nil {
		return err
	}
	if _, err := m.run(ctx, "modifyvm", dstName, "--uartmode1", "server", dst.Agent); err != nil {
		_, _ = m.run(context.WithoutCancel(ctx), "unregistervm", dstName, "--delete")
		return err
	}
	for i := range dst.Inherited {
		if _, err := m.run(ctx, "modifyvm", dstName, "--natpf1", "delete", fmt.Sprintf("bk%d", i)); err != nil {
			_, _ = m.run(context.WithoutCancel(ctx), "unregistervm", dstName, "--delete")
			return err
		}
	}
	return nil
}

// Screenshot implements desktop.Control with `controlvm screenshotpng`, which
// reads the guest framebuffer and opens no window.
func (m *Manage) Screenshot(ctx context.Context, r desktop.Ref) ([]byte, error) {
	f, err := os.CreateTemp(r.Dir, "shot-*.png")
	if err != nil {
		return nil, err
	}
	path := f.Name()
	_ = f.Close()
	defer func() { _ = os.Remove(path) }()
	if _, err := m.run(ctx, "controlvm", HostName(r.ID), "screenshotpng", path); err != nil {
		return nil, err
	}
	return os.ReadFile(path) //nolint:gosec // a temp file this call made
}

// Keys implements desktop.Control with `controlvm keyboardputscancode`, which
// feeds VirtualBox's virtual keyboard, never the host's.
func (m *Manage) Keys(ctx context.Context, r desktop.Ref, presses []input.Press) error {
	codes, err := ScanCodes(presses)
	if err != nil {
		return err
	}
	if len(codes) == 0 {
		return nil
	}
	// A long text is sent in chunks so one command line stays short.
	const chunk = 64
	for len(codes) > 0 {
		n := min(chunk, len(codes))
		// Never split a down/up pair across commands: end a chunk after a key up.
		for n < len(codes) && codes[n-1]&0x80 == 0 {
			n++
		}
		args := append([]string{"controlvm", HostName(r.ID), "keyboardputscancode"}, hexBytes(codes[:n])...)
		if _, err := m.run(ctx, args...); err != nil {
			return err
		}
		codes = codes[n:]
	}
	return nil
}

// Pointer implements desktop.Control. VBoxManage has no command that moves the
// guest pointer, and the alternatives (the GUI, VRDE) would use the host's.
func (m *Manage) Pointer(context.Context, desktop.Ref, int, int, int) error {
	return fmt.Errorf("virtualbox: pointer input: VBoxManage cannot move the guest pointer without the host's: %w", desktop.ErrNotSupported)
}

// ParseSnapshots returns the snapshot names in `snapshot list --machinereadable`
// output, in the order VirtualBox prints them (oldest first).
func ParseSnapshots(out string) []string {
	var names []string
	for _, p := range kv(out) {
		if p[0] == "SnapshotName" || strings.HasPrefix(p[0], "SnapshotName-") {
			names = append(names, p[1])
		}
	}
	return names
}

// HostSnapshots lists a VM's snapshot names; a VM with none is an empty list.
func (m *Manage) HostSnapshots(ctx context.Context, r desktop.Ref) ([]string, error) {
	out, err := m.run(ctx, "snapshot", HostName(r.ID), "list", "--machinereadable")
	if err != nil {
		if strings.Contains(hostcmd.Output(err), "does not have any snapshots") {
			return nil, nil
		}
		return nil, err
	}
	return ParseSnapshots(out), nil
}

// Version is the VBoxManage version string, such as 7.1.4r165100.
func (m *Manage) Version(ctx context.Context) (string, error) {
	out, err := m.run(ctx, "--version")
	return strings.TrimSpace(out), err
}
