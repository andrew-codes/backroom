package agent

import (
	"context"
	"errors"
	"io"
	"syscall"
)

// Acceptor yields one connection at a time from the host, such as a vsock
// listener inside a guest.
type Acceptor interface {
	Accept() (io.ReadWriteCloser, error)
}

// ServeAccepted serves every connection from l with Serve, each in its own
// goroutine, until Accept fails with an error that is not transient. Use it
// where the host connects to the guest, as over virtio sockets, instead of a
// single serial line.
func ServeAccepted(ctx context.Context, l Acceptor) error {
	for {
		c, err := l.Accept()
		if err != nil {
			if errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.ECONNABORTED) {
				continue
			}
			return err
		}
		go func() {
			defer func() { _ = c.Close() }()
			_ = Serve(ctx, c)
		}()
	}
}
