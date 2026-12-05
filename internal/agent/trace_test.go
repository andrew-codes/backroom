package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// traceLog collects the lines of the guest agent's trace.
type traceLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *traceLog) add(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *traceLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// count is how many trace lines contain sub.
func (l *traceLog) count(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, sub) {
			n++
		}
	}
	return n
}

// captureTrace installs a trace sink for the test.
func captureTrace(t *testing.T) *traceLog {
	t.Helper()
	l := &traceLog{}
	SetTrace(l.add)
	t.Cleanup(func() { SetTrace(nil) })
	return l
}

// scriptedRW is a port whose input and writes the test decides.
type scriptedRW struct {
	io.Reader
	write func([]byte) (int, error)
}

func (s scriptedRW) Write(b []byte) (int, error) { return s.write(b) }

func TestServeTracesRequestsAndReplies(t *testing.T) {
	trace := captureTrace(t)
	c := serveOn(t)
	ctx := context.Background()
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		// The environment and the command line are secrets the trace must not hold.
		r, err := c.Exec(ctx, []string{"sh", "-c", "exit 3", "marker-arg-9f2"}, map[string]string{"TOKEN": "marker-secret-7c1"}, "", "")
		if err != nil || r.ExitCode != 3 {
			t.Fatalf("exec = %+v, %v", r, err)
		}
	}
	waitFor(t, func() bool {
		return trace.count("exit err=<nil>") > 0 && trace.count("enter") == trace.count("exit err=")
	}, "every Serve to exit")

	text := trace.text()
	for _, want := range []string{
		"enter",
		"req id=",
		"op=ping",
		"resp id=",
		"reply exit=0",
		"request loop ends: EOF",
		"exit err=<nil>",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("trace lacks %q:\n%s", want, text)
		}
	}
	if runtime.GOOS != "windows" {
		for _, want := range []string{"op=exec", "handled id=", "reply exit=3"} {
			if !strings.Contains(text, want) {
				t.Errorf("trace lacks %q:\n%s", want, text)
			}
		}
	}
	for _, secret := range []string{"marker-secret-7c1", "marker-arg-9f2", "TOKEN"} {
		if strings.Contains(text, secret) {
			t.Errorf("the trace leaks %q:\n%s", secret, text)
		}
	}
	// A request is named by the id its reply carries.
	reqID := regexp.MustCompile(`req id=(\d+) op=ping`).FindStringSubmatch(text)
	if reqID == nil || !strings.Contains(text, "resp id="+reqID[1]+" reply") {
		t.Errorf("no reply traced for the ping:\n%s", text)
	}
}

func TestServeTraceReportsWriteFailures(t *testing.T) {
	ping := `{"id":7,"op":"ping"}` + "\n"
	for _, tc := range []struct {
		name    string
		write   func([]byte) (int, error)
		wantErr string
		wantOut string
	}{
		{"error", func([]byte) (int, error) { return 0, errors.New("port went away") }, "err=port went away", "wrote=0B"},
		{"short", func(b []byte) (int, error) { return len(b) / 2, nil }, "err=short write", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := captureTrace(t)
			if err := Serve(context.Background(), scriptedRW{Reader: strings.NewReader(ping), write: tc.write}); err != nil {
				t.Fatalf("Serve = %v", err)
			}
			text := trace.text()
			for _, want := range []string{"resp id=7 reply", tc.wantErr, tc.wantOut} {
				if !strings.Contains(text, want) {
					t.Errorf("trace lacks %q:\n%s", want, text)
				}
			}
		})
	}
}

func TestServeTraceBoundsDroppedLines(t *testing.T) {
	trace := captureTrace(t)
	input := strings.Repeat("noise\n", 8) + `{"id":1,"op":"ping"}` + "\n"
	if err := Serve(context.Background(), scriptedRW{Reader: strings.NewReader(input), write: func(b []byte) (int, error) { return len(b), nil }}); err != nil {
		t.Fatal(err)
	}
	if got := trace.count("dropped a line of 6B"); got != droppedTraceLimit {
		t.Errorf("%d dropped lines traced one by one, want %d:\n%s", got, droppedTraceLimit, trace.text())
	}
	if trace.count("dropped 8 lines in all") != 1 {
		t.Errorf("no count of the dropped lines:\n%s", trace.text())
	}
}

func TestFrameTraceSummarizesStreams(t *testing.T) {
	trace := captureTrace(t)
	ft := newFrameTrace(1)
	for i := 0; i < 100; i++ {
		ft.note(Response{ID: 9, Stream: StreamStdout, Data: []byte("x")}, 50, 50, nil, time.Millisecond)
	}
	// A failed or slow frame of the same stream is traced whatever its position.
	ft.note(Response{ID: 9, Stream: StreamStdout}, 50, 10, io.ErrShortWrite, time.Millisecond)
	ft.note(Response{ID: 9, Stream: StreamStderr}, 50, 50, nil, 3*time.Second)
	ft.note(Response{ID: 9, Done: true, ExitCode: 4, Error: "secret command text"}, 40, 40, nil, time.Millisecond)

	if got := trace.count("stream=stdout"); got != streamFrameTraceLimit+1 {
		t.Errorf("%d stdout frames traced, want the first %d and the failed one:\n%s", got, streamFrameTraceLimit, trace.text())
	}
	if trace.count("stream=stderr") != 1 {
		t.Errorf("the slow frame was not traced:\n%s", trace.text())
	}
	last := trace.lines[len(trace.lines)-1]
	for _, want := range []string{"resp id=9 done exit=4 error=set", "frames=103"} {
		if !strings.Contains(last, want) {
			t.Errorf("final frame line %q lacks %q", last, want)
		}
	}
	if strings.Contains(trace.text(), "secret command text") {
		t.Errorf("the trace holds an error text:\n%s", trace.text())
	}
	if len(ft.streams) != 0 {
		t.Errorf("%d streams still tracked after the final frame", len(ft.streams))
	}
}

func TestNoTraceByDefault(t *testing.T) {
	SetTrace(nil)
	if tracing() {
		t.Fatal("tracing is on without SetTrace")
	}
	// Nothing to assert beyond not panicking: every trace call must be a no-op.
	if err := Serve(context.Background(), scriptedRW{Reader: strings.NewReader(`{"id":1,"op":"ping"}` + "\n"), write: func(b []byte) (int, error) { return len(b), nil }}); err != nil {
		t.Fatal(err)
	}
}

func TestRequestTraceBoundsStreamData(t *testing.T) {
	rt := newRequestTrace()
	traced := 0
	for i := 0; i < 100; i++ {
		if rt.traced(Request{ID: 5, Op: OpStdin}) {
			traced++
		}
	}
	if traced != streamFrameTraceLimit {
		t.Errorf("%d of 100 stdin requests traced, want %d", traced, streamFrameTraceLimit)
	}
	if !rt.traced(Request{ID: 5, Op: OpExecStream}) || !rt.traced(Request{ID: 5, Op: OpCancel}) {
		t.Error("a request that is not stream data must always be traced")
	}
	for id := uint64(0); id < 3*maxTracedStreams; id++ {
		rt.traced(Request{ID: id, Op: OpTunnelAck})
	}
	if len(rt.seen) > maxTracedStreams {
		t.Errorf("%d ids remembered, want at most %d", len(rt.seen), maxTracedStreams)
	}
}
