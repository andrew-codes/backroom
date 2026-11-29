package backend

import "github.com/andrew-codes/backroom/internal/config"

func init() {
	extraDrivers[config.BackendFirecracker] = newFirecrackerDefault
}
