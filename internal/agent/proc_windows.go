//go:build windows

package agent

import (
	"os/exec"
	"time"
)

const killGrace = 3 * time.Second

// stopOnCancel keeps the default of killing the command when the context ends,
// and bounds the wait for output pipes a grandchild may still hold open.
func stopOnCancel(cmd *exec.Cmd) {
	cmd.WaitDelay = killGrace
}
