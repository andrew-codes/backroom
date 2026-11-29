package backend

import (
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/paths"
	"github.com/andrew-codes/backroom/internal/utm"
)

// addPlatformDrivers adds the optional drivers only macOS has: utm, which
// drives UTM's QEMU backend.
func addPlatformDrivers(m map[string]Factory) { m[config.BackendUTM] = newUTMDefault }

// newUTMDefault returns the utm driver with state under paths.Home.
func newUTMDefault() (Backend, error) {
	home, err := paths.Home()
	if err != nil {
		return nil, err
	}
	return newUTM(home, utm.Client{R: utm.OSAScript{}}, systemUTMHost{}), nil
}
