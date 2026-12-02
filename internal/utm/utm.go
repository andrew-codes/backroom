// Package utm drives UTM (https://getutm.app) on macOS through its AppleScript
// interface. It is platform-neutral: every script is built here as text and run
// by a Runner, so tests use a fake Runner and nothing else may build
// AppleScript. Every value placed in a script goes through quote.
package utm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// ErrNotFound is returned when UTM has no virtual machine of that name.
var ErrNotFound = errors.New("utm: virtual machine not found")

// HostName is the name backroom gives a VM inside UTM.
func HostName(name string) string { return "backroom-" + name }

// Runner runs one AppleScript and returns what it printed.
type Runner interface {
	Run(ctx context.Context, script string) (string, error)
}

// OSAScript is the real Runner: it feeds the script to osascript on stdin.
type OSAScript struct {
	// Bin is the osascript path; empty means "osascript" on PATH.
	Bin string
}

// Run implements Runner.
func (o OSAScript) Run(ctx context.Context, script string) (string, error) {
	bin := o.Bin
	if bin == "" {
		bin = "osascript"
	}
	cmd := exec.CommandContext(ctx, bin, "-") //nolint:gosec // fixed tool, script on stdin
	cmd.Stdin = strings.NewReader(script)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("utm: %s", msg)
	}
	return out.String(), nil
}

// quote renders s as an AppleScript string literal.
func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	return `"` + r.Replace(s) + `"`
}

// Client is the typed view of UTM's scripting interface.
type Client struct{ R Runner }

// Status values UTM reports for a VM.
const (
	StatusStopped  = "stopped"
	StatusStarting = "starting"
	StatusStarted  = "started"
	StatusPausing  = "pausing"
	StatusPaused   = "paused"
	StatusResuming = "resuming"
	StatusStopping = "stopping"
)

// statusCodes maps the four-letter codes of UTM's status enumeration to the
// names. osascript prints a constant it cannot name as «constant ****StSc».
var statusCodes = map[string]string{
	"StSa": StatusStopped, "StSb": StatusStarting, "StSc": StatusStarted, "StSd": StatusPausing,
	"StSe": StatusPaused, "StSf": StatusResuming, "StSg": StatusStopping,
}

// normalizeStatus turns whatever osascript printed for a status into one of
// the Status values: the plain name, or a raw constant by its code.
func normalizeStatus(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "****"); i >= 0 && len(s) >= i+8 {
		if name, ok := statusCodes[s[i+4:i+8]]; ok {
			return name
		}
	}
	return s
}

// Info is one VM as UTM lists it.
type Info struct {
	ID     string
	Name   string
	Status string
}

// vmRef is the AppleScript specifier for a VM by name.
func vmRef(name string) string { return "virtual machine named " + quote(name) }

func (c Client) run(ctx context.Context, body string) (string, error) {
	return c.R.Run(ctx, "tell application \"UTM\"\n"+body+"\nend tell\n")
}

// List returns every VM UTM knows, in UTM's order.
func (c Client) List(ctx context.Context) ([]Info, error) {
	out, err := c.run(ctx, `set out to ""
repeat with v in virtual machines
	set out to out & (id of v) & tab & (name of v) & tab & ((status of v) as text) & linefeed
end repeat
return out`)
	if err != nil {
		return nil, err
	}
	var infos []Info
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if len(f) != 3 {
			continue
		}
		infos = append(infos, Info{ID: f[0], Name: f[1], Status: normalizeStatus(f[2])})
	}
	return infos, nil
}

// Get returns the VM called name, or ErrNotFound.
func (c Client) Get(ctx context.Context, name string) (Info, error) {
	infos, err := c.List(ctx)
	if err != nil {
		return Info{}, err
	}
	for _, i := range infos {
		if i.Name == name {
			return i, nil
		}
	}
	return Info{}, fmt.Errorf("%w: %q", ErrNotFound, name)
}

// BundlePath is where UTM says the VM's .utm package is, as a POSIX path. UTM
// can keep a listed VM whose package is gone (a ghost); the path is how that
// shows.
func (c Client) BundlePath(ctx context.Context, name string) (string, error) {
	out, err := c.run(ctx, fmt.Sprintf("return POSIX path of (file of %s)", vmRef(name)))
	return strings.TrimSpace(out), err
}

// PortForward is one host-to-guest forward for a VM on emulated networking.
type PortForward struct {
	Protocol string // "tcp" or "udp"
	Host     int
	Guest    int
}

// serialPortsKey is the record key of the "serial ports" property of a qemu
// configuration (code SrPt in UTM.sdef). It is written by code because UTM's
// dictionary also has a class "serial port" (code SeRi): the plural term
// compiles to that class, and UTM then rejects the whole configuration with
// "Can't make ... into type qemu configuration" (error -1700). Every other
// key is unique in the dictionary; testdata/sdef-terms.txt, taken from
// Scripting/UTM.sdef of UTM v5.0.9 (qemu configuration, qemu drive
// configuration, qemu network configuration, qemu port forward, qemu serial
// configuration, qemu display configuration), is what the tests check them
// against.
const serialPortsKey = "«class SrPt»"

// Machine is what Create needs to define a QEMU VM that boots a disk image
// under UEFI.
type Machine struct {
	Name      string
	Arch      string // "x86_64" or "aarch64"
	CPUs      int
	MemoryMiB uint64
	// Disk is the host path of the disk image UTM copies into the VM.
	Disk string
	// Hypervisor turns on hardware acceleration; it needs a guest of the
	// host's architecture.
	Hypervisor bool
	// SerialPort is the localhost TCP port UTM listens on for the guest's
	// first serial port, where the guest agent speaks.
	SerialPort int
	// Display is the emulated display card; empty uses UTM's default.
	Display string
	// Ports are host forwards. Any makes the NIC emulated rather than shared.
	Ports []PortForward
}

// Create defines the VM in UTM and returns its UTM id.
func (c Client) Create(ctx context.Context, m Machine) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "set vm to make new virtual machine with properties {backend:qemu, configuration:{name:%s, architecture:%s, memory:%d, cpu cores:%d, hypervisor:%t, uefi:true, ",
		quote(m.Name), quote(m.Arch), m.MemoryMiB, m.CPUs, m.Hypervisor)
	fmt.Fprintf(&b, "drives:{{removable:false, source:(POSIX file %s)}}, ", quote(m.Disk))
	fmt.Fprintf(&b, "%s:{{interface:tcp, port:%d}}, ", serialPortsKey, m.SerialPort)
	if m.Display != "" {
		fmt.Fprintf(&b, "displays:{{hardware:%s}}, ", quote(m.Display))
	}
	b.WriteString("network interfaces:{" + networkRecord(m.Ports) + "}}}\n")
	b.WriteString("return id of vm")
	out, err := c.run(ctx, b.String())
	return strings.TrimSpace(out), err
}

// networkRecord is the one NIC: shared (NAT) by default, emulated when ports
// are forwarded because only that mode takes forwards.
func networkRecord(ports []PortForward) string {
	if len(ports) == 0 {
		return "{mode:shared}"
	}
	fw := make([]string, 0, len(ports))
	for _, p := range ports {
		proto := "TCP"
		if strings.EqualFold(p.Protocol, "udp") {
			proto = "UDP"
		}
		fw = append(fw, fmt.Sprintf("{protocol:%s, host address:%s, host port:%d, guest port:%d}", proto, quote("127.0.0.1"), p.Host, p.Guest))
	}
	return "{mode:emulated, port forwards:{" + strings.Join(fw, ", ") + "}}"
}

// GrowDisk makes the first drive mebibytes large; UTM only grows a drive, and
// only a qcow2 image stored in the VM. The update is partial on purpose: UTM
// leaves out of the update whatever the record does not name, but removes any
// list element (drive, NIC, serial port) it does not name, so each list below
// names the one element it changes.
func (c Client) GrowDisk(ctx context.Context, name string, mib uint64) error {
	_, err := c.run(ctx, fmt.Sprintf(`set vm to %s
set i to id of item 1 of drives of (configuration of vm)
update configuration of vm with {drives:{{id:i, guest size:%d}}}`, vmRef(name), mib))
	return err
}

// SetSerialPort moves the first serial port to a TCP listener on port. The VM
// must be stopped. UTM numbers list elements from 0.
func (c Client) SetSerialPort(ctx context.Context, name string, port int) error {
	_, err := c.run(ctx, fmt.Sprintf(`set vm to %s
update configuration of vm with {%s:{{index:0, interface:tcp, port:%d}}}`, vmRef(name), serialPortsKey, port))
	return err
}

// ClearPortForwards puts the first network interface back on shared
// networking, which carries no host forwards. The VM must be stopped. The
// record names index 0: without an index UTM adds a new NIC and drops the old.
func (c Client) ClearPortForwards(ctx context.Context, name string) error {
	_, err := c.run(ctx, fmt.Sprintf(`set vm to %s
update configuration of vm with {network interfaces:{{index:0, mode:shared, port forwards:{}}}}`, vmRef(name)))
	return err
}

// Start starts the VM.
func (c Client) Start(ctx context.Context, name string) error {
	_, err := c.run(ctx, "start "+vmRef(name))
	return err
}

// Stop methods.
const (
	StopRequest = "request" // ask the guest OS to power down
	StopForce   = "force"   // stop through the emulator
	StopKill    = "kill"    // terminate the emulator process
)

// Stop stops the VM by method.
func (c Client) Stop(ctx context.Context, name, method string) error {
	switch method {
	case StopRequest, StopForce, StopKill:
	default:
		return fmt.Errorf("utm: unknown stop method %q", method)
	}
	_, err := c.run(ctx, fmt.Sprintf("stop %s by %s", vmRef(name), method))
	return err
}

// Delete removes the VM and all its data; UTM asks for no confirmation.
func (c Client) Delete(ctx context.Context, name string) error {
	_, err := c.run(ctx, "delete "+vmRef(name))
	return err
}

// Duplicate copies a VM, with all its data, under a new name.
func (c Client) Duplicate(ctx context.Context, src, dst string) error {
	_, err := c.run(ctx, fmt.Sprintf("duplicate %s with properties {configuration:{name:%s}}", vmRef(src), quote(dst)))
	return err
}

// Snapshot is one UTM snapshot of a VM.
type Snapshot struct {
	ID      string
	Name    string
	Created time.Time
}

// Snapshots lists the VM's snapshots, newest first as UTM returns them.
func (c Client) Snapshots(ctx context.Context, name string) ([]Snapshot, error) {
	out, err := c.run(ctx, fmt.Sprintf(`set vm to %s
set nowU to do shell script "date +%%s"
set nowD to current date
set out to nowU & linefeed
repeat with s in snapshots of vm
	set out to out & (id of s) & tab & (name of s) & tab & (((creation date of s) - nowD) as integer) & linefeed
end repeat
return out`, vmRef(name)))
	if err != nil {
		return nil, err
	}
	return parseSnapshots(out)
}

func parseSnapshots(out string) ([]Snapshot, error) {
	lines := strings.Split(strings.TrimRight(out, "\r\n"), "\n")
	now, err := strconv.ParseInt(strings.TrimSpace(lines[0]), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("utm: parse snapshot list: bad clock %q", lines[0])
	}
	snaps := []Snapshot{}
	for _, line := range lines[1:] {
		f := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if len(f) != 3 {
			continue
		}
		delta, err := strconv.ParseInt(strings.TrimSpace(f[2]), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("utm: parse snapshot list: bad age %q", f[2])
		}
		snaps = append(snaps, Snapshot{ID: f[0], Name: f[1], Created: time.Unix(now+delta, 0).UTC()})
	}
	return snaps, nil
}

// CreateSnapshot saves the VM's current state under name.
func (c Client) CreateSnapshot(ctx context.Context, vm, name string) error {
	// The specifier is parenthesised: its own "named" would otherwise be read as
	// the command's "named" parameter, and osascript refuses a parameter given
	// twice (error -2750).
	_, err := c.run(ctx, fmt.Sprintf("create snapshot (%s) named %s", vmRef(vm), quote(name)))
	return err
}

// RestoreSnapshot replaces the VM's state with the snapshot.
func (c Client) RestoreSnapshot(ctx context.Context, vm, name string) error {
	_, err := c.run(ctx, fmt.Sprintf("restore (snapshot %s of %s)", quote(name), vmRef(vm)))
	return err
}

// DeleteSnapshot deletes the snapshot; UTM asks for no confirmation.
func (c Client) DeleteSnapshot(ctx context.Context, vm, name string) error {
	_, err := c.run(ctx, fmt.Sprintf("delete snapshot (snapshot %s of %s)", quote(name), vmRef(vm)))
	return err
}

// CaptureScreen saves a PNG of the VM's primary display to path. On the QEMU
// backend the display need not be visible on the host.
func (c Client) CaptureScreen(ctx context.Context, name, path string) error {
	_, err := c.run(ctx, fmt.Sprintf("capture screen %s to (POSIX file %s)", vmRef(name), quote(path)))
	return err
}

// ScanCodes sends raw PC AT set 1 scan codes to the guest.
func (c Client) ScanCodes(ctx context.Context, name string, codes []int) error {
	if len(codes) == 0 {
		return nil
	}
	parts := make([]string, len(codes))
	for i, code := range codes {
		parts[i] = strconv.Itoa(code)
	}
	_, err := c.run(ctx, fmt.Sprintf("input scan code %s codes {%s}", vmRef(name), strings.Join(parts, ", ")))
	return err
}

// Click sends a click at display pixel x, y with the button left, right or middle.
func (c Client) Click(ctx context.Context, name string, x, y int, button string) error {
	switch button {
	case "", "left", "right", "middle":
	default:
		return fmt.Errorf("utm: unknown mouse button %q", button)
	}
	if button == "" {
		button = "left"
	}
	_, err := c.run(ctx, fmt.Sprintf("input mouse click %s at {%d, %d} with mouse button %s", vmRef(name), x, y, button))
	return err
}
