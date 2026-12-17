//go:build !windows

package cli

import "os"

// isDevNull reports whether f is the null device, which a script or a CI job
// often hands a command as its stdin: there is nothing to forward.
func isDevNull(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err == nil && os.SameFile(fi, null)
}
