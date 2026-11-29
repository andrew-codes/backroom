//go:build linux || darwin

package backend

import "github.com/andrew-codes/backroom/internal/config"

// optionalDrivers are the drivers besides the platform default that this
// platform can offer to a definition's backend field.
func optionalDrivers() map[string]Factory {
	out := map[string]Factory{config.BackendQEMU: newQEMUDefault}
	for name, f := range containerDrivers() {
		out[name] = f
	}
	addPlatformDrivers(out)
	return out
}
