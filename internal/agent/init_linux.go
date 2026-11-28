package agent

import (
	"fmt"
	"os"
	"syscall"
)

// InitSystem prepares a bare initramfs when the agent runs as PID 1: it
// mounts the pseudo filesystems, attaches the console and sets a PATH.
func InitSystem() error {
	if os.Getenv("PATH") == "" {
		_ = os.Setenv("PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	}
	mounts := []struct{ src, dst, fstype string }{
		{"devtmpfs", "/dev", "devtmpfs"},
		{"proc", "/proc", "proc"},
		{"sysfs", "/sys", "sysfs"},
		{"tmpfs", "/tmp", "tmpfs"},
	}
	for _, m := range mounts {
		_ = os.MkdirAll(m.dst, 0o755) //nolint:gosec // standard mount point modes
		if err := syscall.Mount(m.src, m.dst, m.fstype, 0, ""); err != nil && err != syscall.EBUSY {
			return fmt.Errorf("mount %s: %w", m.dst, err)
		}
	}
	// The kernel's own stdio may point nowhere in an initramfs without a
	// /dev/console node; reattach so boot messages reach the display.
	if c, err := os.OpenFile("/dev/console", os.O_RDWR, 0); err == nil {
		for fd := 0; fd < 3; fd++ {
			_ = syscall.Dup3(int(c.Fd()), fd, 0) //nolint:gosec // small fd numbers
		}
	}
	return nil
}
