//go:build !linux && !windows

package agent

// preparePTY does nothing: macOS allocates pseudo-terminals from devfs.
func preparePTY() {}
