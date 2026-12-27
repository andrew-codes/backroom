//go:build !windows

package backend

import (
	"time"

	"github.com/andrew-codes/backroom/internal/vzctl"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// newVZ builds only where something calls it: Default on macOS and the vz unit
// tests on Linux and macOS. On Windows nothing makes a vz driver.
func newVZ(st *vzstore.Store, sys vzSys) *vz {
	return &vz{store: st, sys: sys, stub: stub{name: "vz"}, timeouts: defaultVZTimeouts}
}

var defaultVZTimeouts = vzTimeouts{
	hostStart:  vzctl.HostStartTimeout,
	agentReady: 5 * time.Minute,
	stop:       2 * time.Minute,
	poll:       250 * time.Millisecond,
	agentPoll:  time.Second,
}
