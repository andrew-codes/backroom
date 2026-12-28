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

// ownGroup starts the command in a process group of its own. A signal that the
// command sends to its group, as the shell's kill 0 does, then reaches only the
// processes of the command, and not the agent or a guest's PID 1, which share
// the agent's group (decision 0085).
//
// A cancelled context stops that group (shell pipelines and children included)
// with SIGTERM, then kills the leader if it lingers.
func ownGroup(cmd *exec.Cmd) {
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
