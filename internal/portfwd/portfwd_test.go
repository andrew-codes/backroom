package portfwd

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// broken reports whether err ended a connection that failed: not the orderly
// end of its stream, and not a peer that is silent. A reset has another error
// on Windows than elsewhere.
func broken(err error) bool {
	return err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrDeadlineExceeded)
}

// wantBrokenDial connects to a forward that cannot reach its guest port. The
// connection must fail (decision 0069): ended in order it looks like a service
// that took what was sent and had no answer. The reset can arrive while the
// client still connects.
func wantBrokenDial(t *testing.T, port int) {
	t.Helper()
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return
	}
	defer func() { _ = c.Close() }()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Read(make([]byte, 1)); !broken(err) {
		t.Errorf("the client read %v, want a broken connection", err)
	}
}

func fixedIP(ip string) Resolver { return func() (string, error) { return ip, nil } }

func TestTCPForwardsBothWays(t *testing.T) {
	guest, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = guest.Close() }()
	go func() {
		c, err := guest.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		b, _ := io.ReadAll(c) // reads until the client half-closes
		_, _ = c.Write([]byte("echo:" + string(b)))
	}()
	host := freePort(t)
	f, err := Start([]Forward{{Host: host, Guest: guest.Addr().(*net.TCPAddr).Port}}, fixedIP("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(host))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_, _ = c.Write([]byte("hello"))
	_ = c.(*net.TCPConn).CloseWrite()
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "echo:hello" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestTCPResolveAndDialFailuresCloseTheClient(t *testing.T) {
	host := freePort(t)
	var calls atomic.Int32
	f, err := Start([]Forward{{Host: host, Guest: 1, Protocol: "tcp"}}, func() (string, error) {
		calls.Add(1)
		return "", errors.New("no lease")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	wantBrokenDial(t, host)
	if calls.Load() != 1 {
		t.Errorf("resolve calls = %d", calls.Load())
	}

	// Resolves, but nothing listens on the guest port.
	host2 := freePort(t)
	f2, err := Start([]Forward{{Host: host2, Guest: freePort(t)}}, fixedIP("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()
	wantBrokenDial(t, host2)
}

func TestStartFailsOnBusyPortAndBindsNothing(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	free := freePort(t)
	_, err = Start([]Forward{{Host: free, Guest: 80}, {Host: busy.Addr().(*net.TCPAddr).Port, Guest: 81}}, fixedIP("127.0.0.1"))
	if err == nil || !strings.Contains(err.Error(), "guest port 81") {
		t.Fatalf("err = %v", err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(free))
	if err != nil {
		t.Fatalf("the first forward stayed bound: %v", err)
	}
	_ = l.Close()
	if _, err := Start([]Forward{{Host: free, Guest: 1, Protocol: "sctp"}}, fixedIP("127.0.0.1")); err == nil || !strings.Contains(err.Error(), "sctp") {
		t.Errorf("unknown protocol: %v", err)
	}
}

func TestCheckFreeBindsNothingForGood(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	free := freePort(t)
	both := []Forward{{Host: free, Guest: 80}, {Host: busy.Addr().(*net.TCPAddr).Port, Guest: 81}}
	if err := CheckFree(both); err == nil || !strings.Contains(err.Error(), "guest port 81") {
		t.Errorf("a taken port: %v", err)
	}
	for _, proto := range []string{"tcp", "udp"} {
		if err := CheckFree([]Forward{{Host: free, Guest: 80, Protocol: proto}}); err != nil {
			t.Errorf("%s: %v", proto, err)
		}
	}
	// The same port again, for real: the checks let go of it.
	f, err := Start(both[:1], fixedIP("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestUDPForwardsPerClient(t *testing.T) {
	guest, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = guest.Close() }()
	go func() {
		buf := make([]byte, 1024)
		for {
			n, from, err := guest.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = guest.WriteTo(append([]byte("echo:"), buf[:n]...), from)
		}
	}()
	host := freePort(t)
	f, err := Start([]Forward{{Host: host, Guest: guest.LocalAddr().(*net.UDPAddr).Port, Protocol: "udp"}}, fixedIP("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"a", "b"} {
		c, err := net.Dial("udp", "127.0.0.1:"+strconv.Itoa(host))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write([]byte(msg))
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 64)
		n, err := c.Read(buf)
		if err != nil || string(buf[:n]) != "echo:"+msg {
			t.Fatalf("%s: got %q, %v", msg, buf[:n], err)
		}
		_, _ = c.Write([]byte(msg)) // a second datagram reuses the session
		if n, err = c.Read(buf); err != nil || string(buf[:n]) != "echo:"+msg {
			t.Fatalf("%s again: got %q, %v", msg, buf[:n], err)
		}
		_ = c.Close()
	}
	f.Close()
	if _, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(host), 200*time.Millisecond); err == nil {
		t.Log("udp port released") // tcp dial to a udp port is refused either way
	}
}

func TestCloseEndsRelayedConnections(t *testing.T) {
	guest, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = guest.Close() }()
	go func() {
		c, err := guest.Accept()
		if err == nil {
			_, _ = io.Copy(io.Discard, c)
		}
	}()
	host := freePort(t)
	f, err := Start([]Forward{{Host: host, Guest: guest.Addr().(*net.TCPAddr).Port}}, fixedIP("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(host))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_, _ = c.Write([]byte("x"))
	time.Sleep(100 * time.Millisecond)
	f.Close() // must not hang on the open connection
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Read(make([]byte, 1)); !broken(err) {
		t.Errorf("the client read %v after Close, want a broken connection", err)
	}
}

// pipeDialer hands out in-memory connections to a service the test controls, to
// stand in for a tunnel through the agent channel: no guest address at all.
type pipeDialer struct {
	mu    sync.Mutex
	calls []string
	serve func(proto string, port int, c io.ReadWriteCloser)
	err   error
}

func (p *pipeDialer) dial(_ context.Context, proto string, port int) (io.ReadWriteCloser, error) {
	p.mu.Lock()
	p.calls = append(p.calls, proto+":"+strconv.Itoa(port))
	err := p.err
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	a, b := net.Pipe()
	go p.serve(proto, port, b)
	return a, nil
}

func TestStartDialRelaysTCPThroughAnyStream(t *testing.T) {
	d := &pipeDialer{serve: func(_ string, _ int, c io.ReadWriteCloser) {
		defer func() { _ = c.Close() }()
		_, _ = io.Copy(c, c)
	}}
	host := freePort(t)
	f, err := StartDial([]Forward{{Host: host, Guest: 8080}}, d.dial)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(host))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("echo = %q, %v", buf, err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.calls) != 1 || d.calls[0] != "tcp:8080" {
		t.Errorf("dials = %v", d.calls)
	}
}

func TestStartDialRelaysUDPDatagramsPerClient(t *testing.T) {
	d := &pipeDialer{serve: func(_ string, _ int, c io.ReadWriteCloser) {
		defer func() { _ = c.Close() }()
		buf := make([]byte, 1024)
		for {
			n, err := c.Read(buf)
			if err != nil {
				return
			}
			if _, err := c.Write(append([]byte("re:"), buf[:n]...)); err != nil {
				return
			}
		}
	}}
	host := freePort(t)
	f, err := StartDial([]Forward{{Host: host, Guest: 53, Protocol: "udp"}}, d.dial)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, msg := range []string{"a", "b"} {
		c, err := net.Dial("udp", "127.0.0.1:"+strconv.Itoa(host))
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		for range 2 { // the second datagram reuses the client's session
			if _, err := c.Write([]byte(msg)); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 64)
			n, err := c.Read(buf)
			if err != nil || string(buf[:n]) != "re:"+msg {
				t.Fatalf("%s: %q, %v", msg, buf[:n], err)
			}
		}
		_ = c.Close()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.calls) != 2 {
		t.Errorf("dials = %v, want one per UDP client", d.calls)
	}
}

func TestStartDialFailureClosesTheClient(t *testing.T) {
	d := &pipeDialer{err: errors.New("guest unreachable")}
	host := freePort(t)
	f, err := StartDial([]Forward{{Host: host, Guest: 80}}, d.dial)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	wantBrokenDial(t, host)
}

// Intent: a client that uploads through a forwarded port, and the guest's
// service, can tell a connection that failed from one that ended (decision
// 0069). Each case breaks one side after some bytes; the other side must not
// see the stream end in order.
func TestTCPPassesAFailureOnToTheOtherSide(t *testing.T) {
	// connect returns both ends of one forwarded connection.
	connect := func(t *testing.T) (client, service *net.TCPConn) {
		t.Helper()
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		host := freePort(t)
		f, err := Start([]Forward{{Host: host, Guest: l.Addr().(*net.TCPAddr).Port}}, fixedIP("127.0.0.1"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(f.Close)
		c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(host))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		s, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return c.(*net.TCPConn), s.(*net.TCPConn)
	}
	for name, tc := range map[string]struct{ clientBreaks bool }{
		"the client breaks":  {true},
		"the service breaks": {false},
	} {
		t.Run(name, func(t *testing.T) {
			client, service := connect(t)
			breaks, sees := service, client
			if tc.clientBreaks {
				breaks, sees = client, service
			}
			if _, err := breaks.Write([]byte("half an upl")); err != nil {
				t.Fatal(err)
			}
			_ = sees.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := io.ReadFull(sees, make([]byte, 11)); err != nil {
				t.Fatal(err)
			}
			_ = breaks.SetLinger(0) // closing resets the connection
			_ = breaks.Close()
			if _, err := sees.Read(make([]byte, 1)); !broken(err) {
				t.Errorf("the other side read %v, want a broken connection", err)
			}
		})
	}
}

// lossyTunnel is a tunnel whose guest side answers and does not take what the
// client sends. It ends in order after that, as when the service left early.
type lossyTunnel struct {
	answer io.Reader
	lost   chan struct{}
	once   sync.Once
}

func (l *lossyTunnel) Read(p []byte) (int, error) {
	if n, _ := l.answer.Read(p); n > 0 {
		return n, nil
	}
	<-l.lost
	time.Sleep(50 * time.Millisecond) // the forward learns of the loss first
	return 0, io.EOF
}

func (l *lossyTunnel) Write([]byte) (int, error) {
	l.once.Do(func() { close(l.lost) })
	return 0, errors.New("bytes were lost")
}

func (l *lossyTunnel) Close() error {
	l.once.Do(func() { close(l.lost) })
	return nil
}

// Intent: an answer that was already on its way arrives, and then the client
// learns that its upload did not (decision 0069).
func TestStartDialFailsAClientWhoseBytesWereLost(t *testing.T) {
	host := freePort(t)
	f, err := StartDial([]Forward{{Host: host, Guest: 80}}, func(context.Context, string, int) (io.ReadWriteCloser, error) {
		return &lossyTunnel{answer: strings.NewReader("HTTP/1.1 100 Continue"), lost: make(chan struct{})}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(host))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte("an upload")); err != nil {
		t.Fatal(err)
	}
	answer := make([]byte, len("HTTP/1.1 100 Continue"))
	if _, err := io.ReadFull(c, answer); err != nil || string(answer) != "HTTP/1.1 100 Continue" {
		t.Fatalf("the client read %q, %v", answer, err)
	}
	if _, err := c.Read(make([]byte, 1)); !broken(err) {
		t.Errorf("the client read %v after the answer, want a broken connection", err)
	}
}
