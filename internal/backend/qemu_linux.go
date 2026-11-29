package backend

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/andrew-codes/backroom/internal/qemu"
)

// Default returns the QEMU/KVM driver. State lives under paths.Home.
func Default() (Backend, error) { return newQEMUDefault() }

// pidAlive checks the process exists and is our qemu, not a recycled pid.
func pidAlive(pid int, dir string) bool {
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)) //nolint:gosec // numeric pid
	return err == nil && bytes.Contains(cmdline, []byte(dir))
}

func killPID(pid int) { _ = syscall.Kill(pid, syscall.SIGKILL) }

// hardwareAccel is KVM when /dev/kvm is openable, else software emulation.
func hardwareAccel() string {
	if f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0); err == nil {
		_ = f.Close()
		return qemu.AccelKVM
	}
	return qemu.AccelTCG
}

// qemuEnv is added to the environment of every qemu process; Linux needs nothing.
var qemuEnv []string
