package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// oneClientSocket serves the agent on a unix socket the way VirtualBox serves a
// guest's serial port: it accepts every connection, closes a new one at once
// while it holds another, and notices only a moment later that its client left.
type oneClientSocket struct {
	path string
	mu   sync.Mutex
	held bool
	away int // connections it closed at once
}

func newOneClientSocket(t *testing.T) *oneClientSocket {
	t.Helper()
	dir, err := os.MkdirTemp("", "bk") // t.TempDir can pass the length limit of a socket path
	if err != nil {
		t.Fatal(err)
	}
	s := &oneClientSocket{path: filepath.Join(dir, "s")}
	l, err := net.Listen("unix", s.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = l.Close()
		_ = os.RemoveAll(dir)
	})
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			if s.held {
				s.away++
				s.mu.Unlock()
				_ = conn.Close()
				continue
			}
			s.held = true
			s.mu.Unlock()
			go func() {
				_ = Serve(context.Background(), conn)
				time.Sleep(5 * time.Millisecond)
				_ = conn.Close()
				s.mu.Lock()
				s.held = false
				s.mu.Unlock()
			}()
		}
	}()
	return s
}

func (s *oneClientSocket) turnedAway() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.away
}

// Intent: on VirtualBox a copy of many pieces, and a command with input (which
// asks for the agent's features first), survive the connections that arrive
// before VirtualBox noticed the last one left.
func TestRedialCarriesACopyAndACommandPastATurnedAwayConnection(t *testing.T) {
	s := newOneClientSocket(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := Client{Socket: s.path, Chunk: COMChunk, Redial: true}

	want := make([]byte, 40_000)
	_, _ = rand.NewChaCha8([32]byte{62}).Read(want)
	src, dst := filepath.Join(t.TempDir(), "in.bin"), filepath.Join(t.TempDir(), "guest.bin")
	if err := os.WriteFile(src, want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Put(ctx, src, dst); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, want) {
		t.Errorf("the guest has %d bytes (%v), want the %d sent", len(got), err, len(want))
	}

	self, err := os.Executable() // any command that ends
	if err != nil {
		t.Fatal(err)
	}
	atOnce := map[string]string{"GORACE": "atexit_sleep_ms=0"} // a race build else sleeps 1 s as it exits
	if code, err := c.ExecStreamIO(ctx, []string{self, "-test.run=^$"}, atOnce, "", "", StreamIO{Stdin: strings.NewReader("x")}); err != nil || code != 0 {
		t.Errorf("exec with input: code=%d err=%v", code, err)
	}
	if s.turnedAway() == 0 {
		t.Error("the socket turned no connection away, so the test shows nothing")
	}
}

// Intent: a command that finds another one on the port ends within the wait,
// says that its request was not sent, and leaves the other one alone. A driver
// whose channel does not turn clients away still fails at once.
func TestRedialGivesUpWhileAnotherClientKeepsThePort(t *testing.T) {
	shortWaits(t, 300*time.Millisecond, 50*time.Millisecond)
	s := newOneClientSocket(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	other, pong, err := Client{Socket: s.path}.connect(ctx, false)
	if err != nil || pong.Error != "" {
		t.Fatal(err, pong.Error)
	}
	defer func() { _ = other.conn.Close() }()

	start := time.Now()
	if err := (Client{Socket: s.path, Redial: true}).Ping(ctx); !errors.Is(err, ErrUnanswered) || !strings.Contains(err.Error(), "another may be using it") {
		t.Errorf("err = %v, want ErrUnanswered and why", err)
	}
	if took := time.Since(start); took < readerWait || took > 5*time.Second {
		t.Errorf("gave up after %s, want about %s", took, readerWait)
	}

	before := s.turnedAway()
	if err := (Client{Socket: s.path}).Ping(ctx); err == nil || errors.Is(err, ErrUnanswered) {
		t.Errorf("without Redial err = %v, want the closed connection", err)
	}
	if n := s.turnedAway() - before; n != 1 {
		t.Errorf("without Redial the client dialed %d times, want once", n)
	}

	if err := other.write(Request{ID: 5, Op: OpPing}); err != nil {
		t.Fatal(err)
	}
	if resp, err := other.answerTo(ctx, 5); err != nil || resp.ID != 5 {
		t.Errorf("the other client lost its connection: %+v, %v", resp, err)
	}
}

// cutLine is a guest whose connections close early. The first away of them fail
// with refused, or without it close before anything comes back. The next one
// answers the ping and then the request, and closes once it has written cut
// bytes. Later ones are whole.
type cutLine struct {
	away, cut int
	refused   error
	dials     int
	requests  int // how often a request that is not a ping arrived
}

func (g *cutLine) dial(context.Context) (io.ReadWriteCloser, error) {
	g.dials++
	n := g.dials
	if n <= g.away && g.refused != nil {
		return nil, g.refused
	}
	host, guest := net.Pipe()
	go func() {
		defer func() { _ = guest.Close() }()
		if n <= g.away {
			return
		}
		left := -1
		if n == g.away+1 {
			left = g.cut
		}
		br := bufio.NewReader(guest)
		for left != 0 {
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			var req Request
			if json.Unmarshal(line, &req) != nil || req.ID == 0 {
				continue
			}
			if req.Op != OpPing {
				g.requests++
			}
			answer := cutAnswer(req.ID)
			if left > 0 {
				answer = answer[:min(left, len(answer))]
				left -= len(answer)
			}
			if _, err := guest.Write(answer); err != nil {
				return
			}
		}
	}()
	return host, nil
}

// cutAnswer has one length for every id, so a cut means the same in each run.
func cutAnswer(id uint64) []byte {
	data, _ := json.Marshal(Response{ID: id})
	return append(append(data, bytes.Repeat([]byte(" "), 64-len(data))...), '\n')
}

// Intent: dialing again never runs a request twice, and never gives up on one
// that was not sent. It covers every byte at which a connection can close,
// behind 0 to 3 connections that were turned away, in each way that happens:
// VirtualBox closes them, and VMware does not listen or has no socket file for a
// moment.
func TestRedialNeverRepeatsARequest(t *testing.T) {
	line := len(cutAnswer(1))
	for name, refused := range map[string]error{
		"closed":         nil,
		"not listening":  dialError(syscall.ECONNREFUSED),
		"no socket file": dialError(syscall.ENOENT),
	} {
		t.Run(name, func(t *testing.T) { redialNeverRepeats(t, line, refused) })
	}
}

// dialError is how a dial of a unix socket fails with errno.
func dialError(errno syscall.Errno) error {
	return &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", errno)}
}

func redialNeverRepeats(t *testing.T, line int, refused error) {
	for away := range 4 {
		for cut := range 2*line + 1 {
			synctest.Test(t, func(t *testing.T) {
				g := &cutLine{away: away, cut: cut, refused: refused}
				_, err := Client{Dial: g.dial, Redial: true}.Exec(t.Context(), []string{"build"}, nil, "", "")
				synctest.Wait()

				dials, requests, ok := away+1, 1, false
				switch {
				case cut == 0: // turned away once more, then a whole connection
					dials, ok = away+2, true
				case cut <= line: // the pong or a piece of it came back, then nothing
					requests = 0
				case cut == 2*line:
					ok = true
				}
				if g.dials != dials || g.requests != requests || (err == nil) != ok {
					t.Errorf("%d turned away, closed after %d of %d bytes: %d dials, %d requests, err %v; want %d, %d and success %t",
						away, cut, 2*line, g.dials, g.requests, err, dials, requests, ok)
				}
			})
		}
	}
}

// Intent: Ctrl-C ends a command that waits for the port at once, not when its
// next dial comes, and sends nothing.
func TestRedialEndsAtOnceWhenTheWaitIsInterrupted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &cutLine{away: math.MaxInt}
		ctx, cancel := context.WithCancel(t.Context())
		const after = 2 * time.Second // inside a pause between two dials
		time.AfterFunc(after, cancel)
		start := time.Now()
		_, err := Client{Dial: g.dial, Redial: true}.Exec(ctx, []string{"build"}, nil, "", "")
		if took := time.Since(start); !errors.Is(err, context.Canceled) || took != after || g.requests != 0 {
			t.Errorf("err %v after %s with %d requests sent, want context.Canceled after %s with none", err, took, g.requests, after)
		}
	})
}
