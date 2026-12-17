//go:build windows

package cli

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Not in golang.org/x/sys/windows: NtQueryVolumeInformationFile with the
// FileFsDeviceInformation class, its result, and the device type of NUL.
var ntQueryVolumeInformationFile = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtQueryVolumeInformationFile")

const (
	fileFsDeviceInformation = 4
	fileDeviceNull          = 0x15
)

type fsDeviceInformation struct {
	DeviceType      uint32
	Characteristics uint32
}

// isDevNull reports whether f is the null device (NUL), which a script or a CI
// job often hands a command as its stdin: there is nothing to forward.
//
// os.SameFile cannot tell on Windows: a pipe, a console and NUL have no file
// id, so SameFile reports every pipe and console as NUL. The device type of the
// handle is exact: only NUL is FILE_DEVICE_NULL (a pipe is
// FILE_DEVICE_NAMED_PIPE, a console FILE_DEVICE_CONSOLE). A failed query
// counts as not NUL: forwarding NUL only costs an empty input.
func isDevNull(f *os.File) bool {
	var iosb windows.IO_STATUS_BLOCK
	var info fsDeviceInformation
	status, _, _ := ntQueryVolumeInformationFile.Call(f.Fd(),
		uintptr(unsafe.Pointer(&iosb)), uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info), fileFsDeviceInformation) //nolint:gosec // the system call's out parameters
	return status == 0 && info.DeviceType == fileDeviceNull
}
