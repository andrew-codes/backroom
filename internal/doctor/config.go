package doctor

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/qemu"
)

// Kinds of image ImageInfo can describe.
const (
	// ImageBundle is an image bundle in the shared image store.
	ImageBundle = "bundle"
	// ImageMacOS is a macOS base image in the vz store.
	ImageMacOS = "macos"
)

// ImageInfo is what the caller found when it looked up the definition's
// image. Doctor does not read the stores itself, so the CLI resolves the
// image and hands the outcome over.
type ImageInfo struct {
	// Kind is ImageBundle or ImageMacOS; empty when the image was not found.
	Kind string
	// Manifest is the bundle's manifest; nil unless Kind is ImageBundle.
	Manifest *image.Manifest
	// AgentReady says the macOS base image carries the guest agent; set only
	// when Kind is ImageMacOS.
	AgentReady bool
	// Err says why the image could not be used; set when Kind is empty.
	Err error
}

// Scope says which definition a config-scoped report is about.
type Scope struct {
	Name string `json:"name"`
	// Backend is the driver the definition selects on this host.
	Backend string `json:"backend"`
	// BackendFrom is "config" when the definition sets backend, else "default".
	BackendFrom string `json:"backend_from"`
	Image       string `json:"image"`
	// Guest is the guest os and architecture, e.g. windows/arm64; empty when
	// the image could not be read.
	Guest string `json:"guest,omitempty"`
}

// backendsOf lists the drivers each OS offers, default first.
func backendsOf(osName string) []string {
	switch osName {
	case "linux":
		return []string{config.BackendQEMU, config.BackendFirecracker, config.BackendVirtualBox, config.BackendVMware}
	case "darwin":
		return []string{config.BackendVZ, config.BackendQEMU, config.BackendContainer, config.BackendVirtualBox, config.BackendVMware, config.BackendUTM}
	case "windows":
		return []string{config.BackendHyperV, config.BackendWSL2, config.BackendVirtualBox, config.BackendVMware}
	}
	return nil
}

// RunConfig checks only what the definition c needs: the backend it selects
// (its backend field, else the host default) and the needs of its image. The
// report holds that one backend; Ready says whether the definition can run
// here. Optional extras of the host-wide report (packer, Rosetta, the other
// qemu architecture) are left out, and a part the image needs, such as swtpm
// for a Windows guest, is required.
func RunConfig(ctx context.Context, h Host, c config.Config, img ImageInfo) Report {
	r := Report{OS: h.OS(), Arch: h.Arch()}
	offered := backendsOf(h.OS())
	name, from := c.Backend, "config"
	if name == "" {
		from = "default"
		if len(offered) > 0 {
			name = offered[0]
		} else {
			name = "none"
		}
	}
	ref := c.Image.Name + ":" + orLatest(c.Image.Tag)
	if c.Image.Tag == "" && c.Image.Digest != "" {
		ref = c.Image.Name + "@" + c.Image.Digest
	}
	r.Config = &Scope{Name: c.Name, Backend: name, BackendFrom: from, Image: ref}
	if img.Manifest != nil {
		r.Config.Guest = img.Manifest.GuestOS() + "/" + img.Manifest.Arch
	} else if img.Kind == ImageMacOS {
		r.Config.Guest = "macos/arm64"
	}

	var checks []Check
	if !slices.Contains(offered, name) && !isRemote(name) {
		checks = []Check{missing("backend-available", fmt.Sprintf("the %s backend is not available on %s", name, h.OS()), availHint(h.OS(), offered))}
		r.Backends = []Backend{finish(name, from == "default", checks)}
		return r
	}
	switch name {
	case config.BackendQEMU:
		checks = checkQEMUFor(ctx, h, img.Manifest)
	case config.BackendVZ:
		checks = checkVZ(ctx, h)
	case config.BackendUTM:
		checks = checkUTM(ctx, h)
	case config.BackendHyperV:
		checks = checkHyperV(ctx, h)
	case config.BackendContainer:
		checks = checkContainer(ctx, h)
	case config.BackendFirecracker:
		checks = checkFirecrackerFor(ctx, h, c, img.Manifest)
	case config.BackendWSL2:
		checks = checkWSL2(ctx, h)
	case config.BackendVirtualBox:
		checks = append(checkVirtualBox(ctx, h, img.Manifest), desktopConfigChecks(name, c)...)
	case config.BackendVMware:
		checks = append(checkVMware(h, img.Manifest), desktopConfigChecks(name, c)...)
	case config.BackendProxmox, config.BackendLibvirt:
		probe := h.Remote(ctx, name)
		checks = checkRemote(h, name, probe)
		if img.Manifest != nil {
			checks = append(checks, remoteGuestCheck(ctx, h, name, probe, img.Manifest.GuestOS(), img.Manifest.Arch)...)
		}
	}
	if name == config.BackendContainer {
		// The image is an OCI reference the container tool pulls on first use,
		// so there is no store to look in.
		checks = append(checks, ok("image", ref+" is pulled by the container tool on first use"))
		if c.Network.EffectiveMode() == config.NetworkNone {
			checks = append(checks, missing("network-mode", "network.mode none is not supported by the container backend", "use mode nat, or the vz or qemu backend"))
		}
	} else {
		checks = append(checks, imageChecks(h, name, c.Image, ref, img)...)
	}
	checks = append(checks, definitionChecks(name, c, img)...)
	b := finish(name, len(offered) > 0 && name == offered[0], checks)
	r.Backends = []Backend{b}
	r.Ready = b.Ready
	return r
}

// definitionChecks judges the rest of the definition (mounts, ports and
// provision) the way the selected driver will at create. The verdicts come
// from backend.CheckDefinition, the function each driver's Create calls, so
// doctor cannot drift from what `up` refuses. Without a readable image there
// is no guest to judge against, and the image check has already failed.
func definitionChecks(driver string, c config.Config, img ImageInfo) []Check {
	var g backend.Guest
	switch {
	case img.Kind == ImageMacOS && driver == config.BackendVZ:
		g = backend.Guest{OS: backend.GuestMacOS, AgentReady: img.AgentReady}
	case img.Manifest != nil:
		g = backend.Guest{OS: img.Manifest.GuestOS(), AgentReady: true}
	default:
		return nil
	}
	counts := map[string]int{
		backend.FieldMounts:    len(c.Mounts),
		backend.FieldPorts:     len(c.Ports),
		backend.FieldProvision: len(c.Provision),
	}
	var out []Check
	for _, d := range backend.CheckDefinition(driver, g, c) {
		switch {
		case d.Err != nil:
			out = append(out, missing(d.Field, d.Err.Error(), d.Hint))
		case counts[d.Field] == 0:
			out = append(out, ok(d.Field, "the definition has no "+d.Field))
		default:
			out = append(out, ok(d.Field, fmt.Sprintf("the %s backend accepts the %s (%d)", driver, d.Field, counts[d.Field])))
		}
	}
	return out
}

func orLatest(tag string) string {
	if tag == "" {
		return "latest"
	}
	return tag
}

func availHint(osName string, offered []string) string {
	if len(offered) == 0 {
		return "backroom has no backend for " + osName
	}
	return "remove backend from backroom.yaml or set it to one of: " + strings.Join(offered, ", ")
}

// checkQEMUFor is the qemu check list for one guest: the qemu-system binary
// of the image's architecture, and swtpm and UEFI firmware where the guest
// boots that way (every Windows guest, and an arm64 Linux guest with no kernel). Without a readable manifest it asks for what any guest of
// this host's architecture needs.
func checkQEMUFor(ctx context.Context, h Host, m *image.Manifest) []Check {
	arch := h.Arch()
	if m != nil {
		arch = m.Arch
	}
	bin := qemu.Binary
	if arch == "arm64" {
		bin = qemu.BinaryARM64
	}
	sys := tool(h, bin, qemuHint(h, bin))
	checks := []Check{sys, tool(h, "qemu-img", qemuHint(h, "qemu-img"))}
	if h.OS() == "linux" {
		checks = append(checks, kvmCheck(h))
	}
	if sys.Status == StatusOK {
		checks = append(checks, saveStateQEMU(ctx, h, bin))
	}
	if m == nil {
		return checks
	}
	if m.GuestOS() == image.OSWindows && qemuNeedsTPM(h, m) {
		checks = append(checks, tool(h, "swtpm", swtpmHint(h)))
	}
	if m.Arch == "arm64" && (m.GuestOS() == image.OSWindows || m.Kernel == "") {
		checks = append(checks, uefiCheck(h, sys))
	}
	if m.Arch != "arm64" && m.GuestOS() == image.OSWindows {
		checks = append(checks, ovmfCheck(h, sys))
	}
	return checks
}

// qemuNeedsTPM says whether the qemu driver starts swtpm for a Windows guest.
// A Mac runs a guest of its own architecture under hvf, which cannot attach a
// TPM, so swtpm is not needed there. Elsewhere it is, unless the image opts out.
func qemuNeedsTPM(h Host, m *image.Manifest) bool {
	if m.TPM != nil && !*m.TPM {
		return false
	}
	return h.OS() != "darwin" || h.Arch() != m.Arch
}

// imageChecks says whether the image exists and whether the selected backend
// can boot it.
func imageChecks(h Host, backend string, ref config.ImageRef, label string, img ImageInfo) []Check {
	switch {
	case img.Kind == ImageMacOS:
		c := []Check{ok("image", label+" is a macOS base image")}
		if backend != config.BackendVZ {
			c = append(c, missing("image-backend", "a macOS image runs on the vz backend only, not "+backend, "remove backend from backroom.yaml on an Apple silicon Mac, or set backend: vz"))
		}
		return c
	case img.Manifest == nil:
		detail := label + " is not in an image store"
		if img.Err != nil {
			detail = img.Err.Error()
		}
		return []Check{missing("image", detail, importHint(backend, ref))}
	}
	m := img.Manifest
	c := []Check{ok("image", fmt.Sprintf("%s is a %s/%s bundle", label, m.GuestOS(), m.Arch))}
	if p := bundleProblem(h, backend, m); p != "" {
		c = append(c, missing("image-backend", p, bundleHint(backend, m)))
	} else {
		c = append(c, ok("image-backend", "the "+backend+" backend can boot this image"))
	}
	return c
}

func importHint(backend string, ref config.ImageRef) string {
	name := ref.Name
	if ref.Tag != "" {
		name += ":" + ref.Tag
	}
	if backend == config.BackendVZ {
		return "backroom image import <bundle.tar> " + name + "  # an arm64 Linux bundle; a macOS guest comes from `backroom image pull " + name + "`"
	}
	return "backroom image import <bundle.tar|url> " + name
}

// bundleProblem mirrors what each driver refuses at create time.
func bundleProblem(h Host, backend string, m *image.Manifest) string {
	switch backend {
	case config.BackendVirtualBox, config.BackendVMware:
		return desktopBundleProblem(backend, m)
	case config.BackendHyperV:
		if m.Disk == "" || m.DiskFormat != "vhdx" {
			return "Hyper-V boots a vhdx disk only; this image has " + diskOf(m)
		}
	case config.BackendVZ:
		if m.GuestOS() != image.OSLinux || m.Arch != "arm64" {
			return fmt.Sprintf("the vz backend runs arm64 Linux bundles and macOS images; this image is %s/%s", m.GuestOS(), m.Arch)
		}
		if m.Disk != "" && m.DiskFormat != "raw" {
			return "the vz backend boots raw disks only; this image has a " + m.DiskFormat + " disk"
		}
	case config.BackendFirecracker:
		switch {
		case m.GuestOS() != image.OSLinux:
			return "firecracker runs Linux guests only; this image is " + m.GuestOS()
		case m.Kernel == "":
			return "firecracker has no firmware, so the image needs a kernel to boot directly; this image boots from its disk"
		case m.Disk != "" && m.DiskFormat != "raw":
			return "firecracker attaches raw disks only; this image has a " + m.DiskFormat + " disk"
		}
	case config.BackendUTM:
		switch {
		case m.GuestOS() != image.OSLinux:
			return "the utm backend runs Linux guests only; this image is " + m.GuestOS()
		case m.Kernel != "" || m.Disk == "":
			return "UTM cannot direct-boot a kernel; the utm backend needs a bundle whose disk boots under UEFI (disk, no kernel)"
		case m.DiskFormat != "qcow2" && m.DiskFormat != "raw":
			return "the utm backend boots qcow2 or raw disks; this image has a " + m.DiskFormat + " disk"
		}
	case config.BackendQEMU:
		if m.DiskFormat == "vhdx" {
			return "this image has a vhdx disk, which only the Hyper-V backend boots"
		}
		if m.DiskFormat == image.DiskRootFS {
			return "this image is a root file system archive, which only the wsl2 backend runs"
		}
	case config.BackendWSL2:
		switch {
		case m.GuestOS() != image.OSLinux:
			return "the wsl2 backend runs Linux guests; this image is " + m.GuestOS()
		case m.Disk == "" || m.DiskFormat != image.DiskRootFS:
			return "wsl2 imports a root file system archive (disk_format rootfs); this image has " + diskOf(m)
		case m.Arch != h.Arch():
			return fmt.Sprintf("a WSL 2 distro runs on the host kernel; this image is %s and the host is %s", m.Arch, h.Arch())
		}
	case config.BackendProxmox, config.BackendLibvirt:
		return remoteBundleProblem(backend, m)
	}
	return ""
}

func diskOf(m *image.Manifest) string {
	if m.Disk == "" {
		return "no disk"
	}
	return "a " + m.DiskFormat + " disk"
}

func bundleHint(backend string, m *image.Manifest) string {
	switch backend {
	case config.BackendVirtualBox, config.BackendVMware:
		return desktopBundleHint(backend)
	case config.BackendHyperV:
		if m.DiskFormat == image.DiskRootFS {
			return "set backend: wsl2 for a root file system archive, or use a bundle with disk_format vhdx"
		}
		return "use a bundle with disk_format vhdx, or set backend: qemu on a Linux or macOS host"
	case config.BackendFirecracker:
		return "build a Linux bundle with a kernel and, optionally, a raw disk (images/firecracker/build.sh), or set backend: qemu"
	case config.BackendVZ:
		if m.GuestOS() != image.OSLinux || m.Arch != "arm64" {
			return "set backend: qemu for this image (Windows on a Mac), or use an arm64 Linux bundle"
		}
		return "convert the disk: qemu-img convert -O raw <disk> <disk.raw> and rebuild the bundle with disk_format raw"
	case config.BackendWSL2:
		return "use a bundle whose disk is a Linux root file system archive (disk_format rootfs, same architecture as the host), see docs/backends/wsl2.md"
	}
	if backend == config.BackendUTM {
		return "use a Linux bundle with a qcow2 or raw disk that boots under UEFI and no kernel, or set backend: qemu"
	}
	if isRemote(backend) {
		if backend == config.BackendProxmox {
			return "use an amd64 bundle (Linux or Windows) with a qcow2 or raw disk: make linux-amd64-disk-image builds a Linux one; a kernel-only bundle cannot run on proxmox"
		}
		return "use an amd64 bundle (Linux or Windows) or an arm64 Linux one with a qcow2 or raw disk, or a kernel and initramfs"
	}
	return "use a bundle with disk_format qcow2 or raw, or set backend: hyperv or wsl2 on a Windows host"
}
