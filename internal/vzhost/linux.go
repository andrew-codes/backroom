package vzhost

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/andrew-codes/backroom/internal/vzstore"
)

// DefaultCmdline is the kernel command line of a direct Linux boot whose image
// names none: the console on the virtio serial port, which the host process
// logs to console.log.
const DefaultCmdline = "console=hvc0"

// LinuxBoot is how to boot one Linux guest: everything the cgo side needs,
// resolved and checked here so it needs no logic of its own.
type LinuxBoot struct {
	// Kernel, Initrd and Cmdline are set for a direct boot. Without a Kernel
	// the guest boots Disk through UEFI, keeping its variables in EFIVars.
	Kernel, Initrd, Cmdline string
	Disk                    string // raw disk, empty when the guest boots from the initramfs alone
	EFIVars                 string
	Console                 string // serial console log
}

// Direct reports whether the guest boots a kernel directly instead of UEFI.
func (b LinuxBoot) Direct() bool { return b.Kernel != "" }

// PlanLinux resolves the boot files of the Linux VM in dir.
func PlanLinux(dir string, sp vzstore.Spec) (LinuxBoot, error) {
	b := LinuxBoot{Console: filepath.Join(dir, vzstore.ConsoleFile)}
	need := func(name, what string) (string, error) {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
			return "", fmt.Errorf("%s %s is missing from %s", what, name, dir)
		}
		return p, nil
	}
	var err error
	if fi, serr := os.Stat(filepath.Join(dir, vzstore.DiskFile)); serr == nil && fi.Mode().IsRegular() {
		b.Disk = filepath.Join(dir, vzstore.DiskFile)
	}
	if sp.Kernel == "" {
		if b.Disk == "" {
			return b, fmt.Errorf("linux guest has neither a kernel nor a disk to boot in %s", dir)
		}
		b.EFIVars = filepath.Join(dir, vzstore.EFIVarsFile)
		return b, nil
	}
	if b.Kernel, err = need(sp.Kernel, "kernel"); err != nil {
		return b, err
	}
	if sp.Initrd != "" {
		if b.Initrd, err = need(sp.Initrd, "initramfs"); err != nil {
			return b, err
		}
	}
	b.Cmdline = sp.Cmdline
	if b.Cmdline == "" {
		b.Cmdline = DefaultCmdline
	}
	return b, nil
}

// Shares maps each mount to the directory name the guest sees it under: the
// host directory's base name. Two mounts with one name, or a source that is
// not there, are errors.
func Shares(mounts []vzstore.Mount) (map[string]vzstore.Mount, error) {
	out := map[string]vzstore.Mount{}
	for _, m := range mounts {
		if _, err := os.Stat(m.Source); err != nil {
			return nil, fmt.Errorf("mount source: %w", err)
		}
		name := filepath.Base(m.Source)
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("two mounts share the directory name %q", name)
		}
		out[name] = m
	}
	return out, nil
}
