package backend

import (
	"os"
	"time"
)

// EnvBootTimeout overrides how long Start waits for the guest agent.
const EnvBootTimeout = "BACKROOM_BOOT_TIMEOUT"

const defaultBootTimeout = 2 * time.Minute

func bootTimeout() time.Duration {
	if v := os.Getenv(EnvBootTimeout); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return defaultBootTimeout
}
