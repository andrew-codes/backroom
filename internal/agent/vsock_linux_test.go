package agent

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

// A vsock listener needs kernel support that CI runners and containers often
// lack; the accept loop it feeds is covered by TestServeAccepted.
func TestListenVsock(t *testing.T) {
	l, err := ListenVsock(1024)
	if err != nil {
		if errors.Is(err, unix.EAFNOSUPPORT) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.ENODEV) {
			t.Skipf("no vsock in this environment: %v", err)
		}
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Errorf("close: %v", err)
	}
}

func TestListenVsockPortInUse(t *testing.T) {
	l, err := ListenVsock(1025)
	if err != nil {
		t.Skipf("no vsock in this environment: %v", err)
	}
	defer func() { _ = l.Close() }()
	if _, err := ListenVsock(1025); err == nil {
		t.Error("a second listener on the same port must fail")
	}
}

func TestVsockAcceptAfterClose(t *testing.T) {
	l, err := ListenVsock(1026)
	if err != nil {
		t.Skipf("no vsock in this environment: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if c, err := l.Accept(); err == nil {
		_ = c.Close()
		t.Error("accepting on a closed listener must fail")
	}
}
