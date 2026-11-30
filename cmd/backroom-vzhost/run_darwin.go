//go:build darwin && arm64 && cgo

package main

/*
#cgo darwin CFLAGS: -mmacosx-version-min=13 -x objective-c -fobjc-arc
#cgo darwin LDFLAGS: -framework Cocoa -framework Virtualization -framework IOSurface
#include <stdlib.h>
#include "screen_darwin.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"net"
	"reflect"
	"unsafe"

	"github.com/Code-Hex/vz/v3"

	"github.com/andrew-codes/backroom/internal/vzctl"
	"github.com/andrew-codes/backroom/internal/vzhost"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// machine adapts a vz.VirtualMachine to vzhost.Machine.
type machine struct {
	vm      *vz.VirtualMachine
	cfg     *vz.VirtualMachineConfiguration
	spec    vzstore.Spec
	stopped chan struct{}
}

// watch closes stopped once the guest stops or fails.
func (m *machine) watch() {
	for st := range m.vm.StateChangedNotify() {
		if st == vz.VirtualMachineStateStopped || st == vz.VirtualMachineStateError {
			close(m.stopped)
			return
		}
	}
}

var _ vzhost.Machine = (*machine)(nil)

func (m *machine) State() string { return stateName(m.vm.State()) }

func (m *machine) RequestStop() (bool, error) {
	if !m.vm.CanRequestStop() {
		return false, nil
	}
	return m.vm.RequestStop()
}

func (m *machine) ForceStop() error {
	if !m.vm.CanStop() {
		return nil
	}
	return m.vm.Stop()
}

func (m *machine) Pause() error {
	if !m.vm.CanPause() {
		return errors.New("the virtualization framework cannot pause this guest")
	}
	return m.vm.Pause()
}

func (m *machine) Resume() error {
	if !m.vm.CanResume() {
		return errors.New("the virtualization framework cannot resume this guest")
	}
	return m.vm.Resume()
}

// SaveState writes the paused guest's memory and device state to path. The
// framework refuses configurations it cannot save; that error is returned.
func (m *machine) SaveState(path string) error {
	ok, err := m.cfg.ValidateSaveRestoreSupport()
	if err != nil {
		return fmt.Errorf("this guest cannot be saved: %w", err)
	}
	if !ok {
		return errors.New("this guest's configuration cannot be saved by the virtualization framework")
	}
	return m.vm.SaveMachineStateToPath(path)
}

func (m *machine) Stopped() <-chan struct{} { return m.stopped }

func (m *machine) Dial(port uint32) (net.Conn, error) {
	devs := m.vm.SocketDevices()
	if len(devs) == 0 {
		return nil, errors.New("no virtio socket device")
	}
	return devs[0].Connect(port)
}

func (m *machine) Screenshot() ([]byte, error) {
	var out *C.uchar
	var n C.size_t
	var errbuf [256]C.char
	direct := C.int(0)
	if m.spec.Linux() {
		direct = 1
	}
	rc := C.bk_screenshot(vmPointer(m.vm), C.int(m.spec.Width), C.int(m.spec.Height), direct, &out, &n, &errbuf[0], C.size_t(len(errbuf)))
	if rc != 0 {
		return nil, errors.New(C.GoString(&errbuf[0]))
	}
	defer C.free(unsafe.Pointer(out))
	return C.GoBytes(unsafe.Pointer(out), C.int(n)), nil
}

func (m *machine) Key(k vzctl.Key, flags uint64) error {
	if k.Shift {
		flags |= vzctl.ModShift
	}
	chars := C.CString(k.Chars)
	defer C.free(unsafe.Pointer(chars))
	C.bk_key(vmPointer(m.vm), C.int(m.spec.Width), C.int(m.spec.Height), C.ushort(k.Code), C.ulong(flags), chars)
	return nil
}

// Pointer coordinates map directly: the offscreen view is one point per guest pixel.
func (m *machine) Pointer(click bool, x, y int) error {
	if err := vzhost.CheckPoint(x, y, m.spec.Width, m.spec.Height); err != nil {
		return err
	}
	kind := C.int(0)
	if click {
		kind = 1
	}
	C.bk_pointer(vmPointer(m.vm), C.int(m.spec.Width), C.int(m.spec.Height), kind, C.double(x), C.double(y))
	return nil
}

// vmPointer returns the VZVirtualMachine behind vm. go-vz keeps it in an
// unexported field of an internal type, so it is read by reflection; the
// version is pinned in go.mod.
func vmPointer(vm *vz.VirtualMachine) unsafe.Pointer {
	f := reflect.ValueOf(vm).Elem().FieldByName("pointer").Elem().FieldByName("_ptr")
	return reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem().Interface().(unsafe.Pointer) //nolint:gosec // see doc comment
}

func stateName(s vz.VirtualMachineState) string {
	switch s {
	case vz.VirtualMachineStateRunning:
		return vzhost.StateRunning
	case vz.VirtualMachineStateStopped:
		return vzhost.StateStopped
	case vz.VirtualMachineStateStarting, vz.VirtualMachineStateResuming:
		return "starting"
	case vz.VirtualMachineStateStopping:
		return "stopping"
	case vz.VirtualMachineStatePaused, vz.VirtualMachineStatePausing:
		return "paused"
	case vz.VirtualMachineStateError:
		return vzhost.StateError
	default:
		return "unknown"
	}
}
