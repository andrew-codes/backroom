//go:build darwin

package backend

import (
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/paths"
)

// containerDrivers offers Apple's container tool on macOS. Apple silicon and
// macOS 26 are checked by doctor, not here, so a definition that asks for it
// on an older host gets the install hint when it runs, not a missing backend.
func containerDrivers() map[string]Factory {
	return map[string]Factory{config.BackendContainer: func() (Backend, error) {
		home, err := paths.Home()
		if err != nil {
			return nil, err
		}
		return newContainerBackend(execContainerCLI{}, home), nil
	}}
}
