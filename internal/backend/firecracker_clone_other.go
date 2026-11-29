//go:build !linux

package backend

import "os"

// reflink reports false: the caller makes a plain sparse copy.
func reflink(*os.File, *os.File) bool { return false }
