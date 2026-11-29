//go:build !linux && !darwin && !windows

package backend

// optionalDrivers is empty: only the platform default exists here.
func optionalDrivers() map[string]Factory { return map[string]Factory{} }
