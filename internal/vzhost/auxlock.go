package vzhost

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/andrew-codes/backroom/internal/vzstore"
)

// The restore that builds a base image runs in Apple's virtual machine service,
// which can keep the auxiliary storage locked for a moment after the installer
// has returned. A start in that moment fails with "Failed to lock auxiliary
// storage", so a base image's start waits for the lock first.

// defaultLockWait is far longer than the release takes, so that reaching it
// means something else is holding the image.
const defaultLockWait = time.Minute

// waitForAuxiliaryStorage returns once nothing holds the lock on the auxiliary
// storage of the image in dir. A signal ends the wait: until the guest runs,
// nothing else reads env.Signals.
func waitForAuxiliaryStorage(env Env, dir string) error {
	path := filepath.Join(dir, vzstore.AuxFile)
	limit := env.LockWait
	if limit == 0 {
		limit = defaultLockWait
	}
	deadline := time.After(limit)
	tick := time.NewTicker(env.Poll)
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
			return fmt.Errorf("%s is still locked after %s: something else is using the image, such as a restore or a guest that has not ended; `lsof` on that file may name it", path, limit)
		case <-tick.C:
		}
	}
}

func afterAuxiliaryStorage(env Env, boot bootFunc) bootFunc {
	return func(dir string, sp vzstore.Spec) (Machine, error) {
		if err := waitForAuxiliaryStorage(env, dir); err != nil {
			return nil, err
		}
		return boot(dir, sp)
	}
}
