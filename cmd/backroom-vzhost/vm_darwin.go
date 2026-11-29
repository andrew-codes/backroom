//go:build darwin && arm64 && cgo

package main

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"

	"github.com/Code-Hex/vz/v3"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/vzhost"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// platformFor builds the macOS platform from the files in dir.
func platformFor(dir string) (*vz.MacPlatformConfiguration, error) {
	hw, err := vz.NewMacHardwareModelWithDataPath(filepath.Join(dir, vzstore.HWModelFile))
	if err != nil {
		return nil, fmt.Errorf("hardware model: %w", err)
	}
	if !hw.Supported() {
		return nil, fmt.Errorf("hardware model is not supported on this host")
	}
	mid, err := vz.NewMacMachineIdentifierWithDataPath(filepath.Join(dir, vzstore.MachineIDFile))
	if err != nil {
		return nil, fmt.Errorf("machine identifier: %w", err)
	}
	aux, err := vz.NewMacAuxiliaryStorage(filepath.Join(dir, vzstore.AuxFile))
	if err != nil {
		return nil, fmt.Errorf("auxiliary storage: %w", err)
	}
	return vz.NewMacPlatformConfiguration(
		vz.WithMacHardwareModel(hw),
		vz.WithMacMachineIdentifier(mid),
		vz.WithMacAuxiliaryStorage(aux),
	)
}

// buildConfig assembles the full machine configuration for the VM in dir.
func buildConfig(dir string, sp vzstore.Spec) (*vz.VirtualMachineConfiguration, error) {
	if sp.Linux() {
		return buildLinuxConfig(dir, sp)
	}
	platform, err := platformFor(dir)
	if err != nil {
		return nil, err
	}
	boot, err := vz.NewMacOSBootLoader()
	if err != nil {
		return nil, err
	}
	cfg, err := vz.NewVirtualMachineConfiguration(boot, sp.CPUs, sp.Memory)
	if err != nil {
		return nil, err
	}
	cfg.SetPlatformVirtualMachineConfiguration(platform)

	gfx, err := vz.NewMacGraphicsDeviceConfiguration()
	if err != nil {
		return nil, err
	}
	disp, err := vz.NewMacGraphicsDisplayConfiguration(int64(sp.Width), int64(sp.Height), int64(sp.PPI))
	if err != nil {
		return nil, err
	}
	gfx.SetDisplays(disp)
	cfg.SetGraphicsDevicesVirtualMachineConfiguration([]vz.GraphicsDeviceConfiguration{gfx})

	att, err := vz.NewDiskImageStorageDeviceAttachment(filepath.Join(dir, vzstore.DiskFile), false)
	if err != nil {
		return nil, err
	}
	blk, err := vz.NewVirtioBlockDeviceConfiguration(att)
	if err != nil {
		return nil, err
	}
	cfg.SetStorageDevicesVirtualMachineConfiguration([]vz.StorageDeviceConfiguration{blk})

	if err := configureNetwork(cfg, sp); err != nil {
		return nil, err
	}

	kb, err := vz.NewMacKeyboardConfiguration()
	if err != nil {
		return nil, err
	}
	cfg.SetKeyboardsVirtualMachineConfiguration([]vz.KeyboardConfiguration{kb})
	tp, err := vz.NewMacTrackpadConfiguration()
	if err != nil {
		return nil, err
	}
	cfg.SetPointingDevicesVirtualMachineConfiguration([]vz.PointingDeviceConfiguration{tp})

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

	if len(sp.Mounts) > 0 {
		fs, err := fsDevice(sp.Mounts)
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

// fsDevice exposes the mounts under the guest's automount tag, each in a
// directory named after the host directory's base name.
func fsDevice(mounts []vzstore.Mount) (*vz.VirtioFileSystemDeviceConfiguration, error) {
	tag, err := vz.MacOSGuestAutomountTag()
	if err != nil {
		return nil, err
	}
	return shareDevice(tag, mounts)
}

// shareDevice builds a virtio-fs device that serves mounts under tag.
func shareDevice(tag string, mounts []vzstore.Mount) (*vz.VirtioFileSystemDeviceConfiguration, error) {
	named, err := vzhost.Shares(mounts)
	if err != nil {
		return nil, err
	}
	shares := map[string]*vz.SharedDirectory{}
	for name, m := range named {
		sd, err := vz.NewSharedDirectory(m.Source, m.ReadOnly)
		if err != nil {
			return nil, err
		}
		shares[name] = sd
	}
	share, err := vz.NewMultipleDirectoryShare(shares)
	if err != nil {
		return nil, err
	}
	dev, err := vz.NewVirtioFileSystemDeviceConfiguration(tag)
	if err != nil {
		return nil, err
	}
	dev.SetDirectoryShare(share)
	return dev, nil
}

// setMAC gives the guest the network address fixed at create, so the host can
// find its lease. A VM without one keeps the framework's random address.
func setMAC(nic *vz.VirtioNetworkDeviceConfiguration, mac string) error {
	if mac == "" {
		return nil
	}
	hw, err := net.ParseMAC(mac)
	if err != nil {
		return fmt.Errorf("mac address: %w", err)
	}
	addr, err := vz.NewMACAddress(hw)
	if err != nil {
		return err
	}
	nic.SetMACAddress(addr)
	return nil
}

// configureNetwork gives the guest one NAT network device, or none at all when
// the definition sets network.mode to none. The guest agent runs over vsock, so
// a guest without a device still takes exec.
func configureNetwork(cfg *vz.VirtualMachineConfiguration, sp vzstore.Spec) error {
	if sp.Network == config.NetworkNone {
		cfg.SetNetworkDevicesVirtualMachineConfiguration(nil)
		return nil
	}
	nat, err := vz.NewNATNetworkDeviceAttachment()
	if err != nil {
		return err
	}
	nic, err := vz.NewVirtioNetworkDeviceConfiguration(nat)
	if err != nil {
		return err
	}
	if err := setMAC(nic, sp.MAC); err != nil {
		return err
	}
	cfg.SetNetworkDevicesVirtualMachineConfiguration([]*vz.VirtioNetworkDeviceConfiguration{nic})
	return nil
}
