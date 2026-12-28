package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// leavingConn is a channel that outlives its host, as a COM port does: leave
// is the host's client going away, and the line stays open for the next.
type leavingConn struct {
	net.Conn
	mu   sync.Mutex
	left chan struct{}
}

func (c *leavingConn) HostLeft() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.left
}

func (c *leavingConn) leave() {
	c.mu.Lock()
	defer c.mu.Unlock()
	close(c.left)
	c.left = make(chan struct{})
}

// serveLeaving runs Serve on a leavingConn and returns it with the host's end.
func serveLeaving(t *testing.T) (*leavingConn, net.Conn) {
	t.Helper()
	host, guest := net.Pipe()
	lc := &leavingConn{Conn: guest, left: make(chan struct{})}
	done := make(chan struct{})
	go func() { _ = Serve(context.Background(), lc); close(done) }()
	t.Cleanup(func() {
		_ = host.Close()
		<-done
	})
	return lc, host
}

// answers reads the host's end and sends each answer it gets.
func answers(host net.Conn) <-chan Response {
	out := make(chan Response, 64)
	go func() {
		defer close(out)
		br := bufio.NewReader(host)
		for {
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			var r Response
			if json.Unmarshal(line, &r) == nil {
				out <- r
			}
		}
	}()
	return out
}

func send(t *testing.T, host net.Conn, req Request) {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Write(append(data, '\n')); err != nil {
		t.Fatal(err)
	}
}

// laterCommand prints a line after about a second, then creates the file ran
// in its directory.
func laterCommand() []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd", "/c", "ping -n 2 127.0.0.1 >nul & echo late & echo x> ran"}
	}
	return []string{"sh", "-c", "sleep 1; echo late; touch ran"}
}

// TestServeDropsTheAnswerOfAHostThatLeft is a command whose host leaves before
// it ends: its answer would only reach the next host, over a COM port that
// takes a second for every kilobyte. The next host's ping is answered.
func TestServeDropsTheAnswerOfAHostThatLeft(t *testing.T) {
	t.Parallel()
	lc, host := serveLeaving(t)
	got := answers(host)
	dir := filepath.Clean(t.TempDir())
	file := filepath.Join(dir, "ran")

	send(t, host, Request{ID: 7, Op: OpExec, Command: laterCommand(), Dir: dir})
	// The agent reads this newline once it has taken the exec from this host.
	if _, err := host.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	lc.leave()
	send(t, host, Request{ID: 8, Op: OpPing})
	select {
	case r := <-got:
		if r.ID != 8 {
			t.Fatalf("got the answer to id %d first, want the ping's", r.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the next host's ping was not answered")
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(file); err == nil {
			break // the command ran to its end; its answer was due
		}
		if time.Now().After(deadline) {
			t.Fatal("the command never ended")
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case r := <-got:
		t.Fatalf("got an answer for id %d after its host left", r.ID)
	case <-time.After(500 * time.Millisecond):
	}
}

// TestServeStopsTheStreamOfAHostThatLeft is `backroom exec` killed while its
// command runs: the guest stops the command and writes none of what is left.
func TestServeStopsTheStreamOfAHostThatLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lc, host := serveLeaving(t)
		got := answers(host)
		dir := filepath.Clean(t.TempDir())
		file := filepath.Join(dir, "ran")

		command := laterCommand()
		if runtime.GOOS == "windows" {
			command[2] = "echo started & " + command[2]
		} else {
			command[2] = "echo started; " + command[2]
		}
		send(t, host, Request{ID: 9, Op: OpExecStream, Command: command, Dir: dir})
		select {
		case r := <-got:
			if r.ID != 9 || r.Stream != StreamStdout {
				t.Fatalf("first answer %+v, want the stream's output", r)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the stream never started")
		}
		lc.leave()
		// A synctest bubble's clock stands still while the agent waits for a process,
		// so this ends once the command has: stopped, or by itself after its second.
		time.Sleep(time.Minute)
		if _, err := os.Stat(file); err == nil {
			t.Error("the command ran to its end after its host left")
		}
		send(t, host, Request{ID: 10, Op: OpPing})
		select {
		case r := <-got:
			if r.ID != 10 {
				t.Fatalf("got %+v after the host left, want only the next host's ping answer", r)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the next host's ping was not answered")
		}
	})
}

// TestServeAnswersEveryRequestOnAChannelThatCannotTell is the channel of every
// driver but a COM port's: nothing changes there.
func TestServeAnswersEveryRequestOnAChannelThatCannotTell(t *testing.T) {
	host, guest := net.Pipe()
	go func() { _ = Serve(context.Background(), guest) }()
	defer func() { _ = host.Close() }()
	got := answers(host)
	send(t, host, Request{ID: 11, Op: OpPing})
	select {
	case r := <-got:
		if r.ID != 11 {
			t.Fatalf("got %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the ping was not answered")
	}
}
