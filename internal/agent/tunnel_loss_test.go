package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// These tests hold the rule of decision 0069: what a client sends through a
// forwarded port reaches the guest's service whole and in order, or both ends
// see their connection fail.

// serviceOn runs serve on the first connection to a loopback port.
func serviceOn(t *testing.T, serve func(*net.TCPConn)) (port int) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		serve(c.(*net.TCPConn))
	}()
	return l.Addr().(*net.TCPAddr).Port
}

// heardByService is what a service read, and the error that ended it; nil is an
// orderly end.
type heardByService struct {
	data []byte
	err  error
}

func readAllInto(ch chan<- heardByService) func(*net.TCPConn) {
	return func(c *net.TCPConn) {
		data, err := io.ReadAll(c)
		ch <- heardByService{data, err}
	}
}

func recvSoon[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(20 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// lossyConn changes the lines a client sends that carry tunnel data. A nil from
// change is a line that never arrives.
type lossyConn struct {
	io.ReadWriteCloser
	pieces *atomic.Int32
	change func(piece int32, r Request) *Request
}

func (l lossyConn) Write(p []byte) (int, error) {
	var r Request
	if json.Unmarshal(p, &r) != nil || r.Op != OpTunnelData || len(r.Data) == 0 {
		return l.ReadWriteCloser.Write(p)
	}
	changed := l.change(l.pieces.Add(1), r)
	if changed == nil {
		return len(p), nil
	}
	line, err := requestLine(*changed)
	if err != nil {
		return 0, err
	}
	if _, err := l.ReadWriteCloser.Write(line); err != nil {
		return 0, err
	}
	return len(p), nil
}

func TestTunnelThatLosesBytesFailsAtBothEnds(t *testing.T) {
	for name, change := range map[string]func(Request) *Request{
		"a piece never arrives": func(Request) *Request { return nil },
		// A port that overruns in the middle of a line can leave valid JSON.
		"a piece arrives without its middle": func(r Request) *Request {
			r.Data = append(append([]byte(nil), r.Data[:300]...), r.Data[600:]...)
			return &r
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := serveOn(t)
			dial := c.dial
			c.Dial = func(ctx context.Context) (io.ReadWriteCloser, error) {
				conn, err := dial(ctx)
				return lossyConn{conn, new(atomic.Int32), func(piece int32, r Request) *Request {
					if piece != 2 {
						return &r
					}
					return change(r)
				}}, err
			}
			got := make(chan heardByService, 1)
			tn, err := c.Tunnel(t.Context(), serviceOn(t, readAllInto(got)), "tcp")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tn.Close() }()
			var sent []byte
			for i := range 3 {
				piece := bytes.Repeat([]byte{byte('a' + i)}, 1000)
				sent = append(sent, piece...)
				if _, err := tn.Write(piece); err != nil && i < 2 {
					t.Fatal(err)
				}
			}
			if _, err := tn.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
				t.Errorf("the host's end read %v, want an error", err)
			}
			if err := tn.CloseWrite(); err == nil {
				t.Error("CloseWrite says that the service took everything")
			}
			heard := recvSoon(t, got, "the service")
			if heard.err == nil {
				t.Errorf("the service saw an orderly end after %d of %d bytes", len(heard.data), len(sent))
			}
			if !bytes.HasPrefix(sent, heard.data) {
				t.Error("the service read bytes that were not sent in that order")
			}
		})
	}
}

// replyingGuest answers each request with what reply returns, if anything.
func replyingGuest(t *testing.T, reply func(Request) *Response) Client {
	return scriptedGuest(t, func(g *guestLines) {
		for req, ok := g.next(); ok; req, ok = g.next() {
			if resp := reply(req); resp != nil {
				g.answer(*resp)
			}
		}
	})
}

// The last piece has no next one to show the gap, and after the end marker the
// host sends nothing at all. So it asks (decision 0060), and docs/backends name
// the 30 seconds.
func TestTunnelEndsWhenTheGuestForgotIt(t *testing.T) {
	for name, tc := range map[string]struct {
		takes bool // whether the agent gets the data, before it restarts
		want  string
	}{
		"the last piece was lost":               {false, "CloseWrite"},
		"the agent restarted after it was sent": {true, "Read"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := replyingGuest(t, func(r Request) *Response {
					switch r.Op {
					case OpTunnel:
						return &Response{ID: r.ID, Stream: StreamTunnel}
					case OpTunnelData:
						if tc.takes && len(r.Data) > 0 {
							return &Response{ID: r.ID, Ack: len(r.Data)}
						}
					case OpPing:
						return &Response{ID: r.ID, Unknown: r.Of}
					}
					return nil
				})
				tn, err := c.Tunnel(t.Context(), 80, "tcp")
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tn.Close() }()
				if _, err := tn.Write([]byte("order")); err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				failed := "CloseWrite"
				if err = tn.CloseWrite(); err == nil {
					failed = "Read"
					_, err = tn.Read(make([]byte, 1))
				}
				if !errors.Is(err, ErrAnswerLost) || failed != tc.want {
					t.Errorf("%s = %v, want %s to fail with ErrAnswerLost", failed, err, tc.want)
				}
				if took := time.Since(start); took > 30*time.Second {
					t.Errorf("took %s, want at most 30s", took)
				}
			})
		})
	}
}

// A COM port is slow and shared, and a browser keeps many connections open, so
// one that carries nothing asks nothing (decision 0069).
func TestIdleTunnelSendsNoPings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var pings atomic.Int32
		tn, err := replyingGuest(t, func(r Request) *Response {
			switch r.Op {
			case OpPing:
				pings.Add(1)
			case OpTunnel:
				return &Response{ID: r.ID, Stream: StreamTunnel}
			case OpTunnelData:
				return &Response{ID: r.ID, Ack: len(r.Data)}
			}
			return nil
		}).Tunnel(t.Context(), 80, "tcp")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tn.Close() }()
		if _, err := tn.Write([]byte("GET /")); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		if n := pings.Load(); n != 0 {
			t.Errorf("%d pings in an idle hour", n)
		}
	})
}

// An end marker that overtakes a loss makes a cut stream look complete, also to
// an agent that does not check: one from an image built before decision 0069.
func TestTunnelHoldsTheEndBackUntilTheServiceTookEverything(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		ends := make(chan time.Duration, 1)
		tn, err := scriptedGuest(t, func(g *guestLines) {
			for req, ok := g.next(); ok; req, ok = g.next() {
				switch {
				case req.Op == OpTunnel:
					g.answer(Response{ID: req.ID, Stream: StreamTunnel})
				case req.Op == OpTunnelData && req.EOF:
					ends <- time.Since(start)
				case req.Op == OpTunnelData:
					time.AfterFunc(10*time.Second, func() { // the service is busy
						g.answer(Response{ID: req.ID, Ack: len(req.Data)})
					})
				}
			}
		}).Tunnel(t.Context(), 80, "tcp")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tn.Close() }()
		if _, err := tn.Write([]byte("order")); err != nil {
			t.Fatal(err)
		}
		if err := tn.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		if sent := <-ends; sent < 10*time.Second {
			t.Errorf("the end marker went out after %s, before the acknowledgement at 10s", sent)
		}
	})
}

// The answer the host above relies on, from the real agent.
func TestPingTellsWhetherATunnelGotItsBytes(t *testing.T) {
	host, guest := net.Pipe()
	go func() { _ = Serve(context.Background(), guest); _ = guest.Close() }()
	defer func() { _ = host.Close() }()
	got := make(chan heardByService, 1)
	port := serviceOn(t, readAllInto(got))
	go func() {
		for _, r := range []Request{
			{ID: 1, Op: OpTunnel, Port: port},
			{ID: 1, Op: OpTunnelData, Data: []byte("abc"), Offset: 3},
			{ID: 2, Op: OpPing, Of: 1, Offset: 3},
			{ID: 3, Op: OpPing, Of: 1, Offset: 5},
		} {
			line, _ := requestLine(r)
			_, _ = host.Write(line)
		}
	}()
	unknown := map[uint64]uint64{}
	br := bufio.NewReader(host)
	for len(unknown) < 2 {
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.ID != 1 {
			unknown[resp.ID] = resp.Unknown
		}
	}
	if unknown[2] != 0 || unknown[3] != 1 {
		t.Errorf("unknown = %v, want 0 for the 3 bytes that arrived and tunnel 1 for the 5 that did not", unknown)
	}
}

func TestServiceSeesHowTheTunnelEnded(t *testing.T) {
	t.Parallel()
	request := bytes.Repeat([]byte("0123456789"), 5000)

	t.Run("cut short by the host", func(t *testing.T) {
		got, some := make(chan heardByService, 1), make(chan struct{})
		tn, err := serveOn(t).Tunnel(t.Context(), serviceOn(t, func(c *net.TCPConn) {
			_, _ = io.ReadFull(c, make([]byte, 10))
			close(some)
			readAllInto(got)(c)
		}), "tcp")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tn.Write(request[:10]); err != nil {
			t.Fatal(err)
		}
		recvSoon(t, some, "the first bytes")
		_ = tn.Close()
		if heard := recvSoon(t, got, "the service"); heard.err == nil {
			t.Error("the service saw an orderly end")
		}
	})

	t.Run("complete, though the host left before the service read it", func(t *testing.T) {
		got, left := make(chan heardByService, 1), make(chan struct{})
		tn, err := serveOn(t).Tunnel(t.Context(), serviceOn(t, func(c *net.TCPConn) {
			<-left
			time.Sleep(100 * time.Millisecond) // the agent closes its side meanwhile
			readAllInto(got)(c)
		}), "tcp")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tn.Write(request); err != nil {
			t.Fatal(err)
		}
		if err := tn.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		_ = tn.Close()
		close(left)
		if heard := recvSoon(t, got, "the service"); heard.err != nil || !bytes.Equal(heard.data, request) {
			t.Errorf("the service read %d of %d bytes and %v", len(heard.data), len(request), heard.err)
		}
	})

	t.Run("ended by the service, with nothing on the way to it", func(t *testing.T) {
		got := make(chan heardByService, 1)
		tn, err := serveOn(t).Tunnel(t.Context(), serviceOn(t, func(c *net.TCPConn) {
			_, _ = io.ReadFull(c, make([]byte, 10))
			_ = c.CloseWrite()
			readAllInto(got)(c)
		}), "tcp")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tn.Close() }()
		if _, err := tn.Write(request[:10]); err != nil {
			t.Fatal(err)
		}
		if rest, err := io.ReadAll(tn); err != nil || len(rest) != 0 {
			t.Errorf("the host read %q and %v", rest, err)
		}
		if heard := recvSoon(t, got, "the service"); heard.err != nil {
			t.Errorf("the service saw %v after an orderly end of its own", heard.err)
		}
	})

	// On COM1 the bytes on their way are one piece that is being written; else
	// more pieces wait behind it.
	for name, chunk := range map[string]int{"": 0, " on COM1": COMChunk} {
		t.Run("ended by the service before it read everything"+name, func(t *testing.T) {
			got, full, ended := make(chan heardByService, 1), make(chan struct{}), make(chan struct{})
			c := serveOn(t)
			c.Chunk = chunk
			tn, err := c.Tunnel(t.Context(), serviceOn(t, func(c *net.TCPConn) {
				<-full
				_ = c.CloseWrite()
				<-ended // the agent resets the connection before anything is read
				// On macOS a service that reads within 200 ms of a reset hears of it
				// only 15 s later. That passes too, but takes long.
				time.Sleep(400 * time.Millisecond)
				readAllInto(got)(c)
			}), "tcp")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tn.Close() }()
			sent := make(chan error, 1)
			var pieces atomic.Int32
			go func() {
				for {
					if _, err := tn.Write(request); err != nil {
						sent <- err
						return
					}
					pieces.Add(1)
				}
			}()
			// The socket buffers are full once no piece gets through while the
			// agent answers many more pings than a piece has frames. A fixed wait
			// would end too early on a busy computer.
			for before := int32(-1); before != pieces.Load(); {
				before = pieces.Load()
				for range 10 * len(request) / COMChunk {
					if err := c.Ping(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
			}
			close(full)
			_, err = io.ReadAll(tn)
			close(ended)
			if err == nil {
				t.Error("the host's end saw an orderly end")
			}
			_ = recvSoon(t, sent, "the write to fail")
			if err := tn.CloseWrite(); err == nil {
				t.Error("CloseWrite says that the service took everything")
			}
			if heard := recvSoon(t, got, "the service"); heard.err == nil {
				t.Error("the service saw an orderly end")
			}
		})
	}
}

// A service can also end its side while it still takes a piece, with more of the
// host's bytes behind it. On a real socket that comes down to timing, so here
// the pipe takes the first piece only after the end.
func TestPiecesBehindTheLastOneTakenAreNotDelivered(t *testing.T) {
	conn, service := net.Pipe()
	p := newStdinPump()
	p.push([]byte("taken"), false)
	p.push([]byte("waiting"), false)
	acked := 0
	end := make(chan error, 1)
	go func() { end <- deliver(conn, p, func(n int) { acked += n }) }()
	taken := make([]byte, len("taken"))
	if _, err := io.ReadFull(service, taken[:1]); err != nil {
		t.Fatal(err)
	}
	p.close() // as runTunnel does once the service has ended its side
	if _, err := io.ReadFull(service, taken[1:]); err != nil {
		t.Fatal(err)
	}
	if err := recvSoon(t, end, "the end of the delivery"); !errors.Is(err, errNotDelivered) {
		t.Errorf("the delivery ended with %v, want %v", err, errNotDelivered)
	}
	if acked != len(taken) {
		t.Errorf("the host was told that the service took %d bytes, want %d", acked, len(taken))
	}
}
