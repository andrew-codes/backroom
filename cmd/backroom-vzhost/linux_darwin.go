//go:build darwin && arm64 && cgo

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Code-Hex/vz/v3"

	"github.com/andrew-codes/backroom/internal/vzhost"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// buildLinuxConfig assembles the machine configuration of the Linux VM in dir.
// What to boot is decided by vzhost.PlanLinux; this only calls the framework.
func buildLinuxConfig(dir string, sp vzstore.Spec) (*vz.VirtualMachineConfiguration, error) {
	plan, err := vzhost.PlanLinux(dir, sp)
	if err != nil {
		return nil, err
	}
	boot, err := linuxBootLoader(plan)
	if err != nil {
		return nil, err
	}
	cfg, err := vz.NewVirtualMachineConfiguration(boot, sp.CPUs, sp.Memory)
	if err != nil {
		return nil, err
	}
	mid, err := genericMachineID(filepath.Join(dir, vzstore.MachineIDFile))
	if err != nil {
		return nil, err
	}
	platform, err := vz.NewGenericPlatformConfiguration(vz.WithGenericMachineIdentifier(mid))
	if err != nil {
		return nil, err
	}
	cfg.SetPlatformVirtualMachineConfiguration(platform)

	gfx, err := vz.NewVirtioGraphicsDeviceConfiguration()
	if err != nil {
		return nil, err
	}
	scan, err := vz.NewVirtioGraphicsScanoutConfiguration(int64(sp.Width), int64(sp.Height))
	if err != nil {
		return nil, err
	}
	gfx.SetScanouts(scan)
	cfg.SetGraphicsDevicesVirtualMachineConfiguration([]vz.GraphicsDeviceConfiguration{gfx})

	if plan.Disk != "" {
		att, err := vz.NewDiskImageStorageDeviceAttachment(plan.Disk, false)
		if err != nil {
			return nil, err
		}
		blk, err := vz.NewVirtioBlockDeviceConfiguration(att)
		if err != nil {
			return nil, err
		}
		cfg.SetStorageDevicesVirtualMachineConfiguration([]vz.StorageDeviceConfiguration{blk})
	}

	if err := configureNetwork(cfg, sp); err != nil {
		return nil, err
	}

	kb, err := vz.NewUSBKeyboardConfiguration()
	if err != nil {
		return nil, err
	}
	cfg.SetKeyboardsVirtualMachineConfiguration([]vz.KeyboardConfiguration{kb})
	ptr, err := vz.NewUSBScreenCoordinatePointingDeviceConfiguration()
	if err != nil {
		return nil, err
	}
	cfg.SetPointingDevicesVirtualMachineConfiguration([]vz.PointingDeviceConfiguration{ptr})

	ent, err := vz.NewVirtioEntropyDeviceConfiguration()
	if err != nil {
		return nil, err
	}
	cfg.SetEntropyDevicesVirtualMachineConfiguration([]*vz.VirtioEntropyDeviceConfiguration{ent})

	sock, err := vz.NewVirtioSocketDeviceConfiguration()
	if err != nil {
		return nil, err
	}
	cfg.SetSocketDevicesVirtualMachineConfiguration([]vz.SocketDeviceConfiguration{sock})

	if err := attachConsole(cfg, plan.Console); err != nil {
		return nil, err
	}
	if len(sp.Mounts) > 0 {
		fs, err := shareDevice(vzstore.MountTag, sp.Mounts)
		if err != nil {
			return nil, err
		}
		cfg.SetDirectorySharingDevicesVirtualMachineConfiguration([]vz.DirectorySharingDeviceConfiguration{fs})
	}

	ok, err := cfg.Validate()
	if err != nil {
		return nil, fmt.Errorf("invalid machine configuration: %w", err)
	}
	if !ok {
		return nil, errors.New("invalid machine configuration")
	}
	return cfg, nil
}

// genericMachineID returns the machine identifier stored at path, creating and
// storing one on the first boot. The framework only restores a saved state into
// a machine with the identifier it was saved from, so a Linux guest needs the
// same one on every boot; a macOS guest keeps its own in the same file.
func genericMachineID(path string) (*vz.GenericMachineIdentifier, error) {
	if _, err := os.Stat(path); err == nil {
		id, err := vz.NewGenericMachineIdentifierWithDataPath(path)
		if err != nil {
			return nil, fmt.Errorf("machine identifier: %w", err)
		}
		return id, nil
	}
	id, err := vz.NewGenericMachineIdentifier()
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, id.DataRepresentation(), 0o600); err != nil {
		return nil, err
	}
	return id, nil
}

// linuxBootLoader returns the kernel boot loader for a direct boot, else a UEFI
// loader whose variable store is created on first boot.
func linuxBootLoader(plan vzhost.LinuxBoot) (vz.BootLoader, error) {
	if plan.Direct() {
		opts := []vz.LinuxBootLoaderOption{vz.WithCommandLine(plan.Cmdline)}
		if plan.Initrd != "" {
			opts = append(opts, vz.WithInitrd(plan.Initrd))
		}
		return vz.NewLinuxBootLoader(plan.Kernel, opts...)
	}
	var vars *vz.EFIVariableStore
	var err error
	if _, serr := os.Stat(plan.EFIVars); serr == nil {
		vars, err = vz.NewEFIVariableStore(plan.EFIVars)
	} else {
		vars, err = vz.NewEFIVariableStore(plan.EFIVars, vz.WithCreatingEFIVariableStore())
	}
	if err != nil {
		return nil, fmt.Errorf("EFI variable store: %w", err)
	}
	return vz.NewEFIBootLoader(vz.WithEFIVariableStore(vars))
}

// attachConsole logs the guest's serial console (hvc0) to the file at path.
func attachConsole(cfg *vz.VirtualMachineConfiguration, path string) error {
	att, err := vz.NewFileSerialPortAttachment(path, true)
	if err != nil {
		return err
	}
	port, err := vz.NewVirtioConsoleDeviceSerialPortConfiguration(att)
	if err != nil {
		return err
	}
	cfg.SetSerialPortsVirtualMachineConfiguration([]*vz.VirtioConsoleDeviceSerialPortConfiguration{port})
	return nil
}
