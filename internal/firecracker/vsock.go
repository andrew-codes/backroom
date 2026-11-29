package firecracker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// AgentPort is the vsock port the guest agent listens on. It is the port the
// macOS vz driver uses, so one agent build serves both.
const AgentPort = 1024

// handshakeTimeout bounds the CONNECT exchange so a guest that is still
// booting makes the call fail fast and the caller retry.
const handshakeTimeout = 3 * time.Second

// DialVsock connects to a port the guest listens on, through the unix socket
// Firecracker exposes for the vsock device (hybrid vsock): the host connects to
// the socket, sends "CONNECT <port>\n" and the monitor answers "OK <port>\n"
// once the guest accepted. From then on the connection is the raw stream.
//
// A guest that is not listening yet makes the monitor close the connection, so
// the error is transient while the guest boots.
func DialVsock(ctx context.Context, uds string, port uint32) (io.ReadWriteCloser, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", uds)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(handshakeTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)
	if _, err := fmt.Fprintf(conn, "CONNECT %d\n", port); err != nil {
		_ = conn.Close()
		return nil, err
	}
	line, err := readLine(conn)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("vsock connect to port %d: %w", port, err)
	}
	if !strings.HasPrefix(line, "OK ") {
		_ = conn.Close()
		return nil, fmt.Errorf("vsock connect to port %d refused: %q", port, line)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// readLine reads up to the newline one byte at a time, so no byte of the
// stream that follows the answer is buffered away from the caller.
func readLine(r io.Reader) (string, error) {
	br := bufio.NewReaderSize(oneByte{r}, 1)
	line, err := br.ReadString('\n')
	if err != nil {
		if errors.Is(err, io.EOF) {
			return "", errors.New("the guest agent is not listening yet")
		}
		return "", err
	}
	return strings.TrimSpace(line), nil
}

type oneByte struct{ r io.Reader }

func (o oneByte) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return o.r.Read(p[:1])
}

// ParseConnect parses a "CONNECT <port>" request line, for the fake monitors
// in tests of this and other packages.
func ParseConnect(line string) (uint32, error) {
	f := strings.Fields(line)
	if len(f) != 2 || f[0] != "CONNECT" {
		return 0, fmt.Errorf("bad vsock request %q", line)
	}
	p, err := strconv.ParseUint(f[1], 10, 32)
	if err != nil {
		return 0, err
	}
	return uint32(p), nil
}
