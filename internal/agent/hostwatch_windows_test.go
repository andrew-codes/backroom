//go:build windows

package agent

import (
	"errors"
	"sync"
	"testing"
	"time"
)

// modemFeed stands in for GetCommModemStatus: each read takes the next value
// the test sends, and fails once the feed is closed.
type modemFeed chan uint32

func (f modemFeed) read(m *uint32) error {
	v, ok := <-f
	if !ok {
		return errors.New("feed closed")
	}
	*m = v
	return nil
}

const hyperVHostThere = modemCts | modemDsr | modemRlsd // 0xb0, what Hyper-V shows while its pipe has a client

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func waitClosed(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: HostLeft's channel was not closed", what)
	}
}

func TestWatchHostClosesHostLeftEachTimeTheHostGoes(t *testing.T) {
	p := &port{name: "COM-test", comm: true, done: make(chan struct{}), left: make(chan struct{})}
	feed := make(modemFeed)
	ended := make(chan struct{})
	go func() { p.watchHost(time.Millisecond, feed.read); close(ended) }()

	first := p.HostLeft()
	// A send returns once the watcher asks for the lines again, so the value
	// before it has been acted on.
	feed <- 0 // no host yet: nothing has gone
	feed <- hyperVHostThere
	feed <- hyperVHostThere
	if isClosed(first) {
		t.Fatal("HostLeft closed while the host was there")
	}
	feed <- 0
	waitClosed(t, first, "the host left")

	second := p.HostLeft()
	if second == first || isClosed(second) {
		t.Fatal("HostLeft did not hand out a new open channel after the host left")
	}
	feed <- 0
	feed <- hyperVHostThere
	if isClosed(second) {
		t.Fatal("HostLeft closed while no host had come and gone")
	}
	feed <- 0
	waitClosed(t, second, "the next host left")

	close(feed)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("watchHost kept going after the modem lines could not be read")
	}
}

func TestHostLeftIsNilOffACommPort(t *testing.T) {
	p := &port{name: "pipe", done: make(chan struct{}), left: make(chan struct{})}
	if p.HostLeft() != nil {
		t.Error("a pipe or virtio-serial port reported a host that can leave")
	}
}

// TestPortWriteStopsOnceTheHostHasGone is a long answer whose host leaves in
// the middle of it: the rest is not written.
func TestPortWriteStopsOnceTheHostHasGone(t *testing.T) {
	name := `\\.\pipe\backroom-agent-test-` + t.Name()
	g := guestEnd(t, name)
	g.comm, g.left = true, make(chan struct{})
	host, err := OpenSerial(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = host.Close() }()
	feed := make(modemFeed)
	// The watcher holds the port in use while it waits on the feed, and Close
	// waits for that, so the feed must end before the port is closed.
	endFeed := sync.OnceFunc(func() { close(feed) })
	defer endFeed()
	go g.watchHost(time.Millisecond, feed.read)
	feed <- hyperVHostThere

	const size = 64 << 10
	type result struct {
		n   int
		err error
	}
	wrote := make(chan result, 1)
	go func() {
		n, err := g.Write(make([]byte, size))
		wrote <- result{n, err}
	}()
	time.Sleep(200 * time.Millisecond) // the pipe's buffer is full and a write pends
	feed <- 0
	feed <- 0 // the departure has been acted on

	// Reading lets the pending write finish; the next one must not start.
	received := make(chan int, 1)
	go func() {
		got, buf := 0, make([]byte, 4096)
		for {
			n, err := host.Read(buf)
			got += n
			if err != nil {
				received <- got
				return
			}
		}
	}()
	var r result
	select {
	case r = <-wrote:
	case <-time.After(10 * time.Second):
		t.Fatal("Write went on after the host left")
	}
	if !errors.Is(r.err, errHostLeft) || r.n >= size {
		t.Fatalf("Write returned %d of %d bytes, %v; want fewer and errHostLeft", r.n, size, r.err)
	}
	endFeed()
	_ = g.Close()
	if got := <-received; got >= size {
		t.Fatalf("the host received all %d bytes after it left", got)
	}
}
