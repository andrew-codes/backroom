package doctor

import (
	"context"
	"errors"
	"io/fs"
	"strings"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
)

const (
	forFCNet   = "guest networking (network.mode nat) and ports"
	forFCNAT   = "guest access beyond the host"
	fcBinEnv   = "BACKROOM_FIRECRACKER_BIN"
	fcReleases = "https://github.com/firecracker-microvm/firecracker/releases"
)

// checkFirecracker is the host-wide check list of the firecracker backend: the
// binary, KVM, and what guest networking needs. network says whether the
// guest gets a tap; a definition with network.mode none does not need the
// tools or the privilege, and says so through RunConfig.
func checkFirecracker(ctx context.Context, h Host, network bool) []Check {
	checks := []Check{firecrackerBinary(h), firecrackerKVM(h)}
	if !network {
		return checks
	}
	checks = append(checks, tool(h, "ip", "sudo apt install iproute2"), netAdminCheck(ctx, h))
	checks = append(checks, optional(tool(h, "iptables", "sudo apt install iptables"), forFCNAT))
	return checks
}

func firecrackerBinary(h Host) Check {
	if p := h.Getenv(fcBinEnv); p != "" {
		if h.Exists(p) {
			return ok("firecracker", p+" (from "+fcBinEnv+")")
		}
		return missing("firecracker", fcBinEnv+" points at "+p+", which does not exist", "unset "+fcBinEnv+" or point it at the firecracker binary")
	}
	return tool(h, "firecracker", "download a release from "+fcReleases+" and put firecracker on PATH, or set "+fcBinEnv)
}

// firecrackerKVM requires /dev/kvm: unlike QEMU there is no software fallback.
func firecrackerKVM(h Host) Check {
	const dev = "/dev/kvm"
	err := h.OpenRW(dev)
	switch {
	case err == nil:
		return ok("kvm", dev+" is usable")
	case errors.Is(err, fs.ErrNotExist):
		return missing("kvm", dev+" does not exist; firecracker needs KVM and has no software fallback", "enable virtualization (VT-x, AMD-V or nested virtualization) in the firmware or hypervisor, then `sudo modprobe kvm_intel` or `sudo modprobe kvm_amd`")
	}
	return missing("kvm", dev+" is not accessible ("+errText(err)+")", "sudo usermod -aG kvm \"$USER\"  # then sign out and in")
}

// netAdminCheck reports whether backroom can create the guest's tap device,
// which needs CAP_NET_ADMIN: it runs `ip` as root, or through `sudo -n`.
func netAdminCheck(ctx context.Context, h Host) Check {
	const name = "net-admin"
	if out, err := h.Output(ctx, "id", "-u"); err == nil && strings.TrimSpace(out) == "0" {
		return ok(name, "running as root, so taps can be created")
	}
	if _, err := h.Output(ctx, "sudo", "-n", "true"); err == nil {
		return ok(name, "passwordless sudo, so taps can be created")
	}
	return Check{
		Name: name, Status: StatusFail, Required: true,
		Detail: "creating a guest tap needs root or passwordless sudo",
		Hint:   "run backroom as root, allow passwordless sudo for ip and iptables, or set network.mode: none (then exec and cp still work, ports do not)",
	}
}

// checkFirecrackerFor is the check list for one definition: the host checks,
// the networking ones only when the guest has a network, and that the image
// matches the host architecture (a microVM runs natively only).
func checkFirecrackerFor(ctx context.Context, h Host, c config.Config, m *image.Manifest) []Check {
	checks := checkFirecracker(ctx, h, c.Network.EffectiveMode() != config.NetworkNone)
	if m != nil && m.Arch != h.Arch() {
		checks = append(checks, missing("guest-arch", "the image is "+m.Arch+" but this host is "+h.Arch()+"; firecracker runs guests natively only", "use a "+h.Arch()+" image"))
	}
	return checks
}
