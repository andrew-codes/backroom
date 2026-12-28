package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf16"
)

// fakeConsole stands in for a ConPTY: input typed by the session lands in
// input, and screen output is whatever the test writes to screenW.
type fakeConsole struct {
	mu       sync.Mutex
	input    bytes.Buffer
	rows     uint16
	cols     uint16
	hungUp   bool
	closed   bool
	screenR  *io.PipeReader
	screenW  *io.PipeWriter
	hangOnce sync.Once
	// holdOpen keeps the output open after HangUp, like a process that still
	// holds the console; only Close ends it.
	holdOpen bool
}

func newFakeConsole() *fakeConsole {
	c := &fakeConsole{}
	c.screenR, c.screenW = io.Pipe()
	return c
}

func (c *fakeConsole) Read(b []byte) (int, error) { return c.screenR.Read(b) }

func (c *fakeConsole) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.input.Write(b)
}

func (c *fakeConsole) Resize(rows, cols uint16) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rows, c.cols = rows, cols
	return nil
}

func (c *fakeConsole) HangUp() {
	c.hangOnce.Do(func() {
		c.mu.Lock()
		c.hungUp = true
		hold := c.holdOpen
		c.mu.Unlock()
		if !hold {
			_ = c.screenW.Close()
		}
	})
}

func (c *fakeConsole) Close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	_ = c.screenW.Close()
	_ = c.screenR.Close()
}

func (c *fakeConsole) typed() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.input.String()
}

func (c *fakeConsole) size() (uint16, uint16) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rows, c.cols
}

func (c *fakeConsole) state() (hungUp, closed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hungUp, c.closed
}

// fakeProcess exits when the test says so, or when it is terminated.
type fakeProcess struct {
	done       chan struct{}
	once       sync.Once
	code       int
	err        error
	mu         sync.Mutex
	terminated bool
}

func newFakeProcess() *fakeProcess { return &fakeProcess{done: make(chan struct{})} }

func (p *fakeProcess) exit(code int) { p.once.Do(func() { p.code = code; close(p.done) }) }

func (p *fakeProcess) Wait() (int, error) {
	<-p.done
	return p.code, p.err
}

func (p *fakeProcess) Terminate() error {
	p.mu.Lock()
	p.terminated = true
	p.mu.Unlock()
	p.exit(1)
	return nil
}

func (p *fakeProcess) wasTerminated() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.terminated
}

type consoleResult struct {
	code int
	msg  string
}

// runFake starts runOnConsole on its own goroutine.
func runFake(ctx context.Context, con console, proc consoleProcess, st *execStream, out io.Writer, ack func(int)) <-chan consoleResult {
	res := make(chan consoleResult, 1)
	go func() {
		code, msg := runOnConsole(ctx, con, proc, st, out, ack)
		res <- consoleResult{code, msg}
	}()
	return res
}

func waitResult(t *testing.T, res <-chan consoleResult) consoleResult {
	t.Helper()
	select {
	case r := <-res:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("session did not end")
		return consoleResult{}
	}
}

func TestRunOnConsoleCopiesOutputAndReportsTheExitCode(t *testing.T) {
	con, proc := newFakeConsole(), newFakeProcess()
	var out syncBuf
	st := &execStream{cancel: func() {}}
	res := runFake(context.Background(), con, proc, st, &out, func(int) {})

	_, _ = io.WriteString(con.screenW, "hello\r\n")
	waitFor(t, func() bool { return out.String() == "hello\r\n" }, "output")
	_, _ = io.WriteString(con.screenW, "bye\r\n")
	proc.exit(7)
	r := waitResult(t, res)
	if r.code != 7 || r.msg != "" {
		t.Errorf("result = %+v", r)
	}
	if out.String() != "hello\r\nbye\r\n" {
		t.Errorf("out = %q", out.String())
	}
	if hung, closed := con.state(); !hung || !closed {
		t.Errorf("hungUp=%v closed=%v, want both", hung, closed)
	}
}

func TestRunOnConsoleReportsAWaitError(t *testing.T) {
	con, proc := newFakeConsole(), newFakeProcess()
	proc.err = errors.New("wait for command: boom")
	st := &execStream{cancel: func() {}}
	res := runFake(context.Background(), con, proc, st, io.Discard, func(int) {})
	proc.exit(0)
	if r := waitResult(t, res); r.code != 127 || !strings.Contains(r.msg, "boom") {
		t.Errorf("result = %+v", r)
	}
}

func TestRunOnConsoleFeedsStdinAcksAndEndsWithCtrlZ(t *testing.T) {
	con, proc := newFakeConsole(), newFakeProcess()
	st := &execStream{cancel: func() {}, stdin: newStdinPump()}
	var mu sync.Mutex
	total := 0
	res := runFake(context.Background(), con, proc, st, io.Discard, func(n int) {
		mu.Lock()
		total += n
		mu.Unlock()
	})

	st.stdin.push([]byte("dir\r"), false)
	waitFor(t, func() bool { return con.typed() == "dir\r" }, "typed input")
	st.stdin.push([]byte("exit\r"), true)
	waitFor(t, func() bool { return con.typed() == "dir\rexit\r"+consoleEOF }, "input then the end marker")
	mu.Lock()
	if total != len("dir\r")+len("exit\r") {
		t.Errorf("acked %d bytes", total)
	}
	mu.Unlock()
	proc.exit(0)
	waitResult(t, res)
}

func TestRunOnConsoleFollowsResize(t *testing.T) {
	con, proc := newFakeConsole(), newFakeProcess()
	st := &execStream{cancel: func() {}}
	res := runFake(context.Background(), con, proc, st, io.Discard, func(int) {})
	waitFor(t, func() bool { st.mu.Lock(); defer st.mu.Unlock(); return st.resize != nil }, "resize hook")
	st.resizeTo(40, 132)
	st.resizeTo(0, 10) // ignored: a zero dimension is not a size
	if rows, cols := con.size(); rows != 40 || cols != 132 {
		t.Errorf("size = %dx%d", rows, cols)
	}
	proc.exit(0)
	waitResult(t, res)
}

// An interrupted command that reacts to Ctrl-C ends without being terminated.
func TestRunOnConsoleCancelTypesCtrlCFirst(t *testing.T) {
	con, proc := newFakeConsole(), newFakeProcess()
	st := &execStream{cancel: func() {}}
	ctx, cancel := context.WithCancel(context.Background())
	res := runFake(ctx, con, proc, st, io.Discard, func(int) {})
	cancel()
	waitFor(t, func() bool { return con.typed() == consoleInterrupt }, "Ctrl-C")
	proc.exit(130)
	r := waitResult(t, res)
	if r.code != 130 || r.msg != "" || proc.wasTerminated() {
		t.Errorf("result = %+v, terminated=%v", r, proc.wasTerminated())
	}
}

// A command that ignores Ctrl-C is terminated after the grace period, which
// passes on the clock of a synctest bubble.
func TestRunOnConsoleCancelTerminatesAStubbornCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		con, proc := newFakeConsole(), newFakeProcess()
		st := &execStream{cancel: func() {}}
		ctx, cancel := context.WithCancel(context.Background())
		start := time.Now()
		res := runFake(ctx, con, proc, st, io.Discard, func(int) {})
		cancel()
		r := waitResult(t, res)
		if !proc.wasTerminated() || r.code != 1 {
			t.Errorf("result = %+v, terminated=%v", r, proc.wasTerminated())
		}
		if d := time.Since(start); d != killGrace {
			t.Errorf("terminated after %v, want the %v grace", d, killGrace)
		}
	})
}

// A process that keeps the console open without writing holds the final
// frame back for outputGrace after the command exited, and no longer. The
// session runs in a synctest bubble, so the grace passes on its clock.
func TestRunOnConsoleEndsWhenAHeldConsoleStaysQuiet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		con, proc := newFakeConsole(), newFakeProcess()
		con.holdOpen = true
		var out syncBuf
		st := &execStream{cancel: func() {}}
		res := runFake(context.Background(), con, proc, st, &out, func(int) {})
		_, _ = io.WriteString(con.screenW, "last words")
		proc.exit(3)
		start := time.Now()
		r := <-res
		if r.code != 3 || r.msg != "" || out.String() != "last words" {
			t.Errorf("result = %+v, out = %q", r, out.String())
		}
		if d := time.Since(start); d != outputGrace {
			t.Errorf("the session ended %s after the exit, want %s", d, outputGrace)
		}
	})
}

// slowSink takes each write after a pause, like a host that reads a slow
// console.
type slowSink struct {
	syncBuf
	pause time.Duration
}

func (s *slowSink) Write(p []byte) (int, error) {
	time.Sleep(s.pause)
	return s.syncBuf.Write(p)
}

// The screen a terminal command leaves reaches the host whole, however long
// the host takes for each part of it (decision 0071): a limit that counts the
// time spent sending cuts it on a Windows guest's COM1.
func TestRunOnConsoleDeliversTheWholeScreenToASlowHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		con, proc := newFakeConsole(), newFakeProcess()
		out := &slowSink{pause: 10 * time.Second}
		st := &execStream{cancel: func() {}}
		res := runFake(context.Background(), con, proc, st, out, func(int) {})
		var want strings.Builder
		for i := 1; i <= 3; i++ {
			line := fmt.Sprintf("line %d of 3\r\n", i)
			want.WriteString(line)
			_, _ = io.WriteString(con.screenW, line)
		}
		proc.exit(0)
		if r := <-res; r.code != 0 || r.msg != "" || out.String() != want.String() {
			t.Errorf("result = %+v, out = %q", r, out.String())
		}
	})
}

func decodeEnv(block []uint16) []string {
	var out []string
	start := 0
	for i, c := range block {
		if c != 0 {
			continue
		}
		if i == start { // the final terminator
			break
		}
		out = append(out, string(utf16.Decode(block[start:i])))
		start = i + 1
	}
	return out
}

func TestEnvBlock(t *testing.T) {
	block := envBlock([]string{
		"Path=C:\\Windows",
		"TERM=xterm",
		"term=vt100",               // same name as TERM on Windows: the later entry wins
		"=C:=C:\\work",             // a name may start with "="
		"noequals",                 // dropped
		"BAD=a\x00b",               // dropped
		"EMPTY=",                   // an empty value is kept
		"UNI=caf\u00e9 \U0001F600", // outside the BMP: a surrogate pair
	})
	got := decodeEnv(block)
	want := []string{"=C:=C:\\work", "EMPTY=", "Path=C:\\Windows", "term=vt100", "UNI=caf\u00e9 \U0001F600"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("env = %q, want %q", got, want)
	}
	if n := len(block); n < 2 || block[n-1] != 0 || block[n-2] != 0 {
		t.Errorf("block is not double-NUL terminated: %v", block[max(0, n-3):])
	}
}

func TestEnvBlockEmptyIsTwoNULs(t *testing.T) {
	if block := envBlock(nil); len(block) != 2 || block[0] != 0 || block[1] != 0 {
		t.Errorf("empty block = %v", block)
	}
	if block := envBlock([]string{"", "="}); len(block) != 2 {
		t.Errorf("junk-only block = %v", block)
	}
}

func TestCoordOfClamps(t *testing.T) {
	for in, want := range map[uint16]int16{0: 0, 80: 80, 32767: 32767, 32768: 32767, 65535: 32767} {
		if got := coordOf(in); got != want {
			t.Errorf("coordOf(%d) = %d, want %d", in, got, want)
		}
	}
}
