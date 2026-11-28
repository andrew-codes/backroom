package backend

import (
	"os"

	"github.com/andrew-codes/backroom/internal/hyperv"
	"github.com/andrew-codes/backroom/internal/paths"
)

// Default returns the Hyper-V driver. State lives under paths.Home. The caller
// must be an Administrator or a member of Hyper-V Administrators.
func Default() (Backend, error) {
	home, err := paths.Home()
	if err != nil {
		return nil, err
	}
	ctl := hyperv.PowerShell{Runner: hyperv.ExecRunner{}}
	return newHyperV(home, os.Getenv(EnvHyperVSwitch), ctl, hyperv.DialPipe), nil
}
