package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

// echoTCP serves a TCP echo on the loopback and returns its port.
func echoTCP(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func TestTunnelAdvertised(t *testing.T) {
	resp, err := serveOn(t).do(context.Background(), Request{Op: OpPing})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range resp.Features {
		if f == FeatureTunnel {
			return
		}
	}
	t.Errorf("features = %v, want %q", resp.Features, FeatureTunnel)
}

func TestTunnelTCPEchoLargerThanTheWindowBothWays(t *testing.T) {
	t.Parallel()
	c := serveOn(t)
	port := echoTCP(t)
	tn, err := c.Tunnel(context.Background(), port, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tn.Close() }()

	// 3 MiB is over both windows: the writer must wait for acknowledgements
	// while the echo fills the other direction.
	want := make([]byte, 3<<20+77)
	if _, err := rand.Read(want); err != nil {
		t.Fatal(err)
	}
	werr := make(chan error, 1)
	go func() {
		_, err := tn.Write(want)
		if err == nil {
			err = tn.CloseWrite()
		}
		werr <- err
	}()
	got, err := io.ReadAll(tn)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if err := <-werr; err != nil {
		t.Fatalf("write: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("echoed %d bytes, want %d identical", len(got), len(want))
	}
}

func TestTunnelHalfCloseKeepsTheReturnPathOpen(t *testing.T) {
	// The service answers after it sees the end of the request, like HTTP/1.0.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		req, _ := io.ReadAll(c)
		_, _ = c.Write(append([]byte("got:"), req...))
	}()
	tn, err := serveOn(t).Tunnel(context.Background(), l.Addr().(*net.TCPAddr).Port, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tn.Close() }()
	if _, err := tn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if err := tn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(tn)
	if err != nil || string(got) != "got:ping" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestTunnelServiceCloseEndsTheRead(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		c, err := l.Accept()
		if err == nil {
			_, _ = c.Write([]byte("bye"))
			_ = c.Close()
		}
	}()
	tn, err := serveOn(t).Tunnel(context.Background(), l.Addr().(*net.TCPAddr).Port, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(tn)
	if err != nil || string(got) != "bye" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := tn.Write([]byte("x")); err == nil {
		t.Log("a write after the guest closed may still be accepted by the window")
	}
	if err := tn.Close(); err != nil {
		t.Logf("close: %v", err)
	}
	if err := tn.Close(); err != nil {
		t.Errorf("second close = %v", err)
	}
	if _, err := tn.Read(make([]byte, 1)); err == nil {
		t.Error("read after close should fail")
	}
}

func TestTunnelUDPDatagrams(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = pc.WriteTo(append([]byte("re:"), buf[:n]...), from)
		}
	}()
	tn, err := serveOn(t).Tunnel(context.Background(), pc.LocalAddr().(*net.UDPAddr).Port, "udp")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tn.Close() }()
	for _, msg := range []string{"one", "two", "three"} {
		if _, err := tn.Write([]byte(msg)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 64)
		n, err := tn.Read(buf)
		if err != nil || string(buf[:n]) != "re:"+msg {
			t.Fatalf("%s: got %q, %v", msg, buf[:n], err)
		}
	}
	// A datagram is read whole or dropped: a short buffer gets a prefix.
	if _, err := tn.Write([]byte("long")); err != nil {
		t.Fatal(err)
	}
	short := make([]byte, 2)
	if n, err := tn.Read(short); err != nil || string(short[:n]) != "re" {
		t.Fatalf("short read = %q, %v", short[:n], err)
	}
	if err := tn.CloseWrite(); err != nil {
		t.Errorf("CloseWrite on udp = %v", err)
	}
	if _, err := tn.Write(make([]byte, stdinChunk+1)); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("oversize datagram = %v", err)
	}
	if n, err := tn.Write(nil); n != 0 || err != nil {
		t.Errorf("empty datagram = %d, %v", n, err)
	}
	if n, err := tn.Read(nil); n != 0 || err != nil {
		t.Errorf("empty read = %d, %v", n, err)
	}
}

func TestTunnelErrors(t *testing.T) {
	c := serveOn(t)
	// Nothing listens on a port that was just free.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	if _, err := c.Tunnel(context.Background(), free, "tcp"); err == nil || !strings.Contains(err.Error(), "guest tunnel") {
		t.Errorf("closed port = %v", err)
	}
	for _, tc := range []struct {
		port  int
		proto string
		want  string
	}{{0, "tcp", "out of range"}, {70000, "tcp", "out of range"}, {80, "sctp", "unknown protocol"}} {
		if _, err := c.Tunnel(context.Background(), tc.port, tc.proto); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%d/%s = %v, want %q", tc.port, tc.proto, err, tc.want)
		}
	}
	// A dial that fails is reported.
	bad := Client{Dial: func(context.Context) (io.ReadWriteCloser, error) { return nil, io.ErrClosedPipe }}
	if _, err := bad.Tunnel(context.Background(), 80, "tcp"); err == nil {
		t.Error("dial failure not reported")
	}
}

// An agent without the op answers "unknown op"; the error says what to do.
func TestTunnelAgainstAnOldAgent(t *testing.T) {
	host, guest := net.Pipe()
	go func() {
		defer func() { _ = guest.Close() }()
		buf := make([]byte, 4096)
		n, _ := guest.Read(buf)
		var req Request
		_ = jsonUnmarshalLine(buf[:n], &req)
		_, _ = guest.Write([]byte(`{"id":` + utoa(req.ID) + `,"error":"unknown op \"tunnel\""}` + "\n"))
	}()
	c := Client{Dial: func(context.Context) (io.ReadWriteCloser, error) { return host, nil }}
	if _, err := c.Tunnel(context.Background(), 80, "tcp"); err == nil || !strings.Contains(err.Error(), "does not support port forwarding") {
		t.Errorf("old agent = %v", err)
	}
}

func TestTunnelOpenHonoursTheContext(t *testing.T) {
	host, guest := net.Pipe()
	defer func() { _ = guest.Close() }()
	go func() { _, _ = io.Copy(io.Discard, guest) }() // never answers
	c := Client{Dial: func(context.Context) (io.ReadWriteCloser, error) { return host, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Tunnel(ctx, 80, "tcp"); err == nil {
		t.Error("an unanswered open must fail with the context")
	}
}

func TestTunnelCloseStopsTheGuestSide(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	closed := make(chan struct{})
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, c) // returns when the agent closes its side
		close(closed)
	}()
	tn, err := serveOn(t).Tunnel(context.Background(), l.Addr().(*net.TCPAddr).Port, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tn.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	_ = tn.Close()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("closing the tunnel did not close the guest connection")
	}
}

func utoa(v uint64) string { return strconv.FormatUint(v, 10) }

func jsonUnmarshalLine(b []byte, v any) error { return json.Unmarshal(bytes.TrimSpace(b), v) }
