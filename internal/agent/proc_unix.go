//go:build !windows

package agent

import (
	"os/exec"
	"syscall"
	"time"
)

// killGrace is how long a cancelled command gets after SIGTERM before its
// leader is killed outright.
const killGrace = 3 * time.Second

// stopOnCancel makes a cancelled context stop the command's whole process
// group (shell pipelines and children included) with SIGTERM, then kill the
// leader if it lingers.
func stopOnCancel(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil { // setUser may have set the credentials
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = killGrace
}
