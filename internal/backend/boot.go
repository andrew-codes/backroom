package backend

import (
	"os"
	"time"
)

// EnvBootTimeout overrides how long Start waits for the guest agent.
const EnvBootTimeout = "BACKROOM_BOOT_TIMEOUT"

const defaultBootTimeout = 2 * time.Minute

// defaultWindowsBootTimeout is how long Start waits for a Windows guest when
// BACKROOM_BOOT_TIMEOUT is not set; Windows boots slowly.
const defaultWindowsBootTimeout = 10 * time.Minute

func bootTimeout() time.Duration {
	if v := os.Getenv(EnvBootTimeout); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return defaultBootTimeout
}

// bootTimeoutFor is how long Start waits for the guest agent of a guest of
// this OS: the BACKROOM_BOOT_TIMEOUT override if set, else longer for Windows.
func bootTimeoutFor(guestOS string) time.Duration {
	if os.Getenv(EnvBootTimeout) == "" && guestOS == "windows" {
		return defaultWindowsBootTimeout
	}
	return bootTimeout()
}
