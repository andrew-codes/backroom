package backend

import "github.com/andrew-codes/backroom/internal/config"

// addPlatformDrivers adds the optional drivers only macOS has: utm, which
// drives UTM's QEMU backend.
func addPlatformDrivers(m map[string]Factory) { m[config.BackendUTM] = newUTMDefault }
