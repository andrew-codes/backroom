//go:build !windows

package vzhost

import (
	"errors"
	"os"
	"syscall"
)

// fileLocked reports whether another open file holds a lock on path. A file
// that is not there is not locked: the framework reports it better.
func fileLocked(path string) (bool, error) {
	f, err := os.Open(path) //nolint:gosec // a file of the image directory
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Closing releases the lock this takes.
	defer func() { _ = f.Close() }()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) //nolint:gosec // a file descriptor fits an int
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	return false, err
}
