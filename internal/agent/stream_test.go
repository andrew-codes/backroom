package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func skipWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
}

// syncBuf is a goroutine-safe buffer.
type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestExecStreamKeepsStreamsSeparateAndPassesExitCode(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	var out, errb syncBuf
	code, err := c.ExecStream(context.Background(), []string{"sh", "-c", `echo "out $G"; echo err >&2; pwd; exit 3`}, map[string]string{"G": "hi"}, "/", "", &out, &errb)
	if err != nil || code != 3 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if out.String() != "out hi\n/\n" || errb.String() != "err\n" {
		t.Errorf("stdout=%q stderr=%q", out.String(), errb.String())
	}
	// Nil writers discard.
	if code, err := c.ExecStream(context.Background(), []string{"sh", "-c", "echo x; echo y >&2"}, nil, "", "", nil, nil); err != nil || code != 0 {
		t.Errorf("nil writers: %d %v", code, err)
	}
}

// goOnWriter creates the file path at the first write it gets.
type goOnWriter struct {
	syncBuf
	path string
}

func (w *goOnWriter) Write(p []byte) (int, error) {
	if w.String() == "" {
		if err := os.WriteFile(w.path, nil, 0o600); err != nil {
			return 0, err
		}
	}
	return w.syncBuf.Write(p)
}

// The command goes on only once the host has its first line, so an agent that
// kept the output until the command finished would never end the exec.
func TestExecStreamDeliversOutputWhileTheCommandRuns(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out := &goOnWriter{path: filepath.Join(t.TempDir(), "go on")}
	code, err := c.ExecStream(ctx, []string{"sh", "-c", `echo first; until [ -e "$GO_ON" ]; do sleep 0.01; done; echo second`},
		map[string]string{"GO_ON": out.path}, "", "", out, nil)
	if err != nil || code != 0 || out.String() != "first\nsecond\n" {
		t.Fatalf("code=%d err=%v out=%q, want the first line while the command still runs", code, err, out.String())
	}
}

func TestExecStreamLargeOutputAndSlowReader(t *testing.T) {
	skipWindows(t)
	t.Parallel()
	c := serveOn(t)
	var out syncBuf
	code, err := c.ExecStream(context.Background(), []string{"sh", "-c", "head -c 3000000 /dev/zero | tr '\\0' x"}, nil, "", "", &out, nil)
	if err != nil || code != 0 || len(out.String()) != 3000000 {
		t.Fatalf("code=%d err=%v len=%d", code, err, len(out.String()))
	}
	// A slow reader holds the command back instead of buffering for it.
	slow := &slowWriter{delay: 20 * time.Millisecond}
	if _, err := c.ExecStream(context.Background(), []string{"sh", "-c", "head -c 200000 /dev/zero"}, nil, "", "", slow, nil); err != nil {
		t.Fatal(err)
	}
	if slow.n != 200000 || slow.writes < 2 {
		t.Errorf("n=%d writes=%d", slow.n, slow.writes)
	}
}

type slowWriter struct {
	delay  time.Duration
	n      int
	writes int
}

func (w *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(w.delay)
	w.n += len(p)
	w.writes++
	return len(p), nil
}

func TestExecStreamCancelStopsTheCommandAndKeepsItsOutput(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	ctx, cancel := context.WithCancel(context.Background())
	var out, errb syncBuf
	go func() {
		for out.String() == "" || errb.String() == "" {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	start := time.Now()
	// The pipeline's children must die with the shell: sleep holds the pipes.
	code, err := c.ExecStream(ctx, []string{"sh", "-c", "echo before; echo oops >&2; sleep 30; echo after"}, nil, "", "", &out, &errb)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if code == 0 {
		t.Errorf("a stopped command must not report success, got %d", code)
	}
	if out.String() != "before\n" || errb.String() != "oops\n" {
		t.Errorf("stdout=%q stderr=%q", out.String(), errb.String())
	}
	if time.Since(start) > 5*time.Second {
		t.Error("cancel did not stop the command")
	}
}

func TestExecStreamErrors(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	ctx := context.Background()
	if _, err := c.ExecStream(ctx, nil, nil, "", "", nil, nil); err == nil || !strings.Contains(err.Error(), "empty command") {
		t.Errorf("empty command err = %v", err)
	}
	code, err := c.ExecStream(ctx, []string{"/no/such/binary"}, nil, "", "", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "guest exec") || code != 127 {
		t.Errorf("missing binary: %d %v", code, err)
	}
	if _, err := (Client{Dial: func(context.Context) (io.ReadWriteCloser, error) { return nil, errors.New("no pipe") }}).ExecStream(ctx, []string{"true"}, nil, "", "", nil, nil); err == nil || !strings.Contains(err.Error(), "no pipe") {
		t.Errorf("dial err = %v", err)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("sink closed") }

func TestExecStreamStopsTheCommandWhenTheSinkFails(t *testing.T) {
	skipWindows(t)
	t.Parallel()
	c := serveOn(t)
	start := time.Now()
	_, err := c.ExecStream(context.Background(), []string{"sh", "-c", "echo hi; sleep 30"}, nil, "", "", failWriter{}, nil)
	if err == nil || !strings.Contains(err.Error(), "sink closed") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("slow")
	}
}

// oldAgent answers like a guest agent built before streaming: it knows ping and
// exec only.
func oldAgent(t *testing.T) Client {
	t.Helper()
	return Client{Dial: func(context.Context) (io.ReadWriteCloser, error) {
		host, guest := net.Pipe()
		go func() {
			defer func() { _ = guest.Close() }()
			br := bufio.NewReader(guest)
			for {
				line, err := br.ReadBytes('\n')
				if err != nil {
					return
				}
				var req Request
				if json.Unmarshal(line, &req) != nil || req.Op == "" {
					continue
				}
				resp := Response{ID: req.ID}
				switch req.Op {
				case OpPing: // answered with no features
				case OpExec:
					resp.Stdout, resp.Stderr, resp.ExitCode = []byte("buffered out"), []byte("buffered err"), 4
				default:
					resp.Error = `unknown op "` + req.Op + `"`
				}
				data, _ := json.Marshal(resp)
				_, _ = guest.Write(append(data, '\n'))
			}
		}()
		return host, nil
	}}
}

func TestExecStreamFallsBackToBufferedExecOnAnOldAgent(t *testing.T) {
	var out, errb syncBuf
	code, err := oldAgent(t).ExecStream(context.Background(), []string{"x"}, nil, "", "", &out, &errb)
	if err != nil || code != 4 || out.String() != "buffered out" || errb.String() != "buffered err" {
		t.Fatalf("code=%d err=%v out=%q err=%q", code, err, out.String(), errb.String())
	}
	// A failing sink still reports its error after the fallback.
	if _, err := oldAgent(t).ExecStream(context.Background(), []string{"x"}, nil, "", "", failWriter{}, nil); err == nil {
		t.Error("want the sink error")
	}
	if _, err := oldAgent(t).ExecStream(context.Background(), []string{"x"}, nil, "", "", &out, failWriter{}); err == nil {
		t.Error("want the sink error")
	}
}

func TestExecStreamStopsWaitingOnAGuestThatNeverAnswers(t *testing.T) {
	old := cancelGrace
	cancelGrace = 100 * time.Millisecond
	t.Cleanup(func() { cancelGrace = old })

	c := Client{Dial: func(context.Context) (io.ReadWriteCloser, error) {
		host, guest := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, guest) }() // reads, never answers
		return host, nil
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.ExecStream(ctx, []string{"sleep", "30"}, nil, "", "", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Error("did not give up")
	}
}

func TestServeStopsStreamingCommandsWhenTheConnectionEnds(t *testing.T) {
	skipWindows(t)
	t.Parallel()
	client, server := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), server) }()

	data, _ := json.Marshal(Request{ID: 5, Op: OpExecStream, Command: []string{"sleep", "30"}})
	_, _ = client.Write(append(data, '\n'))
	time.Sleep(200 * time.Millisecond)
	_ = client.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve kept the command running after the host hung up")
	}
}

func TestServeCancelOfAnUnknownIDIsIgnored(t *testing.T) {
	client, server := net.Pipe()
	go func() { _ = Serve(context.Background(), server) }()
	defer func() { _ = client.Close() }()
	_, _ = client.Write([]byte("{\"id\":1,\"op\":\"cancel\"}\n{\"id\":2,\"op\":\"ping\"}\n"))
	line, err := bufio.NewReader(client).ReadBytes('\n')
	if err != nil || !strings.Contains(string(line), `"id":2`) {
		t.Fatalf("read %q, %v", line, err)
	}
}

// Each frame carries the CRC-32C of its data, and the writer counts what it
// sent for the final frame, so the host tells a frame the line lost or damaged
// (decision 0071).
func TestFrameWriterSplitsLargeWritesAndStopsOnSendError(t *testing.T) {
	var frames []Response
	w := &frameWriter{id: 1, stream: StreamStdout, send: func(r Response) error {
		frames = append(frames, r)
		return nil
	}}
	data := []byte(strings.Repeat("abcdefg", (2*chunkSize+5)/7+1))[:2*chunkSize+5]
	n, err := w.Write(data)
	if err != nil || n != 2*chunkSize+5 || len(frames) != 3 || len(frames[2].Data) != 5 {
		t.Fatalf("n=%d err=%v frames=%d", n, err, len(frames))
	}
	for i, f := range frames {
		if want := data[i*chunkSize : min((i+1)*chunkSize, len(data))]; f.Sum != chunkSum(want) || !bytes.Equal(f.Data, want) {
			t.Errorf("frame %d: %d bytes with sum %s, want the %d bytes from %d with sum %s", i, len(f.Data), f.Sum, len(want), i*chunkSize, chunkSum(want))
		}
	}
	if w.sent != 2*chunkSize+5 {
		t.Errorf("sent = %d", w.sent)
	}
	stopped := false
	w = &frameWriter{id: 1, stream: StreamStderr, stop: func() { stopped = true }, send: func(Response) error { return errors.New("gone") }}
	if _, err := w.Write([]byte("x")); err == nil || !stopped {
		t.Errorf("err=%v stopped=%v", err, stopped)
	}
}

func TestExecStreamRejectsAnUnknownUser(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	code, err := c.ExecStream(context.Background(), []string{"true"}, nil, "", "no-such-user-xyz", nil, nil)
	if err == nil || code != 127 {
		t.Errorf("code=%d err=%v", code, err)
	}
}

// pipeClient returns a Client whose connection is served by handle.
func pipeClient(handle func(net.Conn)) Client {
	return Client{Dial: func(context.Context) (io.ReadWriteCloser, error) {
		c, s := net.Pipe()
		go handle(s)
		return c, nil
	}}
}

func TestExecStreamReportsAConnectionThatDropsOrIsNoisy(t *testing.T) {
	ctx := context.Background()
	// The guest hangs up before sending the request: the write fails.
	hangup := pipeClient(func(s net.Conn) { _ = s.Close() })
	if _, err := hangup.ExecStream(ctx, []string{"x"}, nil, "", "", nil, nil); err == nil || !strings.Contains(err.Error(), "guest agent") {
		t.Errorf("hang up before request: %v", err)
	}
	// The guest hangs up after reading the request: the read fails.
	drop := pipeClient(func(s net.Conn) {
		br := bufio.NewReader(s)
		_, _ = br.ReadBytes('\n')
		_, _ = br.ReadBytes('\n')
		_ = s.Close()
	})
	if _, err := drop.ExecStream(ctx, []string{"x"}, nil, "", "", nil, nil); err == nil || !strings.Contains(err.Error(), "guest agent") {
		t.Errorf("hang up mid-stream: %v", err)
	}
	// Noise and answers for other requests are skipped; a plain error ends the call.
	noisy := pipeClient(func(s net.Conn) {
		defer func() { _ = s.Close() }()
		br := bufio.NewReader(s)
		_, _ = br.ReadBytes('\n')
		line, _ := br.ReadBytes('\n')
		var req Request
		_ = json.Unmarshal(line, &req)
		_, _ = s.Write([]byte("not json\n"))
		other, _ := json.Marshal(Response{ID: req.ID + 1, Done: true})
		_, _ = s.Write(append(other, '\n'))
		fail, _ := json.Marshal(Response{ID: req.ID, Error: "boom"})
		_, _ = s.Write(append(fail, '\n'))
	})
	if _, err := noisy.ExecStream(ctx, []string{"x"}, nil, "", "", nil, nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("guest error: %v", err)
	}
}

func TestExecStreamBackgroundGrandchildStillReportsRealExit(t *testing.T) {
	skipWindows(t)
	t.Parallel()
	c := serveOn(t)
	var out syncBuf
	// The grandchild keeps the pipes open after sh exits 0.
	code, err := c.ExecStream(context.Background(), []string{"sh", "-c", "sleep 6 & echo started"}, nil, "", "", &out, nil)
	if err != nil || code != 0 || out.String() != "started\n" {
		t.Fatalf("code=%d err=%v out=%q", code, err, out.String())
	}
}

func TestExecStreamCancelledCommandThatExitsZeroReportsCancel(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	ctx, cancel := context.WithCancel(context.Background())
	var out syncBuf
	go func() {
		for out.String() == "" {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	code, err := c.ExecStream(ctx, []string{"sh", "-c", `trap 'exit 0' TERM; echo ready; while :; do sleep 0.1; done`}, nil, "", "", &out, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if code != 0 {
		t.Errorf("code = %d, want the command's real exit 0", code)
	}
	if out.String() != "ready\n" {
		t.Errorf("out = %q", out.String())
	}
}
