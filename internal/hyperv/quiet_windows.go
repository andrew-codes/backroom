package hyperv

import (
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
)

// A COM pipe's host end is let go only once the guest has stopped sending
// (decision 0058). On Hyper-V, a client that leaves the pipe while the guest
// is writing to COM1 can wedge the VM's guest to host direction for as long as
// the VM runs: the guest's next write never completes, and nothing short of a
// VM restart brings it back. Leaving while bytes are on their way, or in the
// same millisecond as the last one, has wedged it; leaving a few milliseconds
// after the last one never has. Before it closes the pipe, Close keeps reading,
// and throws away, whatever the guest still sends, until the line has been
// quiet for pipeQuiet, or for at most pipeQuietLimit.
//
// They are variables so tests can shorten them.
var (
	// pipeQuiet is several times the longest gap seen between the pieces of
	// one answer: the agent writes 8 bytes at a time, about 10 ms apart.
	pipeQuiet = 200 * time.Millisecond
	// pipeQuietLimit bounds Close against a guest that never stops, such as an
	// agent built before 0058 still writing a stopped client's output, which
	// takes a minute for every 64 KB.
	pipeQuietLimit = 30 * time.Second
)

// quietConn is a pipe connection whose Close waits for the guest to stop
// sending. A pump reads the pipe all the time, so Close can tell bytes are
// still coming while nobody else reads.
type quietConn struct {
	rw           io.ReadWriteCloser
	quiet, limit time.Duration

	start time.Time
	// busy is when the pump last read bytes or handed them over, in
	// nanoseconds after start, and handing is set while a chunk waits for a
	// reader: the pipe behind it may hold more, so the line is not quiet.
	busy    atomic.Int64
	handing atomic.Bool

	data    chan []byte // what the pump read; closed when the pipe fails
	pumpErr error       // why the pump stopped; set before data is closed
	pumped  chan struct{}
	rest    []byte // the unread part of the chunk Read took last

	closing   chan struct{}
	closeOnce sync.Once
	closeErr  error
}

func newQuietConn(rw io.ReadWriteCloser, quiet, limit time.Duration) *quietConn {
	c := &quietConn{
		rw: rw, quiet: quiet, limit: limit, start: time.Now(),
		data: make(chan []byte), pumped: make(chan struct{}), closing: make(chan struct{}),
	}
	go c.pump()
	return c
}

func (c *quietConn) markBusy() { c.busy.Store(int64(time.Since(c.start))) }

// quietFor is how long the pump has read nothing.
func (c *quietConn) quietFor() time.Duration {
	if c.handing.Load() {
		return 0
	}
	return time.Since(c.start) - time.Duration(c.busy.Load())
}

func (c *quietConn) pump() {
	defer close(c.pumped)
	for {
		buf := make([]byte, 4096)
		n, err := c.rw.Read(buf)
		if n > 0 {
			c.handing.Store(true)
			select {
			case c.data <- buf[:n]:
			case <-c.closing: // nobody reads any more; the bytes are dropped
			}
			c.markBusy() // before handing is cleared, so quietFor never sees an old time
			c.handing.Store(false)
		}
		if err != nil {
			c.pumpErr = err
			close(c.data)
			return
		}
	}
}

// Read returns what the guest sent. It is not safe for concurrent use, as a
// bufio.Reader over it is not.
func (c *quietConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(c.rest) == 0 {
		select {
		case <-c.closing:
			return 0, io.ErrClosedPipe
		case b, ok := <-c.data:
			if !ok {
				return 0, c.pumpErr
			}
			c.rest = b
		}
	}
	n := copy(p, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

// Write sends to the guest until Close begins.
func (c *quietConn) Write(p []byte) (int, error) {
	select {
	case <-c.closing:
		return 0, io.ErrClosedPipe
	default:
	}
	return c.rw.Write(p)
}

// Close ends Read and Write at once, then waits until the guest has sent
// nothing for quiet (or limit passes) before it closes the pipe. Every call
// returns once the pipe is closed.
func (c *quietConn) Close() error {
	c.closeOnce.Do(func() {
		close(c.closing)
		begun := time.Now()
		limit := time.NewTimer(c.limit)
		defer limit.Stop()
		why := "the line was quiet"
	wait:
		for q := c.quietFor(); q < c.quiet; q = c.quietFor() {
			select {
			case <-c.pumped:
				why = "the pipe had already ended"
				break wait
			case <-limit.C:
				why = "the guest was still sending at the limit"
				break wait
			case <-time.After(c.quiet - q):
			}
		}
		agent.Debugf("pipe: closing %s after close began: %s", time.Since(begun).Round(time.Millisecond), why)
		c.closeErr = c.rw.Close()
		<-c.pumped
	})
	return c.closeErr
}
