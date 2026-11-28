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
	// Arch is the guest architecture. Only "amd64" is supported today.
	Arch string `json:"arch"`
	// Kernel and Initrd enable direct kernel boot. Kernel is optional when
	// Disk is bootable on its own.
	Kernel  string `json:"kernel,omitempty"`
	Initrd  string `json:"initrd,omitempty"`
	Cmdline string `json:"cmdline,omitempty"`
	// Disk is an optional base disk; each VM gets a copy-on-write overlay.
	// DiskFormat is qcow2 or raw for QEMU and vhdx for Hyper-V.
	Disk       string `json:"disk,omitempty"`
	DiskFormat string `json:"disk_format,omitempty"`
}

// LoadManifest reads and validates the manifest in the bundle directory dir.
func LoadManifest(dir string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, ManifestFile)) //nolint:gosec // dir is a resolved store path
	if err != nil {
		return nil, fmt.Errorf("read image manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse image manifest: %w", err)
	}
	if err := m.validate(dir); err != nil {
		return nil, fmt.Errorf("invalid image manifest: %w", err)
	}
	return &m, nil
}

func (m *Manifest) validate(dir string) error {
	if m.Schema != SchemaVersion {
		return fmt.Errorf("schema must be %d, got %d", SchemaVersion, m.Schema)
	}
	if m.Arch != "amd64" {
		return fmt.Errorf("arch %q is not supported (want amd64)", m.Arch)
	}
	if m.Kernel == "" && m.Disk == "" {
		return errors.New("one of kernel or disk is required")
	}
	if m.Kernel == "" && (m.Initrd != "" || m.Cmdline != "") {
		return errors.New("initrd and cmdline need a kernel")
	}
	if m.Disk != "" && m.DiskFormat != "qcow2" && m.DiskFormat != "raw" && m.DiskFormat != "vhdx" {
		return fmt.Errorf("disk_format must be qcow2, raw or vhdx, got %q", m.DiskFormat)
	}
	for field, name := range map[string]string{"kernel": m.Kernel, "initrd": m.Initrd, "disk": m.Disk} {
		if name == "" {
			continue
		}
		if !flatName(name) {
			return fmt.Errorf("%s: %q must be a file name without separators", field, name)
		}
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !fi.Mode().IsRegular() {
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
