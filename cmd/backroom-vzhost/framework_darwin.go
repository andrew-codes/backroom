//go:build darwin && arm64 && cgo

package main

/*
#cgo darwin CFLAGS: -mmacosx-version-min=13 -x objective-c -fobjc-arc
#cgo darwin LDFLAGS: -framework Cocoa -framework Virtualization -framework IOSurface -framework Metal -framework QuartzCore
#include "screen_darwin.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"

	"github.com/Code-Hex/vz/v4"

	"github.com/andrew-codes/backroom/internal/vzhost"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// framework implements vzhost.Framework with Apple's Virtualization framework.
type framework struct{}

func (framework) LatestRestoreURL() (string, error) {
	return vz.GetLatestSupportedMacOSRestoreImageURL()
}

func (framework) NewMachineID() ([]byte, error) {
	id, err := vz.NewMacMachineIdentifier()
	if err != nil {
		return nil, err
	}
	return id.DataRepresentation(), nil
}

func (framework) LoadRestore(path string) (vzhost.RestoreInfo, error) {
	img, err := vz.LoadMacOSRestoreImageFromPath(path)
	if err != nil {
		return vzhost.RestoreInfo{}, err
	}
	info := vzhost.RestoreInfo{Build: img.BuildVersion(), Version: img.OperatingSystemVersion().String(), URL: img.URL()}
	req := img.MostFeaturefulSupportedConfiguration()
	if req == nil {
		return info, nil
	}
	hw := req.HardwareModel()
	info.HWModel = hw.DataRepresentation()
	info.MinCPUs, info.MinMem = req.MinimumSupportedCPUCount(), req.MinimumSupportedMemorySize()
	info.CanBoot = hw.Supported()
	return info, nil
}

func (framework) CreateAux(path string, hwModel []byte) error {
	hw, err := vz.NewMacHardwareModelWithData(hwModel)
	if err != nil {
		return err
	}
	_, err = vz.NewMacAuxiliaryStorage(path, vz.WithCreatingMacAuxiliaryStorage(hw))
	return err
}

func (framework) Install(ipsw, dir string, sp vzstore.Spec, progress func(float64)) error {
	cfg, err := buildConfig(dir, sp)
	if err != nil {
		return err
	}
	vm, err := vz.NewVirtualMachine(cfg)
	if err != nil {
		return err
	}
	inst, err := vz.NewMacOSInstaller(vm, ipsw)
	if err != nil {
		return err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				progress(inst.FractionCompleted())
			}
		}
	}()
	return inst.Install(context.Background())
}

func (framework) Boot(dir string, sp vzstore.Spec, from string, commit func() error) (vzhost.Machine, error) {
	cfg, err := buildConfig(dir, sp)
	if err != nil {
		return nil, err
	}
	vm, err := vz.NewVirtualMachine(cfg)
	if err != nil {
		return nil, err
	}
	if from == "" {
		if err := vm.Start(); err != nil {
			return nil, err
		}
	} else if err := restoreSaved(vm, from, commit); err != nil {
		return nil, err
	}
	return newMachine(vm, cfg, sp)
}

func newMachine(vm *vz.VirtualMachine, cfg *vz.VirtualMachineConfiguration, sp vzstore.Spec) (*machine, error) {
	m := &machine{vm: vm, cfg: cfg, spec: sp, stopped: make(chan struct{})}
	if err := m.watch(); err != nil {
		return nil, errors.Join(vzhost.ErrStartedThenFailed, err, vm.Stop())
	}
	return m, nil
}

func (framework) HostVersion() (string, error) {
	return syscall.Sysctl("kern.osproductversion")
}

func (framework) BootProvisioned(dir string, sp vzstore.Spec, account vzhost.Account) (vzhost.Machine, error) {
	opts, err := vz.NewMacGuestProvisioningOptions(account.FullName, account.User, account.Password,
		vz.WithGuestAutomaticLogin(true), vz.WithGuestRemoteLogin(true))
	if err != nil {
		return nil, fmt.Errorf("guest provisioning: %w", err)
	}
	cfg, err := buildConfig(dir, sp)
	if err != nil {
		return nil, err
	}
	vm, err := vz.NewVirtualMachine(cfg)
	if err != nil {
		return nil, err
	}
	if err := vm.Start(vz.WithGuestProvisioningOptions(opts)); err != nil {
		return nil, err
	}
	return newMachine(vm, cfg, sp)
}

// Loop runs the AppKit main loop. Headless, the app has the "prohibited"
// activation policy, so it can never take focus or show a Dock icon.
func (framework) Loop(m vzhost.Machine, sp vzstore.Spec, gui bool) error {
	mm, ok := m.(*machine)
	if !ok {
		return errors.New("unexpected machine type")
	}
	if gui {
		return mm.vm.StartGraphicApplication(float64(sp.Width)/2, float64(sp.Height)/2,
			vz.WithWindowTitle(sp.Name), vz.WithController(true))
	}
	C.bk_init_app(0)
	// Show the display in the offscreen view from the start, so the first
	// screenshot sees the screen instead of waiting for it to change. The call
	// needs the main queue, which bk_run_app serves.
	go C.bk_attach(vmPointer(mm.vm), C.int(sp.Width), C.int(sp.Height))
	C.bk_run_app()
	return fmt.Errorf("event loop ended")
}

// restoreSaved restores the machine state in file into the stopped vm and
// continues the guest. The framework leaves the guest paused after a restore;
// commit runs between the two, so the saved state is invalidated before the
// guest can write to its disk again.
func restoreSaved(vm *vz.VirtualMachine, file string, commit func() error) error {
	if err := vm.RestoreMachineStateFromURL(file); err != nil {
		return fmt.Errorf("restore the saved state: %w", err)
	}
	if !vm.CanResume() {
		return errors.New("the virtualization framework cannot resume the restored guest")
	}
	if err := commit(); err != nil {
		return fmt.Errorf("invalidate the saved state: %w", err)
	}
	return vm.Resume()
}
