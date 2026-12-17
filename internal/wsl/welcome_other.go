//go:build !windows

package wsl

// MarkWelcomeSeen is nil off Windows, where there is no WSL to open a window;
// the wsl2 driver skips a nil one.
var MarkWelcomeSeen func() error
