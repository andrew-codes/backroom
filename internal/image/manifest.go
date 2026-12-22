// Package image implements the local image store: import, digest
// verification, lookup by tag or digest, and the image bundle format.
//
// An image is a bundle: a directory holding manifest.json plus the files it
// names (a kernel, an optional initramfs and an optional base disk). The
// config never contains any of this; it only references the image.
package image

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ManifestFile is the bundle's manifest name.
const ManifestFile = "manifest.json"

// SchemaVersion is the only supported manifest version.
const SchemaVersion = 1

// Manifest describes how to boot a bundle. All file names are relative to the
// bundle directory and must not contain path separators.
type Manifest struct {
	Schema int `json:"schema"`
	// Arch is the guest architecture: "amd64" or "arm64".
	Arch string `json:"arch"`
	// OS is the guest operating system: "linux" (the default) or "windows".
	// A Windows image is amd64 (the qemu, proxmox, libvirt, hyperv, virtualbox
	// and vmware drivers) or arm64 (the qemu driver on a Mac). An arm64 Linux
	// image runs on the vz driver, on qemu and on libvirt.
	OS string `json:"os,omitempty"`
	// UEFIVars is an optional UEFI variable store (a pflash image) that seeds
	// each VM, for images whose boot entries live in NVRAM. Only the qemu driver
	// reads it, for arm64 images and Windows amd64 images. When empty, a fresh
	// store from the QEMU installation is used.
	UEFIVars string `json:"uefi_vars,omitempty"`
	// TPM says whether the qemu driver gives a Windows guest a software
	// TPM 2.0. Unset means "when the accelerator can": every accelerator but
	// hvf, which cannot map the TPM's MMIO region on Apple silicon (QEMU
	// fails with HV_BAD_ARGUMENT). False never adds one. True on hvf is an
	// error. An image installed without a TPM, as the Packer build does, boots
	// without one; the consequence is that the guest has no TPM.
	TPM *bool `json:"tpm,omitempty"`
	// Kernel and Initrd enable direct kernel boot. Kernel is optional when
	// Disk is bootable on its own.
	Kernel  string `json:"kernel,omitempty"`
	Initrd  string `json:"initrd,omitempty"`
	Cmdline string `json:"cmdline,omitempty"`
	// AgentChannel says where the image's guest agent listens on the qemu
	// driver: empty is the guest's first serial port, AgentVirtioSerial the
	// virtio-serial port named agent.PortName. It matters for an amd64 Linux
	// image, whose UART costs a port I/O exit per byte; an arm64 image always
	// uses virtio-serial. Only the qemu driver reads it.
	AgentChannel string `json:"agent_channel,omitempty"`
	// Disk is an optional base disk; each VM gets a copy-on-write overlay.
	// DiskFormat is qcow2 or raw for QEMU, vhdx for Hyper-V, rootfs for WSL2,
	// vdi, vmdk or vhd for VirtualBox and vmdk for VMware. A rootfs disk is a
	// tar archive (optionally gzip or xz compressed) of a Linux root file
	// system, which `wsl --import` takes.
	Disk       string `json:"disk,omitempty"`
	DiskFormat string `json:"disk_format,omitempty"`
}

// desktopDiskFormats are the disk formats only the desktop hypervisor drivers
// (virtualbox and vmware) boot.
var desktopDiskFormats = map[string]bool{"vmdk": true, "vdi": true, "vhd": true}

// AgentVirtioSerial is the agent_channel of an image whose agent serves on the
// virtio-serial port.
const AgentVirtioSerial = "virtio-serial"

// DiskRootFS is the disk_format of a WSL2 root file system archive.
const DiskRootFS = "rootfs"

// OS names accepted in Manifest.OS.
const (
	OSLinux   = "linux"
	OSWindows = "windows"
)

// GuestOS returns the guest operating system, defaulting to Linux.
func (m *Manifest) GuestOS() string {
	if m.OS == "" {
		return OSLinux
	}
	return m.OS
}

// LoadManifest reads and validates the manifest in the bundle directory dir.
func LoadManifest(dir string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, ManifestFile)) //nolint:gosec // dir is a resolved store path
	if err != nil {
		return nil, fmt.Errorf("read image manifest: %w", err)
	}
	return ParseManifest(data, func(name string) bool {
		fi, err := os.Stat(filepath.Join(dir, name))
		return err == nil && fi.Mode().IsRegular()
	})
}

// ParseManifest validates a manifest wherever its bundle is. has says whether
// the bundle holds a regular file of that name; it is asked flat names only.
func ParseManifest(data []byte, has func(name string) bool) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse image manifest: %w", err)
	}
	if err := m.validate(has); err != nil {
		return nil, fmt.Errorf("invalid image manifest: %w", err)
	}
	return &m, nil
}

func (m *Manifest) validate(has func(name string) bool) error {
	if m.Schema != SchemaVersion {
		return fmt.Errorf("schema must be %d, got %d", SchemaVersion, m.Schema)
	}
	if m.Arch != "amd64" && m.Arch != "arm64" {
		return fmt.Errorf("arch %q is not supported (want amd64 or arm64)", m.Arch)
	}
	if m.OS != "" && m.OS != OSLinux && m.OS != OSWindows {
		return fmt.Errorf("os %q is not supported (want linux or windows)", m.OS)
	}
	if m.OS == OSWindows && m.Kernel != "" {
		return errors.New("a windows image boots from its disk; kernel is not allowed")
	}
	if m.Disk != "" && m.DiskFormat == DiskRootFS && (m.GuestOS() != OSLinux || m.Kernel != "") {
		return errors.New("a rootfs disk is a Linux root file system for WSL2; it has no kernel and is not a Windows image")
	}
	if m.AgentChannel != "" && (m.AgentChannel != AgentVirtioSerial || m.GuestOS() != OSLinux || m.Arch != "amd64") {
		return fmt.Errorf("agent_channel must be %q, and only an amd64 Linux image sets it", AgentVirtioSerial)
	}
	if m.UEFIVars != "" && m.Arch != "arm64" && m.GuestOS() != OSWindows {
		return errors.New("uefi_vars is only supported for arm64 and Windows images")
	}
	if m.TPM != nil && m.GuestOS() != OSWindows {
		return errors.New("tpm is only supported for Windows images")
	}
	if m.Kernel == "" && m.Disk == "" {
		return errors.New("one of kernel or disk is required")
	}
	if m.Kernel == "" && (m.Initrd != "" || m.Cmdline != "") {
		return errors.New("initrd and cmdline need a kernel")
	}
	if m.Disk != "" && m.DiskFormat != "qcow2" && m.DiskFormat != "raw" && m.DiskFormat != "vhdx" && m.DiskFormat != DiskRootFS && !desktopDiskFormats[m.DiskFormat] {
		return fmt.Errorf("disk_format must be qcow2, raw, vhdx, rootfs, vmdk, vdi or vhd, got %q", m.DiskFormat)
	}
	for field, name := range map[string]string{"kernel": m.Kernel, "initrd": m.Initrd, "disk": m.Disk, "uefi_vars": m.UEFIVars} {
		if name == "" {
			continue
		}
		if !flatName(name) {
			return fmt.Errorf("%s: %q must be a file name without separators", field, name)
		}
		if !has(name) {
			return fmt.Errorf("%s: file %q is missing from the bundle", field, name)
		}
	}
	return nil
}

func flatName(n string) bool {
	return n != "" && n != "." && n != ".." && filepath.Base(n) == n && !containsAny(n, `/\`)
}

func containsAny(s, chars string) bool {
	for _, c := range chars {
		for _, r := range s {
			if r == c {
				return true
			}
		}
	}
	return false
}
