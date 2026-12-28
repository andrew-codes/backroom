package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// tunnelCloseGrace is how long Close waits for its cancel to go out. The line
// can be waiting for room in the guest (see agentmux.Broker.Unread).
const tunnelCloseGrace = time.Second

// Tunnel is a connection to a service on the guest's loopback, carried over the
// agent channel (OpTunnel). It is a byte stream for tcp and a datagram socket
// for udp: one Write is one datagram, one Read returns one datagram (the rest of
// a datagram larger than the buffer is dropped). Read and Write may be used from
// different goroutines; Close ends the tunnel.
//
// A Write that returned has only sent its bytes. CloseWrite says whether the
// service took them all; a tunnel that lost some ends with an error.
type Tunnel struct {
	ch     *channel
	client Client
	id     uint64
	udp    bool
	window *credit

	smu  sync.Mutex   // keeps the stream's frames in order
	sent atomic.Int64 // bytes of the stream written to the channel
	eof  atomic.Bool  // the end marker has been written

	rmu    sync.Mutex
	rcond  *sync.Cond
	queue  [][]byte
	done   bool
	doneEr error

	stopWatch func()
	closeOnce sync.Once
}

// Tunnel opens a connection to 127.0.0.1:port inside the guest. proto is "tcp"
// (the default) or "udp". It dials its own channel connection, so on a driver
// whose channel carries one connection at a time it must go through a broker.
// It fails with the guest's error when the agent predates tunnels or nothing
// listens on the port.
func (c Client) Tunnel(ctx context.Context, port int, proto string) (*Tunnel, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect to guest agent: %w", err)
	}
	id, err := newID()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	heard := &lastRead{r: conn, start: time.Now()}
	t := &Tunnel{
		ch:     &channel{pingEvery: c.PingEvery, conn: conn, br: bufio.NewReaderSize(heard, 64<<10), heard: heard},
		client: c,
		id:     id,
		udp:    proto == "udp",
		window: newCredit(c.tunnelWindow(proto)),
	}
	t.rcond = sync.NewCond(&t.rmu)

	if err := t.ch.write(Request{ID: t.id, Op: OpTunnel, Port: port, Proto: proto}); err != nil {
		_ = conn.Close()
		return nil, ctxOr(ctx, err)
	}
	t.stopWatch = t.ch.watchFor(ctx, t.id, t.awaited, c.Paused)

	opened := make(chan error, 1)
	go t.readLoop(opened)
	select {
	case err := <-opened:
		if err != nil {
			_ = t.Close()
			return nil, err
		}
	case <-ctx.Done():
		_ = t.Close()
		return nil, ctx.Err()
	}
	return t, nil
}

// tunnelWindow is how much of a tunnel's data may be sent and not yet
// acknowledged. For a guest on a COM port that is one frame for tcp, like the
// one chunk of stdinWindow; a small write then waits and goes out together with
// what follows it. Datagrams cannot be joined, so for udp as many go out as add
// up to one chunk.
func (c Client) tunnelWindow(proto string) int {
	switch {
	case c.Chunk <= 0:
		return StdinWindow
	case proto == "udp":
		return c.stdinSize()
	default:
		return 1
	}
}

// awaited says how much of the stream the agent should have, and whether it owes
// the host an answer about it (see channel.watchFor). An idle tunnel owes none.
func (t *Tunnel) awaited() (int64, bool) {
	return t.sent.Load(), t.eof.Load() || t.window.outstanding()
}

// readLoop reads the guest's frames until the tunnel ends. The first frame
// answers the open request and is reported on opened.
func (t *Tunnel) readLoop(opened chan<- error) {
	isOpen := false
	report := func(err error) {
		if !isOpen {
			isOpen = true
			opened <- err
		}
	}
	end := func(err error) {
		report(err)
		t.finish(err)
	}
	for {
		resp, err := t.ch.read()
		if err != nil {
			if t.ch.silent.Load() {
				end(t.ch.silenceError())
				return
			}
			end(errors.New("guest agent connection closed"))
			return
		}
		if resp.Unknown == t.id {
			end(fmt.Errorf("%w: the guest or its agent restarted, or bytes sent through the tunnel were lost on the way", ErrAnswerLost))
			return
		}
		if resp.ID != t.id {
			continue // the answer to a ping or to an abandoned request
		}
		switch {
		case resp.Error != "":
			end(tunnelError(resp.Error))
			return
		case resp.Done:
			if t.window.outstanding() && !t.udp {
				end(errNotDelivered)
				return
			}
			end(nil)
			return
		case resp.Stream == StreamTunnel:
			report(nil)
			if len(resp.Data) > 0 {
				t.rmu.Lock()
				t.queue = append(t.queue, resp.Data)
				t.rmu.Unlock()
				t.rcond.Broadcast()
			}
		case resp.Ack > 0:
			t.window.release(resp.Ack)
		}
	}
}

// tunnelError words the guest's error; an agent that predates tunnels says so.
func tunnelError(msg string) error {
	if isUnknownOp(msg) {
		return errors.New("the guest agent does not support port forwarding; rebuild the image with a newer backroom")
	}
	return fmt.Errorf("guest tunnel: %s", msg)
}

// finish ends the tunnel: readers drain what is queued, then see err (io.EOF
// for a clean end), and writers fail. The first end is the one that counts.
func (t *Tunnel) finish(err error) {
	t.stopWatch()
	t.rmu.Lock()
	if !t.done {
		t.done = true
		if err == nil {
			err = io.EOF
		}
		t.doneEr = err
	}
	t.rmu.Unlock()
	t.rcond.Broadcast()
	t.window.close()
}

// writeError is why the tunnel takes no more data.
func (t *Tunnel) writeError() error {
	t.rmu.Lock()
	defer t.rmu.Unlock()
	if t.doneEr == nil || errors.Is(t.doneEr, io.EOF) {
		return io.ErrClosedPipe
	}
	return t.doneEr
}

// Read implements io.Reader.
func (t *Tunnel) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	t.rmu.Lock()
	for len(t.queue) == 0 && !t.done {
		t.rcond.Wait()
	}
	if len(t.queue) == 0 {
		err := t.doneEr
		t.rmu.Unlock()
		return 0, err
	}
	head := t.queue[0]
	n := copy(p, head)
	consumed := n
	if t.udp || n == len(head) {
		consumed = len(head) // a datagram is read whole or dropped
		t.queue = t.queue[1:]
	} else {
		t.queue[0] = head[n:]
	}
	t.rmu.Unlock()
	_ = t.ch.write(Request{ID: t.id, Op: OpTunnelAck, Length: consumed}) // a failed ack means the tunnel is ending
	return n, nil
}

// Write implements io.Writer. It blocks while the guest has not consumed what
// was already sent (see tunnelWindow). A datagram that does not fit one frame is
// refused.
func (t *Tunnel) Write(p []byte) (int, error) {
	t.smu.Lock()
	defer t.smu.Unlock()
	size := t.client.stdinSize()
	if t.udp && len(p) > 0 {
		if err := t.checkDatagram(p); err != nil {
			return 0, err
		}
		size = len(p)
	}
	written := 0
	for len(p) > 0 {
		chunk := p[:min(size, len(p))]
		if !t.window.acquire(len(chunk)) {
			return written, t.writeError()
		}
		end := t.sent.Load() + int64(len(chunk))
		if err := t.ch.write(Request{ID: t.id, Op: OpTunnelData, Data: chunk, Offset: end}); err != nil {
			return written, err
		}
		// Only now: a ping that names the new end must follow the data.
		t.sent.Store(end)
		written += len(chunk)
		p = p[len(chunk):]
	}
	return written, nil
}

func (t *Tunnel) checkDatagram(p []byte) error {
	if len(p) > stdinChunk {
		return fmt.Errorf("guest tunnel: datagram of %d bytes is over the %d-byte limit", len(p), stdinChunk)
	}
	return t.client.checkLine(Request{Op: OpTunnelData, Data: p, Offset: t.sent.Load()})
}

// CloseWrite tells the guest service there is no more to read (TCP half-close),
// once the service has taken everything that was sent: an end marker that
// overtook a loss would make a cut stream look complete. It fails when the
// tunnel ended before that.
func (t *Tunnel) CloseWrite() error {
	if t.udp {
		return nil
	}
	t.smu.Lock()
	defer t.smu.Unlock()
	if !t.window.drain() {
		return t.writeError()
	}
	if err := t.ch.write(Request{ID: t.id, Op: OpTunnelData, EOF: true, Offset: t.sent.Load()}); err != nil {
		return err
	}
	t.eof.Store(true)
	return nil
}

// Close ends the tunnel and its channel connection. It is safe to call twice.
func (t *Tunnel) Close() error {
	var err error
	t.closeOnce.Do(func() {
		closeConn := sync.OnceValue(t.ch.conn.Close)
		late := time.AfterFunc(tunnelCloseGrace, func() { _ = closeConn() })
		_ = t.ch.write(Request{ID: t.id, Op: OpCancel})
		late.Stop()
		err = closeConn()
		t.finish(io.ErrClosedPipe)
	})
	return err
}
