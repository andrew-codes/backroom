//go:build linux

package backend

// containerDrivers is empty: Apple's container tool exists on macOS only.
func containerDrivers() map[string]Factory { return nil }
