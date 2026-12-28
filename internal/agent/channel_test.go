package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// These tests own what decision 0060 states: the client finds the agent's
// answer behind what an earlier client left in the console, and an exec whose
// answer never comes ends. The waits run in a synctest bubble, on a clock that
// jumps ahead while everything blocks, so they use the real limits.

// guestLines is the guest's end of a serial line, read one request at a time.
type guestLines struct {
	t    *testing.T
	conn net.Conn
	br   *bufio.Reader
}

func scriptedGuest(t *testing.T, script func(g *guestLines)) Client {
	return pipeClient(func(conn net.Conn) {
		defer func() { _ = conn.Close() }()
		script(&guestLines{t: t, conn: conn, br: bufio.NewReader(conn)})
	})
}

// next is the next request, and false once the host has hung up.
func (g *guestLines) next() (Request, bool) {
	for {
		line, err := g.br.ReadBytes('\n')
		if err != nil {
			return Request{}, false
		}
		var req Request
		if json.Unmarshal(line, &req) == nil && req.Op != "" {
			return req, true
		}
	}
}

func (g *guestLines) answer(resp Response) {
	data, err := json.Marshal(resp)
	if err != nil {
		g.t.Error(err)
		return
	}
	_, _ = g.conn.Write(append(data, '\n')) // the host may have hung up
}

// takeRequest answers pings up to the first other request and returns that one
// unanswered.
func (g *guestLines) takeRequest() (Request, bool) {
	for {
		req, ok := g.next()
		if !ok || req.Op != OpPing {
			return req, ok
		}
		g.answer(Response{ID: req.ID})
	}
}

// serve hands the line to the real agent, freshly started.
func (g *guestLines) serve() {
	_ = Serve(context.Background(), struct {
		io.Reader
		io.Writer
	}{g.br, g.conn})
}

// drain reads until the host hangs up and answers nothing.
func (g *guestLines) drain() {
	for ok := true; ok; {
		_, ok = g.next()
	}
}

// guestStall is how long a stalled guest takes no bytes.
const guestStall = time.Hour

func (g *guestLines) stall() {
	time.Sleep(guestStall)
	g.drain()
}

// endlessWait turns a wait that would never end into a failed test.
func endlessWait(t *testing.T) (context.Context, context.CancelFunc) {
	return context.WithTimeout(t.Context(), 2*guestStall)
}

// The first exec after a guest booted answered nothing, or exited 0 without its
// output: the console still held a piece of an answer the client before it had
// not waited for, and the agent's answer followed on the same line. Every piece
// of every kind of answer, alone or behind another piece, in front of every
// kind of answer.
func TestAnswerIsFoundBehindAnyPieceOfAnEarlierOne(t *testing.T) {
	kinds := []Response{
		{ID: 13523416811312148437, Features: []string{"stdin", "tty", "tunnel"}},
		{ID: 1, Stream: StreamStdout, Data: []byte("ok\n")},
		{ID: 18446744073709551615, ExitCode: 7, Done: true},
		{ID: 42, ExitCode: 127, Error: `exec: "{"id":7}": not found`},
		{ID: 5, Stdout: []byte(`{"id":6,"exit_code":0}`), Stderr: []byte("warn\n")},
		{ID: 77, Unknown: 78},
	}
	const olderPiece = `{"id":9043,"exit_code":0,"fea`
	for _, earlier := range kinds {
		for _, want := range kinds {
			t.Run(fmt.Sprintf("the answer to %d behind the one to %d", want.ID, earlier.ID), func(t *testing.T) {
				t.Parallel()
				old, err := json.Marshal(earlier)
				if err != nil {
					t.Fatal(err)
				}
				answer, err := json.Marshal(want)
				if err != nil {
					t.Fatal(err)
				}
				var line bytes.Buffer
				ch := &channel{conn: struct {
					io.ReadWriter
					io.Closer
				}{&line, nil}, br: bufio.NewReader(&line)}
				tried := 0
				for from := 0; from <= len(old); from++ {
					for to := from; to <= len(old); to++ {
						for _, older := range []string{"", olderPiece} {
							line.WriteString(older)
							line.Write(old[from:to])
							line.Write(answer)
							line.WriteByte('\n')
							got, err := ch.read()
							if err != nil || !reflect.DeepEqual(got, want) {
								t.Fatalf("behind %q%q: got %+v, %v; want %+v", older, old[from:to], got, err, want)
							}
							tried++
						}
					}
				}
				t.Logf("%d lines", tried)
			})
		}
	}
}

// The ping's answer behind such a piece is enough: the request goes out at once
// and not after the second ping, and the output is not lost.
func TestFirstExecAfterAnUnfinishedAnswerRunsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := scriptedGuest(t, func(g *guestLines) {
			ping, ok := g.next()
			if !ok || ping.Op != OpPing {
				t.Errorf("first request %+v, want a ping", ping)
				return
			}
			_, _ = io.WriteString(g.conn, `l"]`) // the end of an earlier ping's answer, its newline lost
			g.answer(Response{ID: ping.ID, Features: []string{"stdin"}})
			req, ok := g.next()
			if !ok {
				return
			}
			_, _ = io.WriteString(g.conn, `{"id":7,"exit_code":0,"featu`)
			g.answer(Response{ID: req.ID, Stream: StreamStdout, Data: []byte("ok\n")})
			g.answer(Response{ID: req.ID, Done: true})
		})
		start := time.Now()
		var out syncBuf
		code, err := c.ExecStream(t.Context(), []string{"echo", "ok"}, nil, "", "", &out, nil)
		if err != nil || code != 0 || out.String() != "ok\n" {
			t.Fatalf("code=%d err=%v out=%q, want 0, nil and ok", code, err, out.String())
		}
		if took := time.Since(start); took > 0 {
			t.Errorf("took %s, want no wait for a second ping", took)
		}
	})
}

// requests are the calls that wait for an answer from the guest: exec streams
// or, with an agent from before streaming, runs buffered; cp in is put and cp
// out is get.
var requests = map[string]func(context.Context, string, Client) error{
	"exec": func(ctx context.Context, _ string, c Client) error {
		_, err := c.ExecStream(ctx, []string{"make"}, nil, "", "", io.Discard, io.Discard)
		return err
	},
	"buffered exec": func(ctx context.Context, _ string, c Client) error {
		_, err := c.Exec(ctx, []string{"make"}, nil, "", "")
		return err
	},
	"cp in": func(ctx context.Context, dir string, c Client) error {
		return c.Put(ctx, filepath.Join(dir, "in.txt"), "/tmp/in.txt")
	},
	"cp out": func(ctx context.Context, dir string, c Client) error { return c.Get(ctx, "/tmp/out.txt", dir) },
}

// A request whose answer will not come used to wait for ever. Whatever became
// of the agent that took it, the call ends with ErrAnswerLost, says what is
// known, and lets go of the console, within the limit docs/cli/index.md gives.
func TestRequestWhoseAnswerNeverComesEnds(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "in.txt"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		after  func(g *guestLines) // what the guest does once it took the request
		within time.Duration
		says   string
	}{
		{"the agent restarts", func(g *guestLines) { g.serve() }, 30 * time.Second, "the agent does not know the request"},
		{"the guest restarts and loses two minutes of pings", func(g *guestLines) {
			for start := time.Now(); time.Since(start) < 2*time.Minute; {
				if _, ok := g.next(); !ok {
					return
				}
			}
			g.serve()
		}, 150 * time.Second, "the agent does not know the request"},
		{"the agent reads on and answers nothing", (*guestLines).drain, 330 * time.Second, "nothing came back in 5m0s"},
		{"the guest takes no more bytes", (*guestLines).stall, 330 * time.Second, "nothing came back in 5m0s"},
	} {
		for name, call := range requests {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					c := scriptedGuest(t, func(g *guestLines) {
						if _, ok := g.takeRequest(); ok {
							tc.after(g)
						}
					})
					ctx, cancel := endlessWait(t)
					defer cancel()
					start := time.Now()
					err := call(ctx, dir, c)
					if !errors.Is(err, ErrAnswerLost) || !strings.Contains(err.Error(), tc.says) {
						t.Fatalf("err = %v, want ErrAnswerLost that says %q", err, tc.says)
					}
					if took := time.Since(start); took > tc.within {
						t.Errorf("took %s, want at most %s", took, tc.within)
					}
					time.Sleep(guestStall) // the bubble fails when a guest is still on the line
				})
			})
		}
	}
}

// Intent: Client.PingEvery, which the slow tests shorten, sets the pace of the
// wait for a command and for a tunnel alike: a silent guest is given up after
// 20 pings of that length (decision 0060), and the error says how long that was.
func TestPingIntervalSetsHowLongASilentGuestIsWaitedFor(t *testing.T) {
	for name, wait := range map[string]func(*testing.T, context.Context) error{
		"a command": func(t *testing.T, ctx context.Context) error {
			c := scriptedGuest(t, func(g *guestLines) {
				g.takeRequest()
				g.drain()
			})
			c.PingEvery = time.Second
			_, err := c.ExecStream(ctx, []string{"make"}, nil, "", "", nil, nil)
			return err
		},
		"a tunnel": func(t *testing.T, ctx context.Context) error {
			silent := false
			c := replyingGuest(t, func(r Request) *Response {
				switch {
				case r.Op == OpTunnelData:
					silent = true
				case silent:
				case r.Op == OpTunnel:
					return &Response{ID: r.ID, Stream: StreamTunnel}
				case r.Op == OpPing:
					return &Response{ID: r.ID}
				}
				return nil
			})
			c.PingEvery = time.Second
			tn, err := c.Tunnel(ctx, 80, "tcp")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tn.Close() })
			if _, err := tn.Write([]byte("GET /")); err != nil {
				t.Fatal(err)
			}
			_, err = tn.Read(make([]byte, 1))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := endlessWait(t)
				defer cancel()
				start := time.Now()
				err := wait(t, ctx)
				if !errors.Is(err, ErrAnswerLost) || !strings.Contains(err.Error(), "nothing came back in 20s") {
					t.Fatalf("err = %v, want ErrAnswerLost after 20s of silence", err)
				}
				if took := time.Since(start); took < 20*time.Second || took > 25*time.Second {
					t.Errorf("took %s, want between 20s and 25s", took)
				}
			})
		})
	}
}

// A request the guest does not even take whole must end too.
func TestRequestTheGuestDoesNotTakeEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := scriptedGuest(t, func(g *guestLines) {
			ping, _ := g.next()
			g.answer(Response{ID: ping.ID})
			g.stall()
		})
		ctx, cancel := endlessWait(t)
		defer cancel()
		start := time.Now()
		if _, err := c.ExecStream(ctx, []string{"make"}, nil, "", "", nil, nil); !errors.Is(err, ErrAnswerLost) {
			t.Fatalf("err = %v, want ErrAnswerLost", err)
		}
		if took := time.Since(start); took > 330*time.Second {
			t.Errorf("took %s, want at most 330s", took)
		}
		time.Sleep(guestStall)
	})
}

// A command may print nothing for as long as it likes. The agent still answers
// pings then, one built before Request.Of included, and as long as it does the
// command must be left alone and the driver not be asked about a pause.
func TestQuietCommandRunsForADay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := scriptedGuest(t, func(g *guestLines) {
			req, _ := g.takeRequest()
			time.AfterFunc(24*time.Hour, func() {
				g.answer(Response{ID: req.ID, Stream: StreamStdout, Data: []byte("built\n")})
				g.answer(Response{ID: req.ID, Done: true, ExitCode: 3})
			})
			_, _ = g.takeRequest() // answers pings until the host hangs up
		})
		c.Paused = func(context.Context) bool {
			t.Error("asked about a pause while the agent answered every ping")
			return false
		}
		var out syncBuf
		code, err := c.ExecStream(t.Context(), []string{"make"}, nil, "", "", &out, nil)
		if err != nil || code != 3 || out.String() != "built\n" {
			t.Fatalf("code=%d err=%v out=%q, want 3, nil and built", code, err, out.String())
		}
	})
}

// `backroom pause` in another terminal freezes the guest with its command. The
// command goes on after `backroom resume`, however long the pause was.
func TestCommandOutlivesAPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		paused := func() bool {
			at := time.Since(start)
			return at > time.Minute && at < 9*time.Hour
		}
		c := scriptedGuest(t, func(g *guestLines) {
			req, _ := g.takeRequest()
			for time.Since(start) < 10*time.Hour {
				ping, ok := g.next()
				if !ok {
					return
				}
				for paused() {
					time.Sleep(time.Second)
				}
				g.answer(Response{ID: ping.ID})
			}
			g.answer(Response{ID: req.ID, Done: true, ExitCode: 3})
		})
		c.Paused = func(context.Context) bool { return paused() }
		if code, err := c.ExecStream(t.Context(), []string{"make"}, nil, "", "", nil, nil); err != nil || code != 3 {
			t.Fatalf("code=%d err=%v, want 3 and nil", code, err)
		}
	})
}

// unscrolledPager takes an hour for each piece of output.
type unscrolledPager struct{ syncBuf }

func (w *unscrolledPager) Write(p []byte) (int, error) {
	time.Sleep(time.Hour)
	return w.syncBuf.Write(p)
}

// While the reader of the output does not take it, the client reads nothing
// from the guest either, which must not pass for a guest that stopped.
func TestCommandOutlivesASlowReaderOfItsOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := scriptedGuest(t, func(g *guestLines) {
			req, _ := g.takeRequest()
			for _, part := range []string{"one\n", "two\n"} {
				g.answer(Response{ID: req.ID, Stream: StreamStdout, Data: []byte(part)})
			}
			g.answer(Response{ID: req.ID, Done: true, ExitCode: 3})
		})
		var out unscrolledPager
		code, err := c.ExecStream(t.Context(), []string{"make"}, nil, "", "", &out, nil)
		if err != nil || code != 3 || out.String() != "one\ntwo\n" {
			t.Fatalf("code=%d err=%v out=%q", code, err, out.String())
		}
	})
}

// heldLine is a serial line whose guest end stops the agent in the middle of
// writing the last answer to request 1.
type heldLine struct {
	in      chan []byte
	reads   chan struct{} // one per read, so the line before it was handled
	writing chan struct{} // the last answer to request 1 is being written
	release chan struct{} // lets it go on

	mu  sync.Mutex
	out []Response
}

func (l *heldLine) Read(p []byte) (int, error) {
	l.reads <- struct{}{}
	line, ok := <-l.in
	if !ok {
		return 0, io.EOF
	}
	return copy(p, line), nil
}

func (l *heldLine) Write(p []byte) (int, error) {
	var resp Response
	if err := json.Unmarshal(p, &resp); err != nil {
		return 0, err
	}
	if resp.ID == 1 && resp.Stream == "" {
		close(l.writing)
		<-l.release
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.out = append(l.out, resp)
	return len(p), nil
}

// ask pings about request 1 and returns once the agent has handled the ping's
// line.
func (l *heldLine) ask(t *testing.T, id uint64) {
	t.Helper()
	l.in <- requestBytes(t, Request{ID: id, Op: OpPing, Of: 1})
	<-l.reads
}

// answerTo is the answer to request id, once it has been written.
func (l *heldLine) answerTo(t *testing.T, id uint64) Response {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		l.mu.Lock()
		for _, r := range l.out {
			if r.ID == id {
				l.mu.Unlock()
				return r
			}
		}
		l.mu.Unlock()
	}
	t.Fatalf("no answer to %d", id)
	return Response{}
}

func requestBytes(t *testing.T, r Request) []byte {
	t.Helper()
	line, err := requestLine(r)
	if err != nil {
		t.Fatal(err)
	}
	return line
}

// The host drops a command once the agent says it does not hold it, so the
// agent may say so only when the last answer has gone out, and must say so from
// then on and of a request it never read.
func TestAgentHoldsARequestUntilItsLastAnswerIsWritten(t *testing.T) {
	file := filepath.Join(t.TempDir(), "out.txt")
	if err := os.WriteFile(file, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	echo := []string{"echo", "hi"}
	if runtime.GOOS == "windows" {
		echo = []string{"cmd", "/c", "echo hi"}
	}
	for _, req := range []Request{
		{ID: 1, Op: OpExecStream, Command: echo},
		{ID: 1, Op: OpExec, Command: echo},
		{ID: 1, Op: OpGet, Path: file, Xfer: "aabbccddeeff001122334455", Length: ChunkSize},
		{ID: 1, Op: OpTunnel, Proto: "tcp"}, // port 0: the answer is a failure
	} {
		t.Run(req.Op, func(t *testing.T) {
			l := &heldLine{in: make(chan []byte), reads: make(chan struct{}), writing: make(chan struct{}), release: make(chan struct{})}
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				_ = Serve(context.Background(), l)
			}()
			<-l.reads
			l.ask(t, 2)
			if got := l.answerTo(t, 2).Unknown; got != 1 {
				t.Errorf("before the request: unknown = %d, want 1", got)
			}
			l.in <- requestBytes(t, req)
			<-l.reads
			<-l.writing
			l.ask(t, 3)
			close(l.release)
			if got := l.answerTo(t, 3).Unknown; got != 0 {
				t.Errorf("while the last answer was being written: unknown = %d, want 0", got)
			}
			// The agent lets go of the request just after the write returns.
			id := uint64(4)
			for l.ask(t, id); l.answerTo(t, id).Unknown != 1; l.ask(t, id) {
				if id++; id > 5000 {
					t.Fatal("the agent holds the request after its last answer")
				}
				time.Sleep(time.Millisecond)
			}
			close(l.in)
			<-ended
		})
	}
}
