package agent

import (
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// VsockListener accepts host connections to a virtio socket port in a Linux guest.
type VsockListener struct{ fd int }

var _ Acceptor = (*VsockListener)(nil)

// ListenVsock listens on a vsock port of any CID. It needs the guest kernel's
// virtio-vsock support (vsock and virtio_vsock, built in or loaded).
func ListenVsock(port uint32) (*VsockListener, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("vsock socket: %w (does the guest kernel have virtio vsock?)", err)
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port}); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("vsock bind port %d: %w", port, err)
	}
	if err := unix.Listen(fd, 16); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("vsock listen: %w", err)
	}
	return &VsockListener{fd: fd}, nil
}

// Accept waits for the next connection.
func (l *VsockListener) Accept() (io.ReadWriteCloser, error) {
	nfd, _, err := unix.Accept4(l.fd, unix.SOCK_CLOEXEC)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(nfd), "vsock-conn"), nil //nolint:gosec // fd from accept is small and valid
}

// Close stops listening.
func (l *VsockListener) Close() error { return unix.Close(l.fd) }
