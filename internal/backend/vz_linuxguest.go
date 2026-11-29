package backend

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// Linux guests on the vz driver. The base image is a bundle from the shared
// image store (manifest os linux, arch arm64) instead of a macOS restore image:
// either a kernel plus initramfs for a direct boot (VZLinuxBootLoader), a raw
// disk that boots through UEFI (VZEFIBootLoader), or both, where the kernel
// wins. The same host process, control socket and vsock agent proxy serve them
// as macOS guests; see agent-docs/decisions/0010-linux-guests-on-vz.md.

// linuxDisplay is the guest framebuffer of a Linux guest.
const (
	linuxWidth  = 1280
	linuxHeight = 800
)

// createLinux defines a Linux VM from the bundle in imgDir: copy-on-write
// clones of its boot files and disk, plus a spec marking the guest as Linux.
func (v *vz) createLinux(id, imgDir string, c config.Config) (VM, error) {
	m, err := image.LoadManifest(imgDir)
	if err != nil {
		return VM{}, err
	}
	if m.GuestOS() != image.OSLinux || m.Arch != "arm64" {
		return VM{}, fmt.Errorf("image %s:%s is %s/%s; the vz driver runs arm64 Linux guests here (set backend: qemu for a Windows image)", c.Image.Name, orDefault(c.Image.Tag), m.GuestOS(), m.Arch)
	}
	if m.Disk != "" && m.DiskFormat != "raw" {
		return VM{}, fmt.Errorf("image %s:%s has a %s disk; the vz driver boots raw disks only (convert with `qemu-img convert -O raw`)", c.Image.Name, orDefault(c.Image.Tag), m.DiskFormat)
	}
	if err := checkVZDisplay(c, image.OSLinux); err != nil {
		return VM{}, err
	}
	if err := FirstDefinitionError(config.BackendVZ, Guest{OS: image.OSLinux, AgentReady: true}, c); err != nil {
		return VM{}, err
	}
	dir, done, err := v.newVMDir(id)
	if err != nil {
		return VM{}, err
	}
	ok := false
	defer func() { done(ok) }()

	sp := vzstore.Spec{
		ID: id, Name: c.Name,
		CPUs: uint(max(c.Resources.CPUs, 1)), Memory: uint64(c.Resources.Memory),
		Width: linuxWidth, Height: linuxHeight,
		Image:   c.Image.Name + ":" + orDefault(c.Image.Tag),
		GuestOS: vzstore.GuestLinux,
		Exec:    c.ExecDefaults(),
		Network: c.Network.Mode,
	}
	clone := func(name, as string) error {
		if err := v.sys.Clone(filepath.Join(imgDir, name), filepath.Join(dir, as)); err != nil {
			return fmt.Errorf("clone %s: %w", name, err)
		}
		return nil
	}
	if m.Kernel != "" {
		if err := clone(m.Kernel, vzstore.KernelFile); err != nil {
			return VM{}, err
		}
		sp.Kernel, sp.Cmdline = vzstore.KernelFile, m.Cmdline
		if m.Initrd != "" {
			if err := clone(m.Initrd, vzstore.InitrdFile); err != nil {
				return VM{}, err
			}
			sp.Initrd = vzstore.InitrdFile
		}
	}
	if m.Disk != "" {
		if err := clone(m.Disk, vzstore.DiskFile); err != nil {
			return VM{}, err
		}
		if err := growDisk(filepath.Join(dir, vzstore.DiskFile), uint64(c.Resources.Disk)); err != nil {
			return VM{}, err
		}
	}
	if err := applyVZDefinition(&sp, c); err != nil {
		return VM{}, err
	}
	if err := vzstore.WriteJSON(filepath.Join(dir, vzstore.SpecFile), sp); err != nil {
		return VM{}, err
	}
	ok = true
	return VM{ID: id, Name: c.Name}, nil
}

// growDisk extends the raw disk at path to want bytes. A disk already that big
// is left alone: shrinking would cut off the guest's filesystem.
func growDisk(path string, want uint64) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if want <= uint64(fi.Size()) { //nolint:gosec // file sizes are never negative
		return nil
	}
	return os.Truncate(path, int64(want)) //nolint:gosec // bounded by config validation
}
