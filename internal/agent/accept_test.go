package agent

import (
	"context"
	"errors"
	"io"
	"net"
	"syscall"
	"testing"
)

type pipeAcceptor struct {
	conns chan io.ReadWriteCloser
	errs  chan error
}

func (p pipeAcceptor) Accept() (io.ReadWriteCloser, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case err := <-p.errs:
		return nil, err
	}
}

func TestServeAccepted(t *testing.T) {
	p := pipeAcceptor{conns: make(chan io.ReadWriteCloser), errs: make(chan error, 3)}
	done := make(chan error, 1)
	go func() { done <- ServeAccepted(context.Background(), p) }()

	// Transient accept errors are retried.
	p.errs <- syscall.EINTR
	p.errs <- syscall.ECONNABORTED

	for range 2 { // each connection is served on its own
		host, guest := net.Pipe()
		p.conns <- guest
		c := Client{Dial: func(context.Context) (io.ReadWriteCloser, error) { return host, nil }}
		if err := c.Ping(context.Background()); err != nil {
			t.Fatalf("ping: %v", err)
		}
	}

	boom := errors.New("listener closed")
	p.errs <- boom
	if err := <-done; !errors.Is(err, boom) {
		t.Fatalf("want the fatal accept error, got %v", err)
	}
}
