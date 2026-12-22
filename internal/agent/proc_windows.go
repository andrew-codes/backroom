//go:build windows

package agent

import (
	"os/exec"
	"time"
)

// killGrace is how long a cancelled terminal command gets after Ctrl-C before
// it is terminated (see runOnConsole).
const killGrace = 3 * time.Second

// stopOnCancel keeps exec's default for a cancelled command: it is killed at
// once. The wait for its output is copyOutput's.
func stopOnCancel(*exec.Cmd) {}
