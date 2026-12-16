//go:build !windows

package wsl

// MarkWelcomeSeen does nothing off Windows, where there is no WSL to open a
// window.
func MarkWelcomeSeen() error { return nil }
