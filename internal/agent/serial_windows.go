package agent

import "os"

// OpenSerial opens a serial port such as \\.\COM1. Hyper-V exposes the
// guest's COM1 to the host as a named pipe, and a virtual port carries bytes
// untouched, so no line settings are needed.
func OpenSerial(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // device chosen by the image
}
