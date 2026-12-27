package vzhost

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/andrew-codes/backroom/internal/vzctl"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// A macOS guest runs in Apple's virtual machine service, which can keep the
// auxiliary storage locked for a moment after the process that used it is done:
// after the restore that builds a base image, and after a host process that
// ended with its guest paused, as a save does. A start in that moment fails
// with "Failed to lock auxiliary storage", so every start waits for the lock.

// Both limits are far longer than the release takes, so that reaching one means
// something else is holding the file. Only a VM's start has a driver waiting for
// it.
const (
	imageLockWait = time.Minute
	vmLockWait    = vzctl.HostStartTimeout / 2
)

// lockPoll keeps the wait close to the time the release takes: 30 to 105 ms
// after a save, longest for a guest that uses much memory.
const lockPoll = 50 * time.Millisecond

// waitForAuxiliaryStorage returns once nothing holds the lock on the auxiliary
// storage of the machine in dir. A Linux guest has none, so it never waits. A
// signal ends the wait: until the guest runs, nothing else reads env.Signals.
func waitForAuxiliaryStorage(env Env, limit time.Duration, dir string) error {
	path := filepath.Join(dir, vzstore.AuxFile)
	if env.LockWait != 0 {
		limit = env.LockWait
	}
	deadline := time.After(limit)
	tick := time.NewTicker(min(env.Poll, lockPoll))
	defer tick.Stop()
	for waiting := false; ; {
		held, err := fileLocked(path)
		if err != nil {
			return fmt.Errorf("auxiliary storage: %w", err)
		}
		if !held {
			return nil
		}
		if !waiting {
			waiting = true
			_, _ = fmt.Fprintf(env.Stderr, "backroom-vzhost: waiting for the lock on %s\n", path)
		}
		select {
		case <-env.Signals:
			return fmt.Errorf("interrupted while waiting for the lock on %s", path)
		case <-deadline:
			return fmt.Errorf("%s is still locked after %s: something else is using it, such as an image restore or a guest that has not ended; `lsof` on that file may name it", path, limit)
		case <-tick.C:
		}
	}
}

func afterAuxiliaryStorage(env Env, limit time.Duration, boot bootFunc) bootFunc {
	return func(dir string, sp vzstore.Spec) (Machine, error) {
		if err := waitForAuxiliaryStorage(env, limit, dir); err != nil {
			return nil, err
		}
		return boot(dir, sp)
	}
}
