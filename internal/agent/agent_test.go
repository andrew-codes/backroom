package agent

import (
	"context"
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

// serveOn starts a guest agent behind a unix socket, the way QEMU exposes the
// guest's serial port, and returns a client for it.
func serveOn(t *testing.T) Client {
	t.Helper()
	c, _ := serveSessions(t)
	return c
}

// serveSessions is serveOn plus wait, which stops accepting connections and
// returns once every Serve session it started has ended. A session reads until
// its client hangs up, so close the client's connections first. Cleanup closes
// what is left and waits too, because a session that outlives its test writes
// to the next test's trace.
func serveSessions(t *testing.T) (c Client, wait func()) {
	t.Helper()
	dir, err := os.MkdirTemp("", "bragent")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "a.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			running.Go(func() {
				defer func() { _ = conn.Close() }()
				// Cancelling ctx stops Serve's commands but not its read.
				defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
				_ = Serve(ctx, conn)
			})
		}
	})
	wait = func() {
		_ = ln.Close()
		running.Wait()
	}
	t.Cleanup(func() {
		cancel()
		wait()
	})
	return Client{Socket: sock}, wait
}

func TestPingAndWaitReady(t *testing.T) {
	t.Parallel()
	c := serveOn(t)
	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := c.WaitReady(context.Background(), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	dead := Client{Socket: filepath.Join(t.TempDir(), "none.sock")}
	if err := dead.WaitReady(context.Background(), 600*time.Millisecond); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Errorf("err = %v", err)
	}
}

func TestExec(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	c := serveOn(t)
	ctx := context.Background()

	r, err := c.Exec(ctx, []string{"sh", "-c", `echo "out $GREETING"; echo err >&2; pwd`}, map[string]string{"GREETING": "hi"}, "/", "")
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Stdout) != "out hi\n/\n" || string(r.Stderr) != "err\n" || r.ExitCode != 0 {
		t.Errorf("resp = %+v", r)
	}

	r, err = c.Exec(ctx, []string{"sh", "-c", "exit 7"}, nil, "", "")
	if err != nil || r.ExitCode != 7 {
		t.Errorf("exit code: %+v, %v", r, err)
	}

	if _, err = c.Exec(ctx, []string{"/no/such/binary"}, nil, "", ""); err == nil || !strings.Contains(err.Error(), "guest exec") {
		t.Errorf("missing binary err = %v", err)
	}
	if _, err = c.Exec(ctx, nil, nil, "", ""); err == nil {
		t.Error("empty command must fail")
	}
}

func TestExecLargeOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	t.Parallel()
	c := serveOn(t)
	r, err := c.Exec(context.Background(), []string{"sh", "-c", "head -c 3000000 /dev/zero | tr '\\0' x"}, nil, "", "")
	if err != nil || len(r.Stdout) != 3000000 {
		t.Fatalf("len=%d err=%v", len(r.Stdout), err)
	}
}

func TestExecCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	t.Parallel()
	c := serveOn(t)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.Exec(ctx, []string{"sleep", "10"}, nil, "", ""); err == nil {
		t.Fatal("want an error")
	}
	if time.Since(start) > 5*time.Second {
		t.Error("cancel did not unblock Exec")
	}
}

func TestServeIgnoresNoiseAndUnknownOps(t *testing.T) {
	client, server := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), server) }()

	_, _ = client.Write([]byte("garbage\n{\"id\":1}\n{\"id\":2,\"op\":\"nope\"}\n"))
	buf := make([]byte, 512)
	n, err := client.Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), `"error":"unknown op \"nope\""`) {
		t.Fatalf("read %q, %v", buf[:n], err)
	}
	_ = client.Close()
	if err := <-done; err != nil {
		t.Errorf("Serve returned %v on EOF", err)
	}
}

func TestClientErrorsWhenGuestHangsUp(t *testing.T) {
	dir, err := os.MkdirTemp("", "bragent")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "a.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close() // never answers
		}
	}()
	if err := (Client{Socket: sock}).Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "guest agent") {
		t.Errorf("err = %v", err)
	}
}

func TestExecEnvAndEmptyOp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	// handle rejects a request with an unknown op without running anything.
	if r := handle(context.Background(), Request{ID: 9, Op: "reboot"}); r.Error == "" || r.ID != 9 {
		t.Errorf("resp = %+v", r)
	}
	r := runExec(context.Background(), Request{ID: 1, Command: []string{"sh", "-c", "kill -9 $$"}})
	if r.ExitCode != 255 {
		t.Errorf("a signalled command must report 255, got %+v", r)
	}
}

func TestClientCustomDial(t *testing.T) {
	// Dial replaces the unix socket, as the Hyper-V driver does with a named pipe.
	c := Client{Dial: func(context.Context) (io.ReadWriteCloser, error) {
		host, guest := net.Pipe()
		go func() {
			_ = Serve(context.Background(), guest)
			_ = guest.Close()
		}()
		return host, nil
	}}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	failing := Client{Dial: func(context.Context) (io.ReadWriteCloser, error) { return nil, errors.New("no pipe") }}
	if err := failing.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "no pipe") {
		t.Errorf("err = %v", err)
	}
}

func TestWaitReadyPollInterval(t *testing.T) {
	if got := (Client{}).poll(); got != 250*time.Millisecond {
		t.Errorf("default poll = %s", got)
	}
	if got := (Client{Poll: 5 * time.Millisecond}).poll(); got != 5*time.Millisecond {
		t.Errorf("poll = %s", got)
	}
	// WaitReady keeps retrying while the dial fails. The timeout is far above
	// the poll, so the outcome never depends on timer resolution: the third
	// failed try cancels the context and ends the wait.
	var tries int
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := Client{Poll: time.Millisecond, Dial: func(context.Context) (io.ReadWriteCloser, error) {
		tries++
		if tries == 3 {
			cancel()
		}
		return nil, errors.New("not yet")
	}}
	start := time.Now()
	err := c.WaitReady(ctx, time.Minute)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Errorf("err = %v", err)
	}
	if tries < 3 {
		t.Errorf("only %d tries, want at least 3", tries)
	}
	if elapsed >= 450*time.Millisecond {
		t.Errorf("3 tries took %s, Client.Poll is not honoured (default poll needs at least 500ms)", elapsed)
	}
}
