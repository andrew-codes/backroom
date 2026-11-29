//go:build !windows

package wsl

import "os/exec"

// detach does nothing off Windows, where wsl.exe does not exist; the runner
// only compiles there so the package builds everywhere.
func detach(*exec.Cmd) {}
