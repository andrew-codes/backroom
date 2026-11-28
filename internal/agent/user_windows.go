package agent

import (
	"errors"
	"os/exec"
)

// setUser rejects a user: the Windows agent runs commands as its own account.
func setUser(_ *exec.Cmd, name string) ([]string, error) {
	if name == "" {
		return nil, nil
	}
	return nil, errors.New("exec: running as another user is not supported in Windows guests")
}
