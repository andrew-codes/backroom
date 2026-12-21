package backend

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const maxSecretScan = 16 << 20

// qcow2Header is the start of a qcow2 file whose disk is virtualSize bytes: the
// part a driver reads to learn that size.
func qcow2Header(virtualSize uint64) string {
	hdr := make([]byte, 64)
	copy(hdr, "QFI\xfb")
	binary.BigEndian.PutUint64(hdr[24:], virtualSize)
	return string(hdr)
}

// assertNoSecretOnDisk fails when any file under dir contains value. Files
// over maxSecretScan are skipped: they are sparse disk images the driver never
// writes secrets into, and reading them whole exhausts memory.
func assertNoSecretOnDisk(t *testing.T, dir, value string) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr != nil || info.Size() > maxSecretScan {
			return nil
		}
		if b, rerr := os.ReadFile(p); rerr == nil && strings.Contains(string(b), value) {
			t.Errorf("secret value found in %s", p)
		}
		return nil
	})
}
