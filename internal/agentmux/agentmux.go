// Package agentmux shares one guest agent connection between many clients.
//
// The remote drivers reach the agent through the hypervisor's serial console,
// and a serial console carries one connection at a time: opening a second one
// either fails (Proxmox) or takes the console from the first (`virsh console
// --force`). A port forward holds a connection for as long as a client uses it,
// so without a broker it would lock out `exec`, `cp` and every other command.
//
// A Broker holds the single upstream connection and serves any number of
// clients over it. The agent protocol is line-delimited JSON whose requests and
// answers carry a random 64-bit ID, so the broker only has to remember which
// client sent which ID and hand each answer line back to that client; it never
// rewrites an answer. A client sees the same protocol it would see on the
// console.
package agentmux

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
)

// DefaultIdle is how long the broker keeps the upstream connection after the
// last request finished. Releasing it lets other tools (another machine, the
// hypervisor's own console) use the serial port while nothing is going on; the
// next request opens it again.
const DefaultIdle = 20 * time.Second

// clientQueue is how many answer lines may wait for a client that reads slowly
// before the broker stops reading the upstream (which, through the agent's own
// flow control, slows the guest down for everyone).
const clientQueue = 1024

// Dialer opens one connection to the guest agent: the hypervisor's console.
type Dialer func(ctx context.Context) (io.ReadWriteCloser, error)

// Broker shares one upstream connection. The zero value is not usable; use New.
type Broker struct {
	// Unread is the most bytes the broker lets wait unread in the guest, over
	// all its clients together (see pace). Zero means no limit. A guest on a COM
	// port needs agent.COMLineMax: the rest of the port's receive buffer is room
	// for the pings that ask how far the agent has read. Set it before the first
	// Dial or Serve.
	Unread int
	// AskAgain is how long a paced write waits for the answer to its ping; zero
	// means askAgain. Set it before the first Dial or Serve.
	AskAgain time.Duration

	dial Dialer
	idle time.Duration

	// ctx ends at Close, so Close does not wait for a slow dial.
	ctx  context.Context //nolint:containedctx // the broker's life, not a call's
	stop context.CancelFunc

	// connMu serializes opening the upstream.
	connMu sync.Mutex

	mu      sync.Mutex
	up      *upstream
	routes  map[uint64]*route
	clients map[*client]struct{}
	timer   *time.Timer
	closed  bool
	wg      sync.WaitGroup
}

// New returns a Broker that opens its upstream with dial. idle is how long the
// upstream is kept with nothing in flight; zero means DefaultIdle and a negative
// value keeps it until the broker closes.
func New(dial Dialer, idle time.Duration) *Broker {
	if idle == 0 {
		idle = DefaultIdle
	}
	ctx, stop := context.WithCancel(context.Background())
	return &Broker{dial: dial, idle: idle, ctx: ctx, stop: stop, routes: map[uint64]*route{}, clients: map[*client]struct{}{}}
}

// route is one request whose answers are still expected.
type route struct {
	cl        *client
	up        *upstream
	streaming bool
}

type client struct {
	conn net.Conn
	out  chan []byte
	done chan struct{}
	once sync.Once
	ids  map[uint64]struct{} // guarded by Broker.mu
}

func (c *client) close() {
	c.once.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

// send queues one answer line; it gives up once the client is gone.
func (c *client) send(line []byte) {
	select {
	case c.out <- line:
	case <-c.done:
	}
}

func (c *client) writeLoop() {
	for {
		select {
		case line := <-c.out:
			if _, err := c.conn.Write(line); err != nil {
				c.close()
				return
			}
		case <-c.done:
			return
		}
	}
}

// Dial returns an in-process client: a connection that speaks the agent
// protocol through the broker, for a caller in the same process.
func (b *Broker) Dial(context.Context) (io.ReadWriteCloser, error) {
	a, c := net.Pipe()
	if !b.serveConn(c) {
		_ = a.Close()
		return nil, errors.New("agent broker is closed")
	}
	return a, nil
}

// Serve accepts clients on l until ctx ends or l fails. It closes l.
func (b *Broker) Serve(ctx context.Context, l net.Listener) error {
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if !b.serveConn(c) {
			_ = c.Close()
			return nil
		}
	}
}

func (b *Broker) serveConn(conn net.Conn) bool {
	cl := &client{conn: conn, out: make(chan []byte, clientQueue), done: make(chan struct{}), ids: map[uint64]struct{}{}}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return false
	}
	b.clients[cl] = struct{}{}
	b.wg.Add(2)
	b.mu.Unlock()
	go func() {
		defer b.wg.Done()
		cl.writeLoop()
	}()
	go func() {
		defer b.wg.Done()
		b.readClient(cl)
	}()
	return true
}

// Close ends every client and the upstream connection.
func (b *Broker) Close() {
	b.stop()
	b.mu.Lock()
	b.closed = true
	up := b.up
	b.up = nil
	cls := make([]*client, 0, len(b.clients))
	for c := range b.clients {
		cls = append(cls, c)
	}
	if b.timer != nil {
		b.timer.Stop()
	}
	b.mu.Unlock()
	if up != nil {
		up.close()
	}
	for _, c := range cls {
		c.close()
	}
	b.wg.Wait()
}

// Active is how many requests are waiting for answers; tests use it.
func (b *Broker) Active() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.routes)
}

// Connected reports whether the upstream connection is open.
func (b *Broker) Connected() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.up != nil
}

// header is the part of a line the broker reads: it routes on ID, and on Op,
// Done and Error to know when a request has ended. Data and Ack tell how much of
// a stream the agent has read (see pace).
type header struct {
	ID    uint64 `json:"id"`
	Op    string `json:"op"`
	Done  bool   `json:"done"`
	Error string `json:"error"`
	Data  []byte `json:"data"`
	Ack   int    `json:"ack"`
}

// A line with one of these ops continues a request that is already routed: it
// has no answer of its own.
func isFollowUp(op string) bool {
	switch op {
	case agent.OpCancel, agent.OpStdin, agent.OpResize, agent.OpTunnelData, agent.OpTunnelAck:
		return true
	}
	return false
}

// A request with one of these ops is answered by several frames and ends with
// a Done frame; any other op has exactly one answer.
func isStreaming(op string) bool { return op == agent.OpExecStream || op == agent.OpTunnel }

func (b *Broker) readClient(cl *client) {
	defer b.dropClient(cl)
	br := bufio.NewReaderSize(cl.conn, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			var h header
			if json.Unmarshal(line, &h) == nil && h.Op != "" {
				b.request(cl, h, line)
			}
		}
		if err != nil {
			return
		}
	}
}

func (b *Broker) request(cl *client, h header, line []byte) {
	if isFollowUp(h.Op) {
		b.mu.Lock()
		r := b.routes[h.ID]
		b.mu.Unlock()
		if r == nil || r.cl != cl {
			return // it ended, or it is not this client's
		}
		if err := r.up.write(h, line); err != nil {
			b.dropUpstream(r.up, err)
		}
		return
	}
	// The upstream may be released for being idle between opening it and
	// registering the request; opening it again settles that.
	for attempt := 0; ; attempt++ {
		up, err := b.ensureUpstream()
		if err != nil {
			cl.send(failure(h.ID, err))
			return
		}
		b.mu.Lock()
		switch {
		case b.closed:
			b.mu.Unlock()
			cl.send(failure(h.ID, errors.New("agent broker is closed")))
			return
		case b.routes[h.ID] != nil:
			b.mu.Unlock()
			cl.send(failure(h.ID, errors.New("request id in use")))
			return
		case b.up != up && attempt < 3:
			b.mu.Unlock()
			continue
		}
		b.routes[h.ID] = &route{cl: cl, up: up, streaming: isStreaming(h.Op)}
		cl.ids[h.ID] = struct{}{}
		if b.timer != nil {
			b.timer.Stop()
		}
		b.mu.Unlock()
		if err := up.write(h, line); err != nil {
			b.dropUpstream(up, err)
		}
		return
	}
}

// failure is the frame that ends a request the broker could not carry.
func failure(id uint64, err error) []byte {
	data, _ := json.Marshal(agent.Response{ID: id, Done: true, Error: "agent channel: " + err.Error()})
	return append(data, '\n')
}

// ensureUpstream returns the open upstream connection, opening it if needed.
func (b *Broker) ensureUpstream() (*upstream, error) {
	b.connMu.Lock()
	defer b.connMu.Unlock()
	b.mu.Lock()
	up, closed := b.up, b.closed
	b.mu.Unlock()
	if closed {
		return nil, errors.New("agent broker is closed")
	}
	if up != nil {
		return up, nil
	}
	ctx, cancel := context.WithTimeout(b.ctx, 2*time.Minute)
	defer cancel()
	conn, err := b.dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect to guest agent: %w", err)
	}
	up = newUpstream(conn, b.Unread)
	if b.AskAgain > 0 {
		up.askAgain = b.AskAgain
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		_ = conn.Close()
		return nil, errors.New("agent broker is closed")
	}
	b.up = up
	b.wg.Add(1)
	b.mu.Unlock()
	go func() {
		defer b.wg.Done()
		b.readUpstream(up)
	}()
	return up, nil
}

func (b *Broker) readUpstream(up *upstream) {
	br := bufio.NewReaderSize(up.conn, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if t := agent.DropStale(bytes.TrimSpace(line)); len(t) > 0 {
			var h header
			if json.Unmarshal(t, &h) == nil {
				if up.pace != nil {
					up.pace.heard(h)
				}
				b.answer(h, append(t, '\n'))
			}
		}
		if err != nil {
			b.dropUpstream(up, err)
			return
		}
	}
}

// answer hands one answer line to the client that asked, and forgets the
// request when this line ends it.
func (b *Broker) answer(h header, line []byte) {
	b.mu.Lock()
	r := b.routes[h.ID]
	if r != nil && (!r.streaming || h.Done || h.Error != "") {
		b.forget(h.ID, r)
	}
	b.mu.Unlock()
	if r != nil {
		r.cl.send(line)
	}
}

// forget removes a route; the caller holds b.mu. When nothing is in flight the
// idle timer starts.
func (b *Broker) forget(id uint64, r *route) {
	delete(b.routes, id)
	delete(r.cl.ids, id)
	if r.up.pace != nil {
		r.up.pace.forget(id)
	}
	if len(b.routes) == 0 && b.up != nil && b.idle > 0 && !b.closed {
		up := b.up
		if b.timer != nil {
			b.timer.Stop()
		}
		b.timer = time.AfterFunc(b.idle, func() { b.release(up) })
	}
}

// release closes up when it is still current and nothing is in flight.
func (b *Broker) release(up *upstream) {
	b.mu.Lock()
	if b.up != up || len(b.routes) > 0 || b.closed {
		b.mu.Unlock()
		return
	}
	b.up = nil
	b.mu.Unlock()
	up.close()
}

// dropUpstream discards a failed upstream. Requests that were waiting on it end
// with an error, so their clients do not wait for answers that cannot come; the
// next request opens a new connection.
func (b *Broker) dropUpstream(up *upstream, cause error) {
	up.close()
	b.mu.Lock()
	if b.up == up {
		b.up = nil
	}
	var lost []*route
	var ids []uint64
	for id, r := range b.routes {
		if r.up == up {
			lost = append(lost, r)
			ids = append(ids, id)
		}
	}
	for i, r := range lost {
		delete(b.routes, ids[i])
		delete(r.cl.ids, ids[i])
	}
	b.mu.Unlock()
	if cause == nil || errors.Is(cause, io.EOF) {
		cause = errors.New("the console closed")
	}
	for i, r := range lost {
		r.cl.send(failure(ids[i], cause))
	}
}

// dropClient forgets a client's requests. A stream still running in the guest
// (an exec, a tunnel) is cancelled, so it does not outlive the client.
func (b *Broker) dropClient(cl *client) {
	cl.close()
	b.mu.Lock()
	delete(b.clients, cl)
	type cancel struct {
		up *upstream
		id uint64
	}
	var cancels []cancel
	for id := range cl.ids {
		r := b.routes[id]
		if r == nil {
			continue
		}
		if r.streaming {
			cancels = append(cancels, cancel{r.up, id})
		}
		b.forget(id, r)
	}
	b.mu.Unlock()
	for _, c := range cancels {
		data, _ := json.Marshal(agent.Request{ID: c.id, Op: agent.OpCancel})
		if err := c.up.write(header{ID: c.id, Op: agent.OpCancel}, data); err != nil {
			b.dropUpstream(c.up, err)
		}
	}
}
