//go:build linux || darwin

package backend

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// cloneFile copies src to dst. It makes a copy-on-write reflink where the
// filesystem can (btrfs, XFS with reflink, APFS), so a snapshot or branch of a
// big disk costs no space and no time; elsewhere it makes a sparse copy, which
// costs the space the guest has written. dst is created atomically: a failed
// copy leaves nothing behind.
func cloneFile(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // paths built by the driver
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".clone-*")
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if !reflink(tmp, in) {
		if err := sparseCopy(tmp, in, fi.Size()); err != nil {
			return err
		}
	}
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return err
	}
	done = true
	return nil
}

// sparseBlock is the unit in which sparseCopy looks for holes.
const sparseBlock = 64 << 10

// sparseCopy copies size bytes of in to out and leaves a hole wherever the
// source has a whole block of zeros, so a mostly empty disk stays small.
func sparseCopy(out, in *os.File, size int64) error {
	buf := make([]byte, sparseBlock)
	var off int64
	for {
		n, err := io.ReadFull(in, buf)
		if n > 0 {
			if allZero(buf[:n]) {
				off += int64(n)
			} else {
				if _, werr := out.WriteAt(buf[:n], off); werr != nil {
					return werr
				}
				off += int64(n)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			return err
		}
	}
	return out.Truncate(size)
}

// zeroBlock is what a block of a hole reads as.
var zeroBlock [sparseBlock]byte

// allZero reports whether b, at most a sparseBlock, holds only zeros.
func allZero(b []byte) bool { return bytes.Equal(b, zeroBlock[:len(b)]) }
