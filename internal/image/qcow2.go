package image

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// QCOW2VirtualSize is the size the guest sees of the qcow2 disk that r starts
// at. It reads only the start of the header, so r can be a download.
func QCOW2VirtualSize(r io.Reader) (uint64, error) {
	hdr := make([]byte, 32)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return 0, fmt.Errorf("read qcow2 header: %w", err)
	}
	if string(hdr[:4]) != "QFI\xfb" {
		return 0, errors.New("not a qcow2 image")
	}
	return binary.BigEndian.Uint64(hdr[24:32]), nil
}
