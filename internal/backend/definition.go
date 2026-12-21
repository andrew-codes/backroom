package backend

import (
	"errors"
	"fmt"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// GuestMacOS is the Guest.OS of a macOS guest; Linux and Windows guests use
// image.OSLinux and image.OSWindows.
const GuestMacOS = guestMacOS

// Fields of a definition that CheckDefinition judges, in report order.
const (
	FieldResources = "resources"
	// FieldNetwork is not named "network": doctor already reported this verdict
	// as network-mode, and check names are part of its JSON output.
	FieldNetwork   = "network-mode"
	FieldDisplay   = "display"
	FieldMounts    = "mounts"
	FieldPorts     = "ports"
	FieldProvision = "provision"
)

// Guest is what a driver is about to boot, as far as the rest of the
// definition is concerned.
type Guest struct {
	// OS is image.OSLinux, image.OSWindows or GuestMacOS.
	OS string
	// Arch is amd64 or arm64; empty for a container, whose tool picks it.
	Arch string
	// AgentReady says the guest image carries the guest agent. Only a macOS
	// base image can lack it; every bundle has one.
	AgentReady bool
	// DiskFormat is the base disk's format as the image manifest names it.
	DiskFormat string
	// DiskBytes is the size the guest sees of the base disk, or 0 when the
	// caller does not know it, which skips the rules that need it.
	DiskBytes uint64
	// MinCPUs and MinMemory (bytes) are what a macOS base image asks for; 0
	// when it asks for nothing.
	MinCPUs, MinMemory uint64
}

// BundleGuest is the guest of an image bundle. DiskBytes stays 0: the manifest
// does not record it, DiskVirtualSize reads it from the disk.
func BundleGuest(m *image.Manifest) Guest {
	return Guest{OS: m.GuestOS(), Arch: m.Arch, AgentReady: true, DiskFormat: m.DiskFormat}
}

// MacOSGuest is the guest of a macOS base image in the vz store.
func MacOSGuest(img vzstore.Image) Guest {
	return Guest{OS: GuestMacOS, Arch: "arm64", AgentReady: img.AgentReady, MinCPUs: img.MinCPUs, MinMemory: img.MinMemory}
}

// ContainerGuest is the guest of the container driver, which runs Linux only
// and has no image bundle to read.
func ContainerGuest() Guest { return Guest{OS: image.OSLinux, AgentReady: true} }

// DefinitionCheck is the verdict on one field of a definition for one driver
// and guest. Err is nil when the driver accepts the field.
type DefinitionCheck struct {
	Field string
	Err   error
	// Hint says how to fix a refused field; empty when Err is nil.
	Hint string
}

// CheckDefinition says, field by field, what the named driver (one of
// config.Backends) refuses in c for the given guest. It is the one place those
// rules live: each driver's Create calls it, and `backroom doctor --config`
// calls it, so a definition that passes doctor cannot be refused at create for
// these fields. A driver name it does not know accepts everything.
func CheckDefinition(driver string, g Guest, c config.Config) []DefinitionCheck {
	r := rulesOf(driver, g, c)
	mountsErr, mountsFix := r.mounts, mountsHint(driver, g)
	if mountsErr == nil {
		mountsErr, mountsFix = r.sources, sourceHint
	}
	return []DefinitionCheck{
		{Field: FieldResources, Err: r.resources, Hint: hintIf(r.resources, resourcesHint(driver, g, r.resources))},
		{Field: FieldNetwork, Err: r.network, Hint: hintIf(r.network, networkHint(driver))},
		{Field: FieldDisplay, Err: r.display, Hint: hintIf(r.display, displayHint)},
		{Field: FieldMounts, Err: mountsErr, Hint: hintIf(mountsErr, mountsFix)},
		{Field: FieldPorts, Err: r.ports, Hint: hintIf(r.ports, portsHint(driver))},
		{Field: FieldProvision, Err: r.provision, Hint: hintIf(r.provision, provisionHint(driver, g))},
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

const (
	displayHint = "remove that setting from display in backroom.yaml; docs/concepts/config-versus-image.md lists what each backend applies"
	sourceHint  = "create the directory, or correct the mount's source in backroom.yaml; a relative source starts at the directory you run backroom in"
)

func resourcesHint(driver string, g Guest, err error) string {
	switch {
	case errors.Is(err, errDiskCutsImage):
		return fmt.Sprintf("remove resources.disk from backroom.yaml, or set it to %s or more", settableSize(g.DiskBytes))
	case driver == config.BackendHyperV:
		return "lower resources.disk to the size of the image's disk, or build the image with a bigger disk"
	case driver == config.BackendUTM:
		return "remove resources.disk, or use an image with a qcow2 disk"
	case driver == config.BackendVZ:
		return "raise resources.cpus and resources.memory to what the macOS image needs"
	case g.OS == image.OSWindows:
		return "set resources.memory to 2GiB or more; 4GiB is a better start for Windows"
	}
	return ""
}

func networkHint(driver string) string {
	if driver == config.BackendWSL2 {
		return "use mode nat, or set backend: hyperv"
	}
	return "use mode nat, or the vz or qemu backend"
}

func mountsHint(driver string, g Guest) string {
	switch driver {
	case config.BackendVZ:
		if g.AgentReady {
			return "remove owner from the mount and run chown in a provision step, or set backend: qemu for a Linux guest"
		}
		return "install the guest agent in the macOS image (scripts/vz/guest-install.sh) or use mode: share"
	case config.BackendContainer:
		return "use a source and target with no comma in the path, or set mode: copy on the mount"
	case config.BackendQEMU, config.BackendHyperV, config.BackendWSL2:
		return "set mode: copy on the mount, or use a Linux guest; see the mounts entry in the detail"
	}
	return "set mode: copy on the mount; see the mounts entry in the detail"
}

func portsHint(driver string) string {
	switch driver {
	case config.BackendProxmox, config.BackendLibvirt:
		return "run backroom on a Linux or macOS host, or reach the guest on the lab network and drop the ports"
	case config.BackendVMware:
		return "remove ports from backroom.yaml, or set backend: virtualbox or qemu"
	}
	return "use protocol: tcp on the port, or set backend: qemu or vz, which forward udp"
}

func provisionHint(driver string, g Guest) string {
	if driver == config.BackendVZ && g.OS == GuestMacOS && !g.AgentReady {
		return "install the guest agent in the macOS image (scripts/vz/guest-install.sh), or remove the provision steps"
	}
	return "use a shell the guest has (sh or bash on Linux and macOS, powershell or cmd on Windows) and drop user on a Windows guest"
}
