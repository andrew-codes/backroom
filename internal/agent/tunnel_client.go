package agent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// Tunnel is a connection to a service on the guest's loopback, carried over the
// agent channel (OpTunnel). It is a byte stream for tcp and a datagram socket
// for udp: one Write is one datagram, one Read returns one datagram (the rest of
// a datagram larger than the buffer is dropped). Read and Write may be used from
// different goroutines; Close ends the tunnel.
type Tunnel struct {
	conn   io.ReadWriteCloser
	id     uint64
	udp    bool
	window *credit

	wmu sync.Mutex

	rmu    sync.Mutex
	rcond  *sync.Cond
	queue  [][]byte
	done   bool
	doneEr error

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
	var idb [8]byte
	if _, err := rand.Read(idb[:]); err != nil {
		_ = conn.Close()
		return nil, err
	}
	t := &Tunnel{conn: conn, id: binary.BigEndian.Uint64(idb[:]), udp: proto == "udp", window: newCredit(StdinWindow)}
	t.rcond = sync.NewCond(&t.rmu)

	data, err := json.Marshal(Request{ID: t.id, Op: OpTunnel, Port: port, Proto: proto})
	if err == nil {
		// The leading newline ends any partial line left in the guest's buffer.
		_, err = conn.Write(append(append([]byte{'\n'}, data...), '\n'))
	}
	if err != nil {
		_ = conn.Close()
		return nil, ctxOr(ctx, err)
	}

	br := bufio.NewReaderSize(conn, 64<<10)
	opened := make(chan error, 1)
	go t.readLoop(br, opened)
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

// readLoop reads the guest's frames until the tunnel ends. The first frame
// answers the open request and is reported on opened.
func (t *Tunnel) readLoop(br *bufio.Reader, opened chan<- error) {
	isOpen := false
	report := func(err error) {
		if !isOpen {
			isOpen = true
			opened <- err
		}
	}
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			report(errors.New("guest agent connection closed"))
			t.finish(errors.New("guest agent connection closed"))
			return
		}
		var resp Response
		if json.Unmarshal(DropStale(line), &resp) != nil || resp.ID != t.id {
			continue // noise or the answer to an abandoned request
		}
		switch {
		case resp.Done:
			if resp.Error != "" {
				err := tunnelError(resp.Error)
				report(err)
				t.finish(err)
				return
			}
			report(nil)
			t.finish(nil)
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
		case resp.Error != "":
			err := tunnelError(resp.Error)
			report(err)
			t.finish(err)
			return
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

// finish ends the tunnel's input: readers drain what is queued, then see err
// (io.EOF for a clean end).
func (t *Tunnel) finish(err error) {
	t.rmu.Lock()
	t.done = true
	if err == nil {
		err = io.EOF
	}
	t.doneEr = err
	t.rmu.Unlock()
	t.rcond.Broadcast()
	t.window.close()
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
	_ = t.send(Request{Op: OpTunnelAck, Length: consumed}) // a failed ack means the tunnel is ending
	return n, nil
}

// Write implements io.Writer. It blocks while the guest has not consumed what
// was already sent (StdinWindow bytes).
func (t *Tunnel) Write(p []byte) (int, error) {
	if t.udp {
		if len(p) > stdinChunk {
			return 0, fmt.Errorf("guest tunnel: datagram of %d bytes is over the %d-byte limit", len(p), stdinChunk)
		}
		if len(p) == 0 {
			return 0, nil
		}
		if !t.window.acquire(len(p)) {
			return 0, io.ErrClosedPipe
		}
		return len(p), t.send(Request{Op: OpTunnelData, Data: append([]byte(nil), p...)})
	}
	written := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > stdinChunk {
			chunk = chunk[:stdinChunk]
		}
		if !t.window.acquire(len(chunk)) {
			return written, io.ErrClosedPipe
		}
		if err := t.send(Request{Op: OpTunnelData, Data: append([]byte(nil), chunk...)}); err != nil {
			return written, err
		}
		written += len(chunk)
		p = p[len(chunk):]
	}
	return written, nil
}

// CloseWrite tells the guest service there is no more to read (TCP half-close).
func (t *Tunnel) CloseWrite() error {
	if t.udp {
		return nil
	}
	return t.send(Request{Op: OpTunnelData, EOF: true})
}

// Close ends the tunnel and its channel connection. It is safe to call twice.
func (t *Tunnel) Close() error {
	var err error
	t.closeOnce.Do(func() {
		_ = t.send(Request{Op: OpCancel})
		err = t.conn.Close()
		t.finish(io.ErrClosedPipe)
	})
	return err
}

func (t *Tunnel) send(r Request) error {
	r.ID = t.id
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	t.wmu.Lock()
	defer t.wmu.Unlock()
	_, err = t.conn.Write(append(append([]byte{'\n'}, b...), '\n'))
	return err
}
