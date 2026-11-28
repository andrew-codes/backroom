//go:build !darwin && !windows && !linux

package backend

// Default reports that this platform has no driver.
func Default() (Backend, error) { return nil, ErrUnsupportedPlatform }
