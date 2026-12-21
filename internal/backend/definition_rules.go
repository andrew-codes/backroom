package backend

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
)

// This file holds what each driver refuses in a definition, with no build tag:
// doctor judges a definition on any host, also for a driver that host lacks.
// A rule here reads the definition, the guest and the host directories the
// mounts name. What other programs and VMs stand in the way of (a taken port,
// a name in use) is in preflight.go.

// definitionErrs is the refusal of each field, nil when accepted. sources is
// the mounts field too: its fix is on this host, not in the mount's settings.
type definitionErrs struct {
	resources, network, display, mounts, sources, ports, provision error
}

func rulesOf(driver string, g Guest, c config.Config) definitionErrs {
	if !slices.Contains(config.Backends, driver) {
		return definitionErrs{}
	}
	e := driverRules(driver, g, c)
	e.sources = checkMountSources(c.Mounts)
	return e
}

func driverRules(driver string, g Guest, c config.Config) definitionErrs {
	provision := checkProvision(g.OS, c.Provision)
	switch driver {
	case config.BackendQEMU:
		return definitionErrs{
			resources: checkQEMUResources(g, c.Resources),
			display:   checkDisplay("the qemu driver", c.Display, qemuDisplaySizeWhy(g), 1),
			mounts:    checkMounts(g.OS, c.Mounts, qemuShareWhy),
			provision: provision,
		}
	case config.BackendHyperV:
		return definitionErrs{
			resources: checkHyperVDisk(g, c.Resources),
			display:   checkDisplay("the hyperv driver", c.Display, "", 1),
			mounts:    checkMounts(g.OS, c.Mounts, hypervShareWhy),
			ports:     checkHyperVPorts(c.Ports),
			provision: provision,
		}
	case config.BackendVZ:
		e := definitionErrs{resources: checkVZResources(g, c), display: checkVZDisplay(c, g.OS)}
		e.mounts, e.provision = checkVZDefinition(c, g.OS, g.AgentReady)
		return e
	case config.BackendUTM:
		return definitionErrs{
			resources: checkUTMDisk(g, c.Resources),
			network:   refuseNetworkNone(c.Network, "%w: UTM cannot create a VM without a network device; use network.mode: nat"),
			display:   checkDisplay("the utm driver", c.Display, "UTM's scripting has no screen size setting", 1),
			mounts: firstErr(copyMountsOnly(c.Mounts, func(i int) error {
				return fmt.Errorf("mounts[%d]: %w: UTM scripting cannot attach a share; use mode: copy", i, ErrNotSupported)
			}), checkMounts(g.OS, c.Mounts, "")),
			provision: provision,
		}
	case config.BackendFirecracker:
		return definitionErrs{
			display: checkDisplay("the firecracker driver", c.Display, "a microVM has no display", 1),
			mounts: firstErr(copyMountsOnly(c.Mounts, func(i int) error {
				return fmt.Errorf("mounts[%d]: mode share is %w%s; use mode: copy", i, ErrNotSupported, fcShareWhy)
			}), checkMounts(g.OS, c.Mounts, fcShareWhy)),
			provision: provision,
		}
	case config.BackendWSL2:
		return definitionErrs{
			network:   refuseNetworkNone(c.Network, "network.mode none: %w: every WSL 2 distro shares one VM and one network, so a guest cannot be cut off from it"),
			display:   checkDisplay("the wsl2 driver", c.Display, "a WSL 2 distro has no display", 1),
			mounts:    checkMounts(g.OS, c.Mounts, ""),
			ports:     checkWSL2Ports(c.Ports),
			provision: provision,
		}
	case config.BackendContainer:
		return definitionErrs{
			network:   refuseNetworkNone(c.Network, "network.mode none is %w by the container backend: the tool always attaches a network; use nat, or the vz or qemu backend"),
			display:   checkDisplay("the container backend", c.Display, "a container has no display", 1),
			mounts:    firstErr(checkMounts(g.OS, c.Mounts, ""), checkContainerMountPaths(c.Mounts)),
			provision: provision,
		}
	case config.BackendVirtualBox, config.BackendVMware:
		return definitionErrs{
			display: checkDisplay("the "+driver+" driver", c.Display, guestPicksSize, 1),
			mounts: firstErr(checkMounts(g.OS, c.Mounts, ", and "+driver+" shares need its guest tools in the image"),
				copyMountsOnly(c.Mounts, func(i int) error {
					return fmt.Errorf("mounts[%d]: %s has no share mounts (they need its guest tools in the image); use mode: copy: %w", i, driver, ErrNotSupported)
				})),
			ports:     checkDesktopPorts(driver, c.Ports),
			provision: provision,
		}
	case config.BackendProxmox, config.BackendLibvirt:
		return definitionErrs{
			resources: checkLibvirtDisk(driver, g, c.Resources),
			display:   checkDisplay("the "+driver+" driver", c.Display, guestPicksSize, 1),
			mounts: firstErr(copyMountsOnly(c.Mounts, func(i int) error {
				return fmt.Errorf("%w: mounts[%d]: a share mount cannot cross the network to a %s host; use mode: copy", ErrNotSupported, i, driver)
			}), checkMounts(g.OS, c.Mounts, "")),
			ports:     checkRemotePorts(driver, c.Ports),
			provision: provision,
		}
	}
	return definitionErrs{}
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// copyMountsOnly refuses the first share mount with the driver's own words.
func copyMountsOnly(mounts []config.Mount, refuse func(i int) error) error {
	for i, m := range mounts {
		if m.Mode != config.MountCopy {
			return refuse(i)
		}
	}
	return nil
}

// refuseNetworkNone refuses network.mode none. format takes ErrNotSupported.
func refuseNetworkNone(n config.Network, format string) error {
	if n.EffectiveMode() == config.NetworkNone {
		return fmt.Errorf(format, ErrNotSupported)
	}
	return nil
}

const fcShareWhy = ", Firecracker has no virtio-fs or 9p device"

// checkQEMUResources refuses a Windows guest too little memory to boot, and any
// guest a disk smaller than its image's.
func checkQEMUResources(g Guest, r config.Resources) error {
	if g.OS == image.OSWindows && r.Memory < 2*config.GiB {
		return fmt.Errorf("a windows guest needs at least 2GiB of memory, got %s", r.Memory)
	}
	_, err := QEMUDiskBytes(g, r)
	return err
}

// checkLibvirtDisk applies the qemu disk rule to libvirt, whose volume is a
// qcow2 overlay on the image just as qemu-img makes one, and which also cuts a
// disk made smaller than its backing image without a word. Proxmox only grows a
// disk, so it has no such rule.
func checkLibvirtDisk(driver string, g Guest, r config.Resources) error {
	if driver != config.BackendLibvirt {
		return nil
	}
	_, err := QEMUDiskBytes(g, r)
	return err
}

// errDiskCutsImage marks a resources.disk smaller than the image's disk.
var errDiskCutsImage = errors.New("the guest would lose the end of its disk")

// QEMUDiskBytes is the size of the disk the qemu driver gives the guest, or why
// it refuses resources.disk. qemu-img makes an overlay smaller than its backing
// image without a word, and the guest then fails to boot or loses data. So an
// omitted size is never less than the image's own, and a smaller one that the
// definition asks for is refused instead of raised: nobody gets a size other
// than the one they wrote.
func QEMUDiskBytes(g Guest, r config.Resources) (uint64, error) {
	want := uint64(r.Disk)
	switch {
	case want >= g.DiskBytes:
		return want, nil
	case r.DiskOmitted:
		return g.DiskBytes, nil
	}
	return 0, fmt.Errorf("resources.disk %s is smaller than the image's disk (%s), so %w; remove resources.disk to get the image's own size, or set it to %s or more",
		formatSize(r.Disk), formatSize(config.Size(g.DiskBytes)), errDiskCutsImage, settableSize(g.DiskBytes))
}

// settableSize is the smallest size a definition can hold that is not less than
// n bytes: sizes there are whole MiB.
func settableSize(n uint64) config.Size {
	return config.Size((n + uint64(config.MiB) - 1) / uint64(config.MiB) * uint64(config.MiB))
}

// qemuDisplaySizeWhy says why a guest's screen size cannot be set, or "" when
// it can. A Windows arm64 guest uses ramfb, whose mode the firmware picks. A
// Windows amd64 guest keeps the mode OVMF picks on the std VGA card, because
// Windows' basic display driver does not follow a size backroom could ask for.
// Every other guest has a display device with a size property.
func qemuDisplaySizeWhy(g Guest) string {
	switch {
	case g.OS != image.OSWindows:
		return ""
	case g.Arch == "arm64":
		return "a Windows arm64 guest uses a ramfb framebuffer whose size the firmware picks"
	}
	return "backroom neither sets nor verifies a screen size for a Windows amd64 guest: its basic display driver keeps the mode the firmware picks"
}

// checkHyperVDisk refuses a disk bigger than the image's: a differencing disk
// keeps its parent's size.
func checkHyperVDisk(g Guest, r config.Resources) error {
	if g.DiskBytes > 0 && uint64(r.Disk) > g.DiskBytes {
		return fmt.Errorf("resources.disk %s is larger than the image's base disk (%d bytes); Hyper-V differencing disks cannot grow, so build a bigger base image or lower the size",
			formatSize(r.Disk), g.DiskBytes)
	}
	return nil
}

// checkUTMDisk refuses to grow a raw disk: UTM grows qcow2 drives only. The
// default size is no request, because every definition that omits
// resources.disk gets it, so there a raw image keeps its own size.
func checkUTMDisk(g Guest, r config.Resources) error {
	if g.DiskFormat == "qcow2" || g.DiskBytes == 0 || uint64(r.Disk) <= g.DiskBytes || r.Disk == config.DefaultDisk {
		return nil
	}
	return fmt.Errorf("%w: UTM grows qcow2 drives only; resources.disk (%d MiB) is larger than this image's raw disk (%d MiB)", ErrNotSupported,
		uint64(r.Disk)/uint64(config.MiB), g.DiskBytes/uint64(config.MiB))
}

// checkVZResources refuses less than the macOS image says it needs.
func checkVZResources(g Guest, c config.Config) error {
	ref, r := c.Image.Name+":"+orDefault(c.Image.Tag), c.Resources
	if g.MinCPUs > 0 && r.CPUs >= 0 && uint64(r.CPUs) < g.MinCPUs {
		return fmt.Errorf("image %s needs at least %d CPUs, config has %d; set resources.cpus", ref, g.MinCPUs, r.CPUs)
	}
	if g.MinMemory > 0 && uint64(r.Memory) < g.MinMemory {
		return fmt.Errorf("image %s needs at least %d MiB of memory, config has %d MiB; set resources.memory", ref, (g.MinMemory+1<<20-1)>>20, uint64(r.Memory)>>20)
	}
	return nil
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

func checkWSL2Ports(ports []config.Port) error {
	for _, p := range ports {
		if p.Protocol != "" && p.Protocol != "tcp" {
			return fmt.Errorf("port %s: %w: wsl2 forwards tcp only, not %s", p.Host, ErrNotSupported, p.Protocol)
		}
	}
	return nil
}

// checkDesktopPorts refuses ports on VMware: vmrun has no per-VM port forward,
// and forwards are global NAT settings of the host's vmnet service.
func checkDesktopPorts(driver string, ports []config.Port) error {
	if driver == config.BackendVMware && len(ports) > 0 {
		return fmt.Errorf("ports: vmware has no per-VM port forwarding (vmrun cannot set it); use virtualbox or qemu, or remove ports: %w", ErrNotSupported)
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

// checkContainerMountPaths refuses a bind mount whose paths the container tool
// would misread.
func checkContainerMountPaths(mounts []config.Mount) error {
	for i, m := range mounts {
		if src := expandedSource(m); m.Mode != config.MountCopy && (strings.Contains(src, ",") || strings.Contains(m.Target, ",")) {
			return fmt.Errorf("mounts[%d]: the container tool takes a mount as a comma separated list, so source %q and target %q cannot contain a comma", i, src, m.Target)
		}
	}
	return nil
}

// checkMountSources refuses a mount whose source this host cannot supply.
// Without it the mistake shows only after the VM is created: a hypervisor
// refuses to start, or the copy fails in a guest that already booted.
func checkMountSources(mounts []config.Mount) error {
	for i, m := range mounts {
		src, err := m.ResolveSource()
		if err != nil {
			return err
		}
		st, err := os.Stat(src)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("mounts[%d]: source %q does not exist on this host", i, src)
		case err != nil:
			return fmt.Errorf("mounts[%d]: source %q: %w", i, src, err)
		case m.Mode != config.MountCopy && !st.IsDir():
			return fmt.Errorf("mounts[%d]: source %q is not a directory on this host", i, src)
		}
	}
	return nil
}
