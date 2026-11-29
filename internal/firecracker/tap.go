package firecracker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// Runner runs a host command: ip, iptables or sysctl. The tap manager only
// uses this, so tests record the commands instead of changing a real host.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
}

// ExecRunner runs commands on the host. Network changes need CAP_NET_ADMIN, so
// when the caller is not root it runs them with `sudo -n` (never prompting).
type ExecRunner struct {
	// Sudo prefixes every command with `sudo -n`.
	Sudo bool
}

var _ Runner = ExecRunner{}

// Run implements Runner.
func (r ExecRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	if r.Sudo {
		args = append([]string{"-n", name}, args...)
		name = "sudo"
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput() //nolint:gosec // fixed tool names with driver-built arguments
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// Taps creates and removes the tap device and the NAT rules of a guest.
type Taps struct {
	Run Runner
	// UID owns the tap, so Firecracker can attach to it without privileges.
	UID int
	// IPForwardFile is the sysctl file that turns routing on; empty means the
	// Linux default. Tests point it at a temporary file.
	IPForwardFile string
}

// NewTaps returns a manager for the current user. Commands run through sudo
// unless the user is root.
func NewTaps() *Taps {
	return &Taps{Run: ExecRunner{Sudo: os.Geteuid() != 0}, UID: os.Getuid()}
}

const defaultIPForward = "/proc/sys/net/ipv4/ip_forward"

// Up creates the tap with the host address and, when nat is set, lets the
// guest reach out: it turns routing on and adds masquerade and forward rules
// scoped to this guest's tap and subnet. Missing iptables is not fatal (the
// guest still reaches the host, which is all port forwards need); the returned
// warning says what is missing.
func (t *Taps) Up(ctx context.Context, n Net, nat bool) (warning string, err error) {
	// A tap left by a crashed run is replaced, not reused.
	_, _ = t.Run.Run(ctx, "ip", "link", "del", n.Tap)
	steps := [][]string{
		{"ip", "tuntap", "add", "dev", n.Tap, "mode", "tap", "user", strconv.Itoa(t.UID)},
		{"ip", "addr", "add", n.HostIP.String() + "/" + strconv.Itoa(Prefix), "dev", n.Tap},
		{"ip", "link", "set", n.Tap, "up"},
	}
	for _, s := range steps {
		if _, err := t.Run.Run(ctx, s[0], s[1:]...); err != nil {
			_ = t.Down(ctx, n)
			return "", fmt.Errorf("set up tap %s: %w", n.Tap, err)
		}
	}
	if !nat {
		return "", nil
	}
	if err := t.enableForwarding(ctx); err != nil {
		return "the guest cannot reach beyond this host: " + err.Error(), nil
	}
	for _, r := range natRules(n) {
		// Delete a stale copy first so repeated starts never stack rules.
		_, _ = t.Run.Run(ctx, "iptables", append([]string{"-t", r.table, "-D"}, r.spec...)...)
		if _, err := t.Run.Run(ctx, "iptables", append([]string{"-t", r.table, r.op}, r.spec...)...); err != nil {
			return "the guest cannot reach beyond this host: " + err.Error(), nil
		}
	}
	return "", nil
}

// Down removes the NAT rules and the tap. Every step is attempted; the first
// error that is not "already gone" is returned.
func (t *Taps) Down(ctx context.Context, n Net) error {
	for _, r := range natRules(n) {
		_, _ = t.Run.Run(ctx, "iptables", append([]string{"-t", r.table, "-D"}, r.spec...)...)
	}
	if _, err := t.Run.Run(ctx, "ip", "link", "del", n.Tap); err != nil && !strings.Contains(err.Error(), "Cannot find device") {
		return err
	}
	return nil
}

func (t *Taps) enableForwarding(ctx context.Context) error {
	path := t.IPForwardFile
	if path == "" {
		path = defaultIPForward
	}
	if data, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(data)) == "1" { //nolint:gosec // fixed sysctl path
		return nil
	}
	_, err := t.Run.Run(ctx, "sysctl", "-w", "net.ipv4.ip_forward=1")
	return err
}

type rule struct {
	table, op string
	spec      []string
}

// natRules are the iptables rules of one guest: masquerade its subnet on the
// way out, and let its tap forward in both directions.
func natRules(n Net) []rule {
	return []rule{
		{"nat", "-A", []string{"POSTROUTING", "-s", n.Subnet(), "!", "-o", n.Tap, "-j", "MASQUERADE"}},
		{"filter", "-I", []string{"FORWARD", "-i", n.Tap, "-j", "ACCEPT"}},
		{"filter", "-I", []string{"FORWARD", "-o", n.Tap, "-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT"}},
	}
}
