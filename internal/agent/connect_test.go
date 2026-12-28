package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

// shortWaits shortens how long a client waits for an agent to answer, and how
// often it pings meanwhile.
func shortWaits(t *testing.T, wait, resend time.Duration) {
	t.Helper()
	oldWait, oldResend := readerWait, pingResend
	readerWait, pingResend = wait, resend
	t.Cleanup(func() { readerWait, pingResend = oldWait, oldResend })
}

// restartingGuest is the guest end of a serial line during a guest restart: a
// COM port takes the host's bytes while no agent reads them, and they are lost.
// It drops the first lost lines of each connection, recording their ops, then
// an agent serves the rest; with lost below zero no agent ever comes. closed
// reports each connection the host closed.
type restartingGuest struct {
	lost   int
	mu     sync.Mutex
	ops    []string
	closed chan struct{}
}

func newRestartingGuest(lost int) *restartingGuest {
	return &restartingGuest{lost: lost, closed: make(chan struct{}, 64)}
}

func (g *restartingGuest) client() Client {
	return Client{Dial: func(context.Context) (io.ReadWriteCloser, error) {
		host, guest := net.Pipe()
		go g.serve(guest)
		return host, nil
	}}
}

func (g *restartingGuest) serve(guest net.Conn) {
	defer func() { _ = guest.Close() }()
	br := bufio.NewReader(guest)
	for n := 0; g.lost < 0 || n < g.lost; {
		line, err := br.ReadBytes('\n')
		if err != nil {
			g.closed <- struct{}{}
			return
		}
		var req Request
		if json.Unmarshal(line, &req) != nil || req.Op == "" {
			continue // the leading newline of each request
		}
		g.mu.Lock()
		g.ops = append(g.ops, req.Op)
		g.mu.Unlock()
		n++
	}
	_ = Serve(context.Background(), struct {
		io.Reader
		io.Writer
	}{br, guest})
	g.closed <- struct{}{}
}

// lostOps is the op of every line no agent read.
func (g *restartingGuest) lostOps() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.ops...)
}

// A request sent while a Windows guest on Hyper-V restarted was lost, and exec
// then waited forever on the guest's COM pipe, which takes one client at a
// time, so every later command waited too. A request no agent answers must end
// within the wait with ErrUnanswered, never be sent, and free the channel. exec
// streams, cp in is put and cp out is get.
func TestRequestNoAgentReadsIsNotSentAndEnds(t *testing.T) {
	shortWaits(t, 300*time.Millisecond, 50*time.Millisecond)
	src := filepath.Join(t.TempDir(), "in.txt")
	if err := os.WriteFile(src, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		call func(context.Context, Client) error
	}{
		{"exec", func(ctx context.Context, c Client) error {
			_, err := c.ExecStream(ctx, []string{"echo", "hi"}, nil, "", "", io.Discard, io.Discard)
			return err
		}},
		{"cp in", func(ctx context.Context, c Client) error { return c.Put(ctx, src, "/tmp/in.txt") }},
		{"cp out", func(ctx context.Context, c Client) error { return c.Get(ctx, "/tmp/out.txt", t.TempDir()) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRestartingGuest(-1)
			// Without the wait the call would never return; the deadline makes
			// that a failure instead of a hung test.
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			start := time.Now()
			err := tc.call(ctx, g.client())
			if !errors.Is(err, ErrUnanswered) {
				t.Fatalf("err = %v, want ErrUnanswered", err)
			}
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("took %s to give up on a 300ms wait", took)
			}
			select {
			case <-g.closed:
			case <-time.After(5 * time.Second):
				t.Fatal("the client still holds the connection")
			}
			ops := g.lostOps()
			if len(ops) < 2 {
				t.Errorf("lost lines %v: the ping was not sent again while nothing answered", ops)
			}
			for _, op := range ops {
				if op != OpPing {
					t.Errorf("lost lines %v: a %s request was sent to no agent", ops, op)
				}
			}
		})
	}
}

// The agent of a restarted guest starts reading part way through: the request
// waits for it and then runs, instead of being lost with the first ping.
func TestRequestWaitsForAnAgentThatStartsReadingLate(t *testing.T) {
	shortWaits(t, 5*time.Second, 50*time.Millisecond)
	g := newRestartingGuest(2)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	echo, want := []string{"echo", "hi"}, "hi\n"
	if runtime.GOOS == "windows" {
		echo, want = []string{"cmd", "/c", "echo hi"}, "hi\r\n"
	}
	var out syncBuf
	code, err := g.client().ExecStream(ctx, echo, nil, "", "", &out, io.Discard)
	if err != nil || code != 0 || out.String() != want {
		t.Fatalf("code=%d err=%v out=%q", code, err, out.String())
	}
	if ops := g.lostOps(); len(ops) != 2 || ops[0] != OpPing || ops[1] != OpPing {
		t.Errorf("lost lines %v, want the two pings sent before the agent read", ops)
	}
}

// An agent still writing the answer of a request its client gave up on, which
// takes minutes over a COM port, answers a new ping only after it. Its bytes
// show it reads, so the client keeps waiting past readerWait.
func TestRequestWaitsWhileTheAgentWritesAnotherAnswer(t *testing.T) {
	shortWaits(t, 300*time.Millisecond, 50*time.Millisecond)
	c := Client{Dial: func(context.Context) (io.ReadWriteCloser, error) {
		host, guest := net.Pipe()
		w := &queuedWriter{w: guest}
		// The abandoned answer is a get chunk the agent writes 8 bytes at a
		// time (decision 0046), here for at least three times the wait.
		old, _ := json.Marshal(Response{ID: 7, Data: make([]byte, 1600)})
		w.mu.Lock()
		go func() {
			defer w.mu.Unlock()
			for b := append(old, '\n'); len(b) > 0; b = b[min(8, len(b)):] {
				if _, err := guest.Write(b[:min(8, len(b))]); err != nil {
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		go func() {
			defer func() { _ = guest.Close() }()
			_ = Serve(context.Background(), struct {
				io.Reader
				io.Writer
			}{guest, w})
		}()
		return host, nil
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	if err := c.Ping(ctx); err != nil {
		t.Fatalf("ping of an agent that was writing: %v", err)
	}
	if took := time.Since(start); took < readerWait {
		t.Errorf("answered in %s, before the old answer could have ended", took)
	}
}

// queuedWriter is the agent's writer: one answer at a time, so a new one waits
// for the one being written.
type queuedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (q *queuedWriter) Write(p []byte) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.w.Write(p)
}
