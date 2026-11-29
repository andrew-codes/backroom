//go:build windows

package remote

import (
	"context"
	"errors"
	"io"
)

// libvirtDialConsole is not available on Windows: virsh console needs a pty.
func libvirtDialConsole(context.Context, *Libvirt, []string) (io.ReadWriteCloser, error) {
	return nil, errors.New("the libvirt agent channel needs a Unix host: virsh console runs on a pty, which Windows lacks")
}
