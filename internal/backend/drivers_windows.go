package backend

import "github.com/andrew-codes/backroom/internal/config"

// optionalDrivers are the drivers besides the platform default that this
// platform can offer to a definition's backend field: Linux guests as WSL 2
// distros, next to Hyper-V.
func optionalDrivers() map[string]Factory {
	return map[string]Factory{config.BackendWSL2: newWSL2Default}
}
