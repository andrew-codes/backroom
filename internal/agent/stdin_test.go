package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestPingAdvertisesFeatures(t *testing.T) {
	resp, err := serveOn(t).do(context.Background(), Request{Op: OpPing})
	if err != nil {
		t.Fatal(err)
	}
	want := features()
	if len(resp.Features) != len(want) || resp.Features[0] != FeatureStdin {
		t.Errorf("features = %v, want %v", resp.Features, want)
	}
}

func TestExecStreamStdinReachesTheCommandAndEndsWithEOF(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	var out, errb syncBuf
	code, err := c.ExecStreamIO(context.Background(), []string{"sh", "-c", "cat; echo done >&2"}, nil, "", "",
		StreamIO{Stdin: strings.NewReader("hello\nworld\n"), Stdout: &out, Stderr: &errb})
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if out.String() != "hello\nworld\n" || errb.String() != "done\n" {
		t.Errorf("stdout=%q stderr=%q", out.String(), errb.String())
	}
}

func TestExecStreamStdinLargerThanTheWindow(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	const size = 3<<20 + 123
	in := bytes.Repeat([]byte("0123456789abcdef"), size/16+1)[:size]
	var out syncBuf
	code, err := c.ExecStreamIO(context.Background(), []string{"sh", "-c", "wc -c"}, nil, "", "",
		StreamIO{Stdin: bytes.NewReader(in), Stdout: &out})
	if err != nil || code != 0 || strings.TrimSpace(out.String()) != "3145851" {
		t.Fatalf("code=%d err=%v out=%q", code, err, out.String())
	}
}

func TestExecStreamStdinIsInteractive(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	pr, pw := io.Pipe()
	var out syncBuf
	done := make(chan error, 1)
	go func() {
		_, err := c.ExecStreamIO(context.Background(), []string{"cat"}, nil, "", "", StreamIO{Stdin: pr, Stdout: &out})
		done <- err
	}()
	_, _ = pw.Write([]byte("one\n"))
	waitFor(t, func() bool { return out.String() == "one\n" }, "echo of the first line while stdin is still open")
	_, _ = pw.Write([]byte("two\n"))
	_ = pw.Close()
	if err := <-done; err != nil || out.String() != "one\ntwo\n" {
		t.Errorf("err=%v out=%q", err, out.String())
	}
}

func TestExecStreamCommandThatIgnoresStdinDoesNotStall(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	// Far more than the window, and the command never reads it.
	in := bytes.NewReader(make([]byte, 4*StdinWindow))
	var out syncBuf
	start := time.Now()
	code, err := c.ExecStreamIO(context.Background(), []string{"sh", "-c", "echo bye"}, nil, "", "", StreamIO{Stdin: in, Stdout: &out})
	if err != nil || code != 0 || out.String() != "bye\n" {
		t.Fatalf("code=%d err=%v out=%q", code, err, out.String())
	}
	if time.Since(start) > 5*time.Second {
		t.Error("slow")
	}
}

func TestExecStreamCancelWorksWhileStdinIsBlocked(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	ctx, cancel := context.WithCancel(context.Background())
	// sleep never reads, so the agent's pipe fills and its stdin writer blocks.
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	start := time.Now()
	_, err := c.ExecStreamIO(ctx, []string{"sleep", "30"}, nil, "", "", StreamIO{Stdin: bytes.NewReader(make([]byte, 2<<20))})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 6*time.Second {
		t.Error("cancel did not stop the command")
	}
}

func TestExecStreamStdinOnAnOldAgentIsDroppedWithANote(t *testing.T) {
	var out, errb syncBuf
	code, err := oldAgent(t).ExecStreamIO(context.Background(), []string{"x"}, nil, "", "",
		StreamIO{Stdin: strings.NewReader("data"), Stdout: &out, Stderr: &errb})
	if err != nil || code != 4 || out.String() != "buffered out" {
		t.Fatalf("code=%d err=%v out=%q", code, err, out.String())
	}
	if !strings.Contains(errb.String(), "predates stdin support") {
		t.Errorf("stderr = %q", errb.String())
	}
	// No note, and no panic, when the sink is nil.
	if _, err := oldAgent(t).ExecStreamIO(context.Background(), []string{"x"}, nil, "", "", StreamIO{Stdin: strings.NewReader("d")}); err != nil {
		t.Error(err)
	}
}

func TestExecStreamTTYOnAnOldAgentFails(t *testing.T) {
	_, err := oldAgent(t).ExecStreamIO(context.Background(), []string{"x"}, nil, "", "", StreamIO{TTY: true})
	if err == nil || !strings.Contains(err.Error(), "does not support a terminal") {
		t.Errorf("err = %v", err)
	}
}

func TestExecStreamStdinPingFailure(t *testing.T) {
	c := Client{Dial: func(context.Context) (io.ReadWriteCloser, error) { return nil, errors.New("no pipe") }}
	if _, err := c.ExecStreamIO(context.Background(), []string{"x"}, nil, "", "", StreamIO{Stdin: strings.NewReader("")}); err == nil {
		t.Error("want the dial error")
	}
}

// The commands sleep before exiting: on macOS a pty can drop output still
// buffered when the child exits.
func TestExecStreamTTYRunsOnATerminal(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	var out syncBuf
	code, err := c.ExecStreamIO(context.Background(), []string{"sh", "-c", `test -t 0 && test -t 1 && test -t 2 && echo tty "$TERM"; stty size; echo err >&2; sleep 0.2; exit 7`}, nil, "", "",
		StreamIO{TTY: true, Size: Size{Rows: 30, Cols: 100}, Stdout: &out})
	if err != nil || code != 7 {
		t.Fatalf("code=%d err=%v out=%q", code, err, out.String())
	}
	// A terminal translates newlines to CR LF and merges stderr into stdout.
	if got := out.String(); got != "tty xterm\r\n30 100\r\nerr\r\n" {
		t.Errorf("out = %q", got)
	}
	// The request's env wins over the TERM default.
	out = syncBuf{}
	if _, err := c.ExecStreamIO(context.Background(), []string{"sh", "-c", "echo $TERM; sleep 0.2"}, map[string]string{"TERM": "vt100"}, "", "",
		StreamIO{TTY: true, Stdout: &out}); err != nil || out.String() != "vt100\r\n" {
		t.Errorf("err=%v out=%q", err, out.String())
	}
	// No size asked: 24 by 80.
	out = syncBuf{}
	if _, err := c.ExecStreamIO(context.Background(), []string{"sh", "-c", "stty size; sleep 0.2"}, nil, "", "", StreamIO{TTY: true, Stdout: &out}); err != nil || out.String() != "24 80\r\n" {
		t.Errorf("err=%v out=%q", err, out.String())
	}
}

func TestExecStreamTTYInputEchoResizeAndEOF(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	pr, pw := io.Pipe()
	resize := make(chan Size, 1)
	var out syncBuf
	done := make(chan error, 1)
	go func() {
		script := `read line; echo "got $line"; read go; stty size; cat >/dev/null; echo eof`
		_, err := c.ExecStreamIO(context.Background(), []string{"sh", "-c", script}, nil, "", "",
			StreamIO{Stdin: pr, TTY: true, Size: Size{Rows: 10, Cols: 20}, Stdout: &out, Resize: resize})
		done <- err
	}()
	_, _ = pw.Write([]byte("hi\n"))
	waitFor(t, func() bool { return strings.Contains(out.String(), "got hi") }, "the typed line")
	if !strings.HasPrefix(out.String(), "hi\r\n") { // the terminal echoes what is typed
		t.Errorf("no echo in %q", out.String())
	}
	resize <- Size{Rows: 40, Cols: 132}
	_, _ = pw.Write([]byte("go\n")) // the resize frame went first, on the same connection
	waitFor(t, func() bool { return strings.Contains(out.String(), "40 132") }, "the resized terminal")
	_ = pw.Close() // EOF reaches the terminal as Ctrl-D
	if err := <-done; err != nil || !strings.Contains(out.String(), "eof") {
		t.Errorf("err=%v out=%q", err, out.String())
	}
}

func TestExecStreamTTYCancelHangsUpAShell(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	ctx, cancel := context.WithCancel(context.Background())
	var out syncBuf
	go func() {
		waitFor(t, func() bool { return strings.Contains(out.String(), "ready") }, "the shell prompt")
		cancel()
	}()
	start := time.Now()
	// An interactive shell ignores SIGTERM; the hangup is what ends it.
	_, err := c.ExecStreamIO(ctx, []string{"sh", "-ic", "echo ready; sleep 30"}, nil, "", "",
		StreamIO{Stdin: strings.NewReader(""), TTY: true, Stdout: &out})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 8*time.Second {
		t.Error("cancel did not stop the command")
	}
}

func TestExecStreamTTYErrors(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	code, err := c.ExecStreamIO(context.Background(), []string{"/no/such/binary"}, nil, "", "", StreamIO{TTY: true})
	if err == nil || code != 127 {
		t.Errorf("missing binary: %d %v", code, err)
	}
}

func TestServeIgnoresStdinAndResizeForUnknownStreams(t *testing.T) {
	client, server := net.Pipe()
	go func() { _ = Serve(context.Background(), server) }()
	for _, line := range []string{
		`{"id":9,"op":"stdin","data":"eA=="}`,
		`{"id":9,"op":"resize","rows":3,"cols":4}`,
		`{"id":1,"op":"ping"}`,
	} {
		_, _ = client.Write([]byte(line + "\n"))
	}
	buf := make([]byte, 256)
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := client.Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), `"id":1`) {
		t.Fatalf("read %q: %v", buf[:n], err)
	}
	_ = client.Close()
}

func TestStdinPumpDropsAfterTheWriterBreaks(t *testing.T) {
	p := newStdinPump()
	acked, finished := 0, false
	done := make(chan struct{})
	go func() {
		p.run(brokenWriter{}, func() { finished = true }, func(n int) { acked += n })
		close(done)
	}()
	p.push([]byte("abc"), false)
	p.push([]byte("de"), true)
	<-done
	if acked != 5 || !finished {
		t.Errorf("acked=%d finished=%v", acked, finished)
	}
	// A closed pump takes nothing and run returns.
	q := newStdinPump()
	q.close()
	q.push([]byte("x"), true)
	q.run(io.Discard, func() { t.Error("finish after close") }, func(int) {})
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Errorf("timed out waiting for %s", what)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
