package backend

import (
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"github.com/andrew-codes/backroom/internal/qemu"
)

// pidAlive checks the process exists and is our qemu, not a recycled pid.
// macOS has no /proc, so the command line comes from ps.
func pidAlive(pid int, dir string) bool {
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output() //nolint:gosec // fixed binary, numeric pid
	return err == nil && strings.Contains(string(out), dir)
}

func killPID(pid int) { _ = syscall.Kill(pid, syscall.SIGKILL) }

// hardwareAccel is HVF, Apple's Hypervisor.framework, available on every
// supported Mac.
func hardwareAccel() string { return qemu.AccelHVF }

// qemuEnv is added to the environment of every qemu process. QEMU daemonizes
// with fork() after Cocoa and Hypervisor.framework code ran, and the Objective-C
// runtime then aborts the process the first time it forks or initializes a
// class again (saving a guest to a file does). Turning the check off is
// QEMU's own advice for this.
var qemuEnv = []string{"OBJC_DISABLE_INITIALIZE_FORK_SAFETY=YES"}
