//go:build !linux && !darwin

package backend

// optionalDrivers is empty: only the platform default exists here.
func optionalDrivers() map[string]Factory { return map[string]Factory{} }
