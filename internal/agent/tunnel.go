package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"
)

// tunnelDialTimeout bounds the connect to a guest service.
const tunnelDialTimeout = 5 * time.Second

// dialGuestPort connects to a service listening on the guest's loopback. IPv4
// is tried first, then IPv6, so a service bound to either answers.
func dialGuestPort(ctx context.Context, proto string, port int) (net.Conn, error) {
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("tunnel: port %d is out of range", port)
	}
	switch proto {
	case "", "tcp":
		proto = "tcp"
	case "udp":
	default:
		return nil, fmt.Errorf("tunnel: unknown protocol %q", proto)
	}
	d := net.Dialer{Timeout: tunnelDialTimeout}
	var errs []error
	for _, host := range []string{"127.0.0.1", "::1"} {
		c, err := d.DialContext(ctx, proto, net.JoinHostPort(host, strconv.Itoa(port)))
		if err == nil {
			return c, nil
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

// runTunnel serves one OpTunnel: it connects to the guest service, answers that
// the connection is open, then relays both ways until either side ends or the
// request is cancelled. What the host writes arrives as OpTunnelData frames
// (st.stdin); what the service writes goes out as StreamTunnel frames, never
// more than TunnelWindow ahead of the host's OpTunnelAck frames (st.credit).
func runTunnel(ctx context.Context, st *execStream, req Request, send func(Response) error) {
	final := Response{ID: req.ID, Done: true}
	conn, err := dialGuestPort(ctx, req.Proto, req.Port)
	if err != nil {
		final.Error = err.Error()
		_ = send(final)
		return
	}
	defer func() { _ = conn.Close() }()
	defer st.credit.close()
	defer st.stdin.close()
	// A cancel closes the connection, which unblocks the read below.
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
		st.credit.close()
	})
	defer stop()

	if err := send(Response{ID: req.ID, Stream: StreamTunnel}); err != nil {
		return
	}
	ack := func(n int) { _ = send(Response{ID: req.ID, Ack: n}) }
	finish := func() {
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}
	go st.stdin.run(conn, finish, ack)

	buf := make([]byte, chunkSize)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if !st.credit.acquire(n) {
				return
			}
			if send(Response{ID: req.ID, Stream: StreamTunnel, Data: buf[:n]}) != nil {
				return
			}
		}
		if err != nil {
			break
		}
	}
	_ = send(final)
}
