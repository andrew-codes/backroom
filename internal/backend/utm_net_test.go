package backend

import (
	"net"
	"strconv"
)

// netListen opens a localhost listener on a port for the host tests.
type netListen struct{}

func (*netListen) on(port int) (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}
