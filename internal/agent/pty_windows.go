//go:build windows

package agent

import (
	"io"
	"os/exec"
)

// ttySupported is false: the Windows agent has no pseudo-terminal.
const ttySupported = false

func runOnTerminal(*exec.Cmd, *execStream, Request, io.Writer, func(int)) (int, string) {
	return 127, "exec: a terminal is not supported by this guest agent"
}
