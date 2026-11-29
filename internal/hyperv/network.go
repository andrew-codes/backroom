package hyperv

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Host folders reach a guest as SMB shares and host ports reach it through
// netsh port proxies. Both need an elevated host (Administrator): creating a
// share, a local user and a firewall rule, and the port proxy, are not
// something the Hyper-V Administrators group may do. Everything created is
// named from the VM, so Unshare and Unforward find it again.

// tag is a short stable id of a VM name, used to name host objects. Windows
// user names stop at 20 characters, so the VM name itself does not fit.
func tag(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:])[:12]
}

// ShareUser is the local Windows user that owns a VM's shares.
func ShareUser(name string) string { return "brm-" + tag(name) }

// ShareName is the SMB share name of the VM's i-th mount.
func ShareName(name string, i int) string { return fmt.Sprintf("brm-%s-%d", tag(name), i) }

func firewallRule(name string) string { return "backroom-smb-" + tag(name) }

var ipv4 = regexp.MustCompile(`^\d{1,3}(\.\d{1,3}){3}$`)

func parseAddr(out []byte) (string, error) {
	s := strings.TrimSpace(string(out))
	if s == "" {
		return "", nil
	}
	if !ipv4.MatchString(s) {
		return "", fmt.Errorf("hyper-v: unexpected address output %q", s)
	}
	return s, nil
}

// GuestAddr is the guest's IPv4 address as the Hyper-V integration services
// report it, or "" while the guest has not reported one yet.
func (p PowerShell) GuestAddr(ctx context.Context, name string) (string, error) {
	out, err := p.Runner.Run(ctx, fmt.Sprintf(`(Get-VMNetworkAdapter -VMName %s).IPAddresses |
  Where-Object { $_ -match '^\d+\.\d+\.\d+\.\d+$' -and $_ -notlike '169.254.*' } | Select-Object -First 1`, quote(HostName(name))))
	if err != nil {
		return "", err
	}
	return parseAddr(out)
}

// HostAddr is the host's IPv4 address on the virtual switch the VM is plugged
// into, which is where the guest reaches the host.
func (p PowerShell) HostAddr(ctx context.Context, name string) (string, error) {
	out, err := p.Runner.Run(ctx, fmt.Sprintf(`$sw = (Get-VMNetworkAdapter -VMName %s | Select-Object -First 1).SwitchName
if (-not $sw) { throw 'the vm is not connected to a virtual switch; set BACKROOM_HYPERV_SWITCH' }
$a = Get-NetIPAddress -InterfaceAlias ('vEthernet (' + $sw + ')') -AddressFamily IPv4 -ErrorAction SilentlyContinue | Select-Object -First 1
if (-not $a) { throw ('the host has no IPv4 address on virtual switch ' + $sw) }
$a.IPAddress`, quote(HostName(name))))
	if err != nil {
		return "", err
	}
	addr, err := parseAddr(out)
	if err == nil && addr == "" {
		err = errors.New("hyper-v: no host address on the VM's switch")
	}
	return addr, err
}

// Share is one host directory offered to a guest.
type Share struct {
	Name     string
	Path     string
	ReadOnly bool
}

// ShareSpec is the set of host directories offered to one VM.
type ShareSpec struct {
	// VM is the backroom name.
	VM string
	// User and Password are the credentials the guest mounts with. The user
	// is created for the VM and gets access to these shares only.
	User, Password string
	// GuestAddr is the only address the firewall lets reach SMB.
	GuestAddr string
	Shares    []Share
}

// Share creates the VM's local user, grants it access to each directory, shares
// each directory over SMB and opens the firewall for the guest. Anything left
// from an earlier run is removed first, so it can run again after a crash.
func (p PowerShell) Share(ctx context.Context, s ShareSpec) error {
	var b strings.Builder
	b.WriteString(unshareScript(s.VM, nil))
	fmt.Fprintf(&b, "$pw = ConvertTo-SecureString %s -AsPlainText -Force\n", quote(s.Password))
	fmt.Fprintf(&b, "New-LocalUser -Name %s -Password $pw -PasswordNeverExpires -UserMayNotChangePassword -AccountNeverExpires -Description 'backroom share' | Out-Null\n", quote(s.User))
	for _, sh := range s.Shares {
		perm, access := "M", "-FullAccess"
		if sh.ReadOnly {
			perm, access = "RX", "-ReadAccess"
		}
		fmt.Fprintf(&b, "$o = & icacls.exe %s /grant %s; if ($LASTEXITCODE -ne 0) { throw ('icacls: ' + ($o -join ' ')) }\n",
			quote(sh.Path), quote(fmt.Sprintf("%s:(OI)(CI)%s", s.User, perm)))
		fmt.Fprintf(&b, "New-SmbShare -Name %s -Path %s %s %s | Out-Null\n", quote(sh.Name), quote(sh.Path), access, quote(s.User))
	}
	fmt.Fprintf(&b, "New-NetFirewallRule -DisplayName %s -Direction Inbound -Protocol TCP -LocalPort 445 -RemoteAddress %s -Action Allow -Profile Any | Out-Null\n",
		quote(firewallRule(s.VM)), quote(s.GuestAddr))
	_, err := p.Runner.Run(ctx, b.String())
	return err
}

// Unshare removes what Share made for the VM: shares, firewall rule and user,
// and the user's access to each of paths. Missing pieces are not an error.
func (p PowerShell) Unshare(ctx context.Context, vm string, paths []string) error {
	_, err := p.Runner.Run(ctx, unshareScript(vm, paths))
	return err
}

func unshareScript(vm string, paths []string) string {
	user := quote(ShareUser(vm))
	var b strings.Builder
	fmt.Fprintf(&b, "Get-SmbShare -Name %s -ErrorAction SilentlyContinue | Remove-SmbShare -Force\n", quote(fmt.Sprintf("brm-%s-*", tag(vm))))
	fmt.Fprintf(&b, "Get-NetFirewallRule -DisplayName %s -ErrorAction SilentlyContinue | Remove-NetFirewallRule\n", quote(firewallRule(vm)))
	for _, path := range paths {
		fmt.Fprintf(&b, "& icacls.exe %s /remove:g %s | Out-Null\n", quote(path), user)
	}
	fmt.Fprintf(&b, "Get-LocalUser -Name %s -ErrorAction SilentlyContinue | Remove-LocalUser\n", user)
	// powershell exits with the last native command's code; a missing grant is fine.
	b.WriteString("$global:LASTEXITCODE = 0\n")
	return b.String()
}

// Forward is one host port sent to one guest port, over TCP.
type Forward struct{ Host, Guest int }

const proxyListen = "127.0.0.1"

// Forward points a loopback port on the host at a port on the guest, for each
// entry, with netsh port proxies. A proxy for the same host port is replaced.
func (p PowerShell) Forward(ctx context.Context, guestAddr string, fwds []Forward) error {
	if len(fwds) == 0 {
		return nil
	}
	if !ipv4.MatchString(guestAddr) {
		return fmt.Errorf("hyper-v: %q is not an IPv4 address", guestAddr)
	}
	var b strings.Builder
	for _, f := range fwds {
		fmt.Fprintf(&b, "$o = & netsh.exe interface portproxy add v4tov4 listenaddress=%s listenport=%d connectaddress=%s connectport=%d; if ($LASTEXITCODE -ne 0) { throw ('netsh portproxy %d: ' + ($o -join ' ')) }\n",
			proxyListen, f.Host, guestAddr, f.Guest, f.Host)
	}
	_, err := p.Runner.Run(ctx, b.String())
	return err
}

// Unforward removes the port proxies Forward made. Missing ones are not an error.
func (p PowerShell) Unforward(ctx context.Context, fwds []Forward) error {
	if len(fwds) == 0 {
		return nil
	}
	var b strings.Builder
	for _, f := range fwds {
		fmt.Fprintf(&b, "& netsh.exe interface portproxy delete v4tov4 listenaddress=%s listenport=%d | Out-Null\n", proxyListen, f.Host)
	}
	b.WriteString("$global:LASTEXITCODE = 0\n")
	_, err := p.Runner.Run(ctx, b.String())
	return err
}
