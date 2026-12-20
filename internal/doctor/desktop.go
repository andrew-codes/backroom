package doctor

import (
	"context"
	"fmt"
	"strings"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/hostcmd"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/vbox"
	"github.com/andrew-codes/backroom/internal/vmware"
)

// desktopFinder finds a desktop hypervisor's tool the way the driver does: the
// override variable, PATH, then the usual install locations.
func desktopFinder(h Host) hostcmd.Finder {
	return hostcmd.Finder{LookPath: h.LookPath, Exists: h.Exists, Getenv: h.Getenv}
}

// guestArchCheck says whether the host can run the image's architecture. VirtualBox
// and VMware virtualize: they run guests of the host's own architecture only.
func guestArchCheck(h Host, m *image.Manifest) []Check {
	if m == nil {
		return nil
	}
	if m.Arch != h.Arch() {
		return []Check{missing("guest-arch", fmt.Sprintf("this host is %s and the image is %s; a desktop hypervisor runs guests of the host's architecture only", h.Arch(), m.Arch),
			"use an image built for "+h.Arch()+", or set backend: qemu to emulate it")}
	}
	return []Check{ok("guest-arch", "the image is "+m.Arch+", like this host")}
}

func checkVirtualBox(ctx context.Context, h Host, m *image.Manifest) []Check {
	hint := map[string]string{
		"darwin":  "brew install --cask virtualbox",
		"windows": "winget install Oracle.VirtualBox",
	}[h.OS()]
	if hint == "" {
		hint = "install VirtualBox from your package manager or https://www.virtualbox.org/wiki/Downloads"
	}
	bin, err := desktopFinder(h).Find(vbox.EnvBin, "VBoxManage", vbox.InstallPaths(h.OS()))
	if err != nil {
		return []Check{missing("VBoxManage", err.Error(), hint)}
	}
	checks := []Check{ok("VBoxManage", bin)}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := h.Output(cctx, bin, "--version")
	if err != nil {
		return append(checks, missing("virtualbox", "VBoxManage --version failed: "+errText(err), hint))
	}
	checks = append(checks, ok("virtualbox", "version "+strings.TrimSpace(out)))
	return append(checks, guestArchCheck(h, m)...)
}

func checkVMware(h Host, m *image.Manifest) []Check {
	hint := map[string]string{
		"darwin":  "download VMware Fusion from https://www.vmware.com/products/desktop-hypervisor/workstation-and-fusion",
		"windows": "download VMware Workstation Pro from https://www.vmware.com/products/desktop-hypervisor/workstation-and-fusion",
	}[h.OS()]
	if hint == "" {
		hint = "install VMware Workstation or Fusion from https://www.vmware.com/products/desktop-hypervisor/workstation-and-fusion"
	}
	bin, err := desktopFinder(h).Find(vmware.EnvBin, "vmrun", vmware.InstallPaths(h.OS()))
	if err != nil {
		return []Check{missing("vmrun", err.Error(), hint)}
	}
	checks := []Check{ok("vmrun", bin)}
	if p := h.Getenv(vmware.EnvProduct); p != "" && p != "ws" && p != "fusion" {
		checks = append(checks, missing("vmware-product", fmt.Sprintf("%s=%q must be ws or fusion", vmware.EnvProduct, p),
			"unset "+vmware.EnvProduct+", or set it to ws (Workstation) or fusion"))
	}
	return append(checks, guestArchCheck(h, m)...)
}

// desktopBundleProblem mirrors what the desktop drivers refuse in an image.
func desktopBundleProblem(backend string, m *image.Manifest) string {
	if m.Disk == "" {
		return "the " + backend + " backend boots a disk; this image has none"
	}
	switch {
	case backend == config.BackendVMware && m.DiskFormat != "vmdk":
		return "VMware boots a single-file vmdk disk; this image has a " + m.DiskFormat + " disk"
	case backend == config.BackendVirtualBox && m.DiskFormat != "vdi" && m.DiskFormat != "vmdk" && m.DiskFormat != "vhd":
		return "VirtualBox boots a vdi, vmdk or vhd disk; this image has a " + m.DiskFormat + " disk"
	}
	return ""
}

func desktopBundleHint(backend string) string {
	if backend == config.BackendVMware {
		return "convert the disk: qemu-img convert -O vmdk -o subformat=monolithicSparse <disk> disk.vmdk and rebuild the bundle with disk_format vmdk"
	}
	return "convert the disk: qemu-img convert -O vmdk <disk> disk.vmdk and rebuild the bundle with disk_format vmdk, vdi or vhd"
}
