//go:build windows

package agent

import (
	"os/exec"
	"time"
)

// killGrace is how long a cancelled terminal command gets after Ctrl-C before
// it is terminated (see runOnConsole).
const killGrace = 3 * time.Second

// ownGroup does nothing on Windows, which has no signals to a group. A
// cancelled command gets exec's default: it is killed at once. The wait for its
// output is copyOutput's.
func ownGroup(*exec.Cmd) {}
