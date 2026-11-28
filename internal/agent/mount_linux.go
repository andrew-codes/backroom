package agent

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// runMount mounts req.Source of type req.FSType on req.Path, creating the
// directory first. Guests mount host shares this way (virtio 9p), with no
// mount binary needed in the image.
func runMount(req Request) error {
	if req.Path == "" || req.Source == "" || req.FSType == "" {
		return errors.New("mount: source, fstype and path are required")
	}
	if err := os.MkdirAll(req.Path, 0o755); err != nil { //nolint:gosec // a mount point
		return err
	}
	var flags uintptr
	if req.ReadOnly {
		flags |= syscall.MS_RDONLY
	}
	if err := syscall.Mount(req.Source, req.Path, req.FSType, flags, req.Options); err != nil {
		return fmt.Errorf("mount %s on %s: %w (does the guest kernel have %s?)", req.Source, req.Path, err, req.FSType)
	}
	return nil
}
