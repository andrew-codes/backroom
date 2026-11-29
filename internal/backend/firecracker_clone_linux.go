package backend

import (
	"os"

	"golang.org/x/sys/unix"
)

// reflink asks the filesystem for a copy-on-write copy of in into out.
func reflink(out, in *os.File) bool {
	return unix.IoctlFileClone(int(out.Fd()), int(in.Fd())) == nil //nolint:gosec // file descriptors fit an int
}
