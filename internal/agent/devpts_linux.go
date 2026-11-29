package agent

import (
	"errors"
	"os"
	"sync"
	"syscall"
)

var devptsOnce sync.Once

// preparePTY makes sure the guest can allocate pseudo-terminals. A bare
// initramfs mounts devtmpfs on /dev but not devpts, and without devpts opening
// /dev/ptmx fails even though the node exists; mount it once, the way a
// distribution's init would.
func preparePTY() {
	devptsOnce.Do(func() {
		if _, err := os.Stat("/dev/pts/ptmx"); err == nil {
			return
		}
		_ = os.MkdirAll("/dev/pts", 0o755) //nolint:gosec // standard mount point mode
		if err := syscall.Mount("devpts", "/dev/pts", "devpts", 0, "ptmxmode=0666,mode=0620"); err != nil && !errors.Is(err, syscall.EBUSY) {
			return
		}
		if _, err := os.Lstat("/dev/ptmx"); err != nil {
			_ = os.Symlink("pts/ptmx", "/dev/ptmx")
		}
	})
}
