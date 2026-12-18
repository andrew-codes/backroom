package hyperv

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
)

// The quiet period in these tests is long against the guest's gaps, so a slow
// test machine does not make the line look quiet early.
const (
	testQuiet = 400 * time.Millisecond
	testLimit = 5 * time.Second
)

// guestSends writes n pieces to the guest end, gap apart, and reports how many
// it wrote before one failed.
func guestSends(guest net.Conn, n int, gap time.Duration) <-chan int {
	done := make(chan int, 1)
	go func() {
		for i := 0; i < n; i++ {
			if _, err := guest.Write([]byte("8 bytes!")); err != nil {
				done <- i
				return
			}
			time.Sleep(gap)
		}
		done <- n
	}()
	return done
}

func TestQuietCloseWaitsUntilTheGuestStopsSending(t *testing.T) {
	host, guest := net.Pipe()
	defer func() { _ = guest.Close() }()
	c := newQuietConn(host, testQuiet, testLimit)

	sent := guestSends(guest, 40, 10*time.Millisecond)
	time.Sleep(50 * time.Millisecond) // the guest is mid-answer
	start := time.Now()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if got := <-sent; got != 40 {
		t.Fatalf("the host let go of the pipe after %d of the guest's 40 writes", got)
	}
	if took := time.Since(start); took < testQuiet {
		t.Errorf("Close returned after %s, before the line had been quiet for %s", took, testQuiet)
	}
	if _, err := guest.Write([]byte("x")); err == nil {
		t.Error("the pipe is still open after Close returned")
	}
}

func TestQuietCloseDrainsBytesNobodyRead(t *testing.T) {
	host, guest := net.Pipe()
	defer func() { _ = guest.Close() }()
	c := newQuietConn(host, testQuiet, testLimit)

	// The host stops reading; the guest's first piece waits in the pump.
	sent := guestSends(guest, 20, 10*time.Millisecond)
	time.Sleep(2 * testQuiet)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if got := <-sent; got != 20 {
		t.Fatalf("the host let go of the pipe after %d of the guest's 20 writes", got)
	}
}

func TestQuietCloseOnAQuietLineTakesTheQuietPeriodOnly(t *testing.T) {
	host, guest := net.Pipe()
	defer func() { _ = guest.Close() }()
	c := newQuietConn(host, testQuiet, testLimit)

	start := time.Now()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took >= testLimit {
		t.Errorf("Close took %s on a quiet line", took)
	}
}

func TestQuietCloseGivesUpOnAGuestThatNeverStops(t *testing.T) {
	host, guest := net.Pipe()
	defer func() { _ = guest.Close() }()
	limit := time.Second
	c := newQuietConn(host, testQuiet, limit)

	sent := guestSends(guest, 1<<30, 5*time.Millisecond)
	start := time.Now()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	if took < limit || took > limit+2*time.Second {
		t.Errorf("Close took %s, want about the %s limit", took, limit)
	}
	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("the guest could still write after Close returned")
	}
}

func TestQuietCloseEndsAPendingReadAtOnce(t *testing.T) {
	host, guest := net.Pipe()
	defer func() { _ = guest.Close() }()
	c := newQuietConn(host, testQuiet, testLimit)

	read := make(chan error, 1)
	go func() {
		_, err := c.Read(make([]byte, 16))
		read <- err
	}()
	time.Sleep(50 * time.Millisecond)
	closed := make(chan struct{})
	go func() { _ = c.Close(); close(closed) }()
	select {
	case err := <-read:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("Read returned %v, want io.ErrClosedPipe", err)
		}
	case <-time.After(testQuiet / 2):
		t.Fatal("a pending Read did not end when Close began")
	}
	if _, err := c.Write([]byte("late")); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("Write after Close began returned %v, want io.ErrClosedPipe", err)
	}
	<-closed
}

func TestQuietConnCarriesBothWays(t *testing.T) {
	host, guest := net.Pipe()
	defer func() { _ = guest.Close() }()
	c := newQuietConn(host, testQuiet, testLimit)
	defer func() { _ = c.Close() }()

	go func() {
		br := bufio.NewReader(guest)
		line, _ := br.ReadBytes('\n')
		_, _ = guest.Write(append([]byte("echo "), line...))
	}()
	if _, err := c.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	got, err := bufio.NewReader(c).ReadString('\n')
	if err != nil || got != "echo hello\n" {
		t.Fatalf("read %q, %v", got, err)
	}
}

// TestPingDoesNotLeaveWhileASecondAnswerIsOnItsWay is how a COM1 pipe wedged
// in use: the client pings again while an agent that has just started is slow
// to answer, the agent answers every ping, and the client left as soon as the
// first answer arrived, while the guest was still writing the second.
func TestPingDoesNotLeaveWhileASecondAnswerIsOnItsWay(t *testing.T) {
	host, guest := net.Pipe()
	defer func() { _ = guest.Close() }()
	cut := make(chan bool, 1) // whether a guest write found the pipe gone
	go func() {
		br := bufio.NewReader(guest)
		var ping agent.Request
		for ping.Op != agent.OpPing {
			line, err := br.ReadBytes('\n')
			if err != nil {
				cut <- true
				return
			}
			_ = json.Unmarshal(line, &ping)
		}
		answer := func(id uint64) []byte {
			b, _ := json.Marshal(agent.Response{ID: id})
			return append(b, '\n')
		}
		if _, err := guest.Write(answer(ping.ID)); err != nil {
			cut <- true
			return
		}
		// The answer to an earlier ping follows, 8 bytes at a time as the agent
		// writes COM1.
		second := answer(ping.ID + 1)
		for len(second) > 0 {
			n := min(8, len(second))
			if _, err := guest.Write(second[:n]); err != nil {
				cut <- true
				return
			}
			second = second[n:]
			time.Sleep(10 * time.Millisecond)
		}
		cut <- false
	}()

	c := agent.Client{Dial: func(context.Context) (io.ReadWriteCloser, error) {
		return newQuietConn(host, testQuiet, testLimit), nil
	}}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case wasCut := <-cut:
		if wasCut {
			t.Fatal("the client let go of the pipe while the guest was still writing")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the guest never finished writing")
	}
}
