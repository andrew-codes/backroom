//go:build windows

package backend

import (
	"errors"
	"os/exec"
)

// runContainerTTY is never reached: the container driver only exists on
// macOS. It keeps the package building on every OS.
func runContainerTTY(*exec.Cmd, containerIO) (int, error) {
	return 0, errors.New("a pseudo-terminal needs a Unix host")
}
