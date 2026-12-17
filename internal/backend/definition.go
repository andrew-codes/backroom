package backend

import (
	"fmt"

	"github.com/andrew-codes/backroom/internal/config"
)

// GuestMacOS is the Guest.OS of a macOS guest; Linux and Windows guests use
// image.OSLinux and image.OSWindows.
const GuestMacOS = guestMacOS

// Fields of a definition that CheckDefinition judges, in report order.
const (
	FieldMounts    = "mounts"
	FieldPorts     = "ports"
	FieldProvision = "provision"
)

// Guest is what a driver is about to boot, as far as the rest of the
// definition is concerned.
type Guest struct {
	// OS is image.OSLinux, image.OSWindows or GuestMacOS.
	OS string
	// AgentReady says the guest image carries the guest agent. Only a macOS
	// base image can lack it; every bundle has one.
	AgentReady bool
}

// DefinitionCheck is the verdict on one field of a definition for one driver
// and guest. Err is nil when the driver accepts the field.
type DefinitionCheck struct {
	Field string
	Err   error
	// Hint says how to fix a refused field; empty when Err is nil.
	Hint string
}

// CheckDefinition says, field by field, what the named driver (config.BackendQEMU,
// BackendVZ or BackendHyperV) refuses in c for the given guest. It is the one
// place those rules live: each driver's Create calls it, and
// `backroom doctor --config` calls it, so a definition that passes doctor
// cannot be refused at create for these fields. A driver name it does not know
// accepts everything.
func CheckDefinition(driver string, g Guest, c config.Config) []DefinitionCheck {
	var mountsErr, portsErr, provisionErr error
	switch driver {
	case config.BackendQEMU:
		mountsErr = checkMounts(g.OS, c.Mounts, qemuShareWhy)
		provisionErr = checkProvision(g.OS, c.Provision)
	case config.BackendHyperV:
		mountsErr = checkMounts(g.OS, c.Mounts, hypervShareWhy)
		portsErr = checkHyperVPorts(c.Ports)
		provisionErr = checkProvision(g.OS, c.Provision)
	case config.BackendVZ:
		mountsErr, provisionErr = checkVZDefinition(c, g.OS, g.AgentReady)
	case config.BackendProxmox, config.BackendLibvirt:
		portsErr = checkRemotePorts(driver, c.Ports)
	}
	return []DefinitionCheck{
		{Field: FieldMounts, Err: mountsErr, Hint: hintIf(mountsErr, mountsHint(driver, g))},
		{Field: FieldPorts, Err: portsErr, Hint: hintIf(portsErr, portsHint(driver))},
		{Field: FieldProvision, Err: provisionErr, Hint: hintIf(provisionErr, provisionHint(driver, g))},
	}
}

// FirstDefinitionError is the first refused field of CheckDefinition, or nil.
// Drivers use it at create.
func FirstDefinitionError(driver string, g Guest, c config.Config) error {
	for _, ch := range CheckDefinition(driver, g, c) {
		if ch.Err != nil {
			return ch.Err
		}
	}
	return nil
}

func hintIf(err error, hint string) string {
	if err == nil {
		return ""
	}
	return hint
}

func mountsHint(driver string, g Guest) string {
	if driver == config.BackendVZ && g.AgentReady {
		return "remove owner from the mount and run chown in a provision step, or set backend: qemu for a Linux guest"
	}
	if driver == config.BackendVZ {
		return "install the guest agent in the macOS image (scripts/vz/guest-install.sh) or use mode: share"
	}
	return "set mode: copy on the mount, or use a Linux guest; see the mounts entry in the detail"
}

func portsHint(driver string) string {
	if driver == config.BackendProxmox || driver == config.BackendLibvirt {
		return "run backroom on a Linux or macOS host, or reach the guest on the lab network and drop the ports"
	}
	return "use protocol: tcp on the port, or set backend: qemu or vz, which forward udp"
}

func provisionHint(driver string, g Guest) string {
	if driver == config.BackendVZ && g.OS == GuestMacOS && !g.AgentReady {
		return "install the guest agent in the macOS image (scripts/vz/guest-install.sh), or remove the provision steps"
	}
	return "use a shell the guest has (sh or bash on Linux and macOS, powershell or cmd on Windows) and drop user on a Windows guest"
}

// checkHyperVPorts rejects ports the Hyper-V driver cannot forward: it forwards
// tcp only.
func checkHyperVPorts(ports []config.Port) error {
	for _, p := range ports {
		if p.Protocol != "" && p.Protocol != "tcp" {
			return fmt.Errorf("port %s: hyperv forwards tcp only, not %s", p.Host, p.Protocol)
		}
	}
	return nil
}

// checkRemotePorts refuses ports where the remote drivers cannot forward them:
// the helper that carries them through the agent channel runs only on Linux and
// macOS hosts (decision 0037).
func checkRemotePorts(driver string, ports []config.Port) error {
	if len(ports) > 0 && !remotePortsAvailable {
		return fmt.Errorf("%w: ports: forwarding to a %s guest needs a Linux or macOS backroom host, because it runs a helper process and a unix socket", ErrNotSupported, driver)
	}
	return nil
}
