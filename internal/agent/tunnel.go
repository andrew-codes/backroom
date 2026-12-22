package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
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

// errNotDelivered is the end of a tunnel whose service closed the connection
// before it took everything the host had sent.
var errNotDelivered = errors.New("the guest's service closed the connection before it took everything")

// runTunnel serves one OpTunnel: it connects to the guest service, answers that
// the connection is open, then relays both ways until either side ends or the
// request is cancelled. What the host writes arrives as OpTunnelData frames
// (st.stdin); what the service writes goes out as StreamTunnel frames, never
// more than TunnelWindow ahead of the host's OpTunnelAck frames (st.credit).
//
// The service must be able to tell a stream that was cut short from one that
// ended. So it sees a reset, unless it got everything the host sent and either
// side ended the connection in order. An agent that is killed resets it too.
func runTunnel(ctx context.Context, st *execStream, req Request, send func(Response) error) {
	final := Response{ID: req.ID, Done: true}
	conn, err := dialGuestPort(ctx, req.Proto, req.Port)
	if err != nil {
		final.Error = err.Error()
		_ = send(final)
		return
	}
	resetOnClose(conn, true)
	defer func() { _ = conn.Close() }()
	defer st.credit.close()
	defer st.stdin.close()
	stop := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now()) // ends the read and the write below
		st.credit.close()
	})
	defer stop()

	if err := send(Response{ID: req.ID, Stream: StreamTunnel}); err != nil {
		return
	}
	delivered := make(chan error, 1)
	go func() {
		delivered <- deliver(conn, st.stdin, func(n int) { _ = send(Response{ID: req.ID, Ack: n}) })
	}()
	readErr := relayFromService(conn, st, req, send)

	// The final frame must be the last: an acknowledgement after it would find
	// the tunnel gone, and the host would take delivered bytes for lost ones.
	st.stdin.close()
	_ = conn.SetWriteDeadline(time.Now())
	writeErr := <-delivered
	switch {
	case st.lost.Load():
		final.Error = "bytes from the host were lost on the way to the guest agent"
	case ctx.Err() != nil:
		final.Error = "the tunnel was cancelled"
	case readErr != nil:
		final.Error = readErr.Error()
	case writeErr == nil:
		resetOnClose(conn, false)
	case errors.Is(writeErr, errNotDelivered), errors.Is(writeErr, os.ErrDeadlineExceeded):
		// The service ended its side in order, and what it sent is complete. The
		// host knows by the missing acknowledgements what the service did not take.
	default:
		final.Error = writeErr.Error()
	}
	_ = conn.Close() // not after the final frame, which can wait long for its turn
	_ = send(final)
}

// relayFromService sends what the service writes to the host. It returns nil
// once the service has ended its side in order.
func relayFromService(conn net.Conn, st *execStream, req Request, send func(Response) error) error {
	buf := make([]byte, chunkSize)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if !st.credit.acquire(n) {
				return net.ErrClosed
			}
			if err := send(Response{ID: req.ID, Stream: StreamTunnel, Data: buf[:n]}); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// deliver writes what the host sent to the service and acknowledges each chunk
// once the service's socket took it. After the host's end marker it ends the
// writing side. It returns nil when the pump ended with nothing undelivered.
func deliver(conn net.Conn, p *stdinPump, ack func(int)) error {
	for {
		chunk, more := p.next()
		if !more {
			break
		}
		if _, err := conn.Write(chunk); err != nil {
			return err
		}
		ack(len(chunk))
	}
	chunks, ended := p.left()
	if chunks {
		return errNotDelivered
	}
	if ended {
		// The service has the whole stream, so from here on closing is no reset.
		resetOnClose(conn, false)
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}
	return nil
}

// resetOnClose chooses what the service sees when conn is closed: a reset, or
// the end of the stream. It does nothing for udp, which has neither.
func resetOnClose(conn net.Conn, on bool) {
	if tc, ok := conn.(*net.TCPConn); ok {
		sec := -1
		if on {
			sec = 0
		}
		_ = tc.SetLinger(sec)
	}
}
