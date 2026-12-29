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
	"math"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// cancelGrace is how long ExecStream keeps reading after its context ends, for
// the output the guest produced and the stopped command's exit code. It is a
// variable so tests can shorten it.
var cancelGrace = 5 * time.Second

// readerWait is how long a new connection may carry nothing back before the
// client gives up on it without sending its request, and pingResend how long
// it waits between pings meanwhile (see connect). A Windows guest on Hyper-V
// came back 46 seconds after a restart began. They are variables so tests can
// shorten them.
var (
	readerWait = time.Minute
	pingResend = 2 * time.Second
)

// redialFirst and redialMax bound the pause before a client with Redial set
// dials again: it doubles from the first to the second.
const (
	redialFirst = 10 * time.Millisecond
	redialMax   = 500 * time.Millisecond
)

// heldPingShare spaces the pings of a held connection (see Client.Hold): the
// next one waits a tenth of the time nothing has come back, and pingResend at
// least. A guest that lost the earlier pings is found at most a tenth later than
// it could be. A day of silence leaves fewer than 100 pings in the port, which
// is under the 4096 bytes a Windows guest takes at once.
const heldPingShare = 10

// ErrUnanswered is the error of a request that was not sent because no guest
// agent answered on the channel (see connect).
var ErrUnanswered = errors.New("guest agent did not answer")

// Client is the host side of the channel. Socket is the unix socket QEMU
// exposes for the guest's serial port. Dial, when set, replaces the unix
// socket dial; the Hyper-V driver uses it to reach the guest's COM1 named pipe.
type Client struct {
	Socket string
	Dial   func(ctx context.Context) (io.ReadWriteCloser, error)
	// Poll is the pause between pings in WaitReady; zero means 250ms. A driver
	// whose guest is up in well under a second sets it lower.
	Poll time.Duration
	// Chunk is the most bytes of a put stream, of stdin or of a tunnel that one
	// request carries; zero means ChunkSize (and stdinChunk for stdin and
	// tunnels). A guest on a COM port sets COMChunk. Set, it also makes a get
	// ask for COMGetChunk at a time instead of ChunkSize (see getSize).
	Chunk int
	// Paused reports whether the VM is paused. A driver that can pause a VM
	// sets it, so a command outlives a pause of any length: a paused guest
	// answers nothing, which otherwise ends the wait (see channel.watch).
	Paused func(ctx context.Context) bool
	// PingEvery is how long the channel may be quiet before a wait asks about its
	// request; zero means DefaultPing.
	PingEvery time.Duration
	// Redial is for a channel that takes one client at a time and turns any
	// other away instead of letting it wait, also for a moment after the last
	// client left. VirtualBox's serial socket closes the connection of such a
	// client, and VMware does not listen while it has one. A connection that is
	// refused or ends before anything came back is then dialed again, for up to
	// readerWait.
	Redial bool
	// Hold is for a channel that does not notice a client leave while the guest
	// reads nothing, and takes no other client until it does: VMware's serial
	// port. WaitReady then waits for the guest on one connection instead of a new
	// one every 2 seconds, and leaves it only once the guest has read everything
	// it sent.
	Hold bool
}

// checkLine refuses a request a COM port guest would lose, before any
// connection is made. Without Chunk the line is not limited here. The id is
// sized at its longest.
func (c Client) checkLine(req Request) error {
	if c.Chunk <= 0 {
		return nil
	}
	req.ID = math.MaxUint64
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if n := len(data) + 2; n > COMLineMax {
		return fmt.Errorf("the %s request is %d bytes, over the %d byte limit of a guest whose agent channel is a COM port (a COM port drops longer lines: serial.sys on Windows, and a Linux guest on Hyper-V never answered one); shorten the command, its arguments or its environment", req.Op, n, COMLineMax)
	}
	return nil
}

// chunk is the size of a put request: Chunk, else ChunkSize.
func (c Client) chunk() int {
	if c.Chunk > 0 && c.Chunk < ChunkSize {
		return c.Chunk
	}
	return ChunkSize
}

// stdinSize is the most stdin or tunnel data one frame carries: Chunk, else
// stdinChunk.
func (c Client) stdinSize() int {
	if c.Chunk > 0 && c.Chunk < stdinChunk {
		return c.Chunk
	}
	return stdinChunk
}

// stdinWindow is how many stdin bytes may be sent and not yet acknowledged:
// StdinWindow, or one chunk for a guest on a COM port. A COM port has no flow
// control, and on a Linux guest on Hyper-V a second 2 KiB stdin frame sent
// before the first was acknowledged was lost with everything after it, so the
// command never saw the end of its input. One frame at a time is how put
// already sends a file there.
func (c Client) stdinWindow() int {
	if c.Chunk > 0 {
		return c.stdinSize()
	}
	return StdinWindow
}

// Ping succeeds once the guest agent answers.
func (c Client) Ping(ctx context.Context) error {
	resp, err := c.do(ctx, Request{Op: OpPing})
	if err != nil {
		return err
	}
	if resp.Error != "" { // a broker that could not reach the guest says so
		return errors.New(resp.Error)
	}
	return nil
}

// Features asks the agent what it supports; see the Feature constants. An agent
// built before features existed answers none.
func (c Client) Features(ctx context.Context) ([]string, error) {
	resp, err := c.do(ctx, Request{Op: OpPing})
	if err != nil {
		return nil, err
	}
	if resp.Error != "" {
		return nil, errors.New(resp.Error)
	}
	return resp.Features, nil
}

// WaitReady pings until the agent answers, the context ends or timeout passes.
// With Hold set all of it happens on one connection for as long as that lasts.
func (c Client) WaitReady(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	for attempt := 1; ; attempt++ {
		if c.Hold {
			last = c.pingHeld(ctx)
		} else {
			pctx, pcancel := context.WithTimeout(ctx, 2*time.Second)
			last = c.Ping(pctx)
			pcancel()
		}
		if last == nil {
			Debugf("wait-ready: attempt %d answered", attempt)
			return nil
		}
		Debugf("wait-ready: attempt %d failed: %v", attempt, last)
		select {
		case <-ctx.Done():
			return fmt.Errorf("guest agent not ready after %s: %w", timeout, last)
		case <-time.After(c.poll()):
		}
	}
}

// pingHeld is Ping on a connection it keeps until the agent answers or ctx ends.
func (c Client) pingHeld(ctx context.Context) error {
	ch, pong, err := c.connect(ctx, true)
	if err != nil {
		return err
	}
	_ = ch.conn.Close()
	if pong.Error != "" {
		return errors.New(pong.Error)
	}
	return nil
}

func (c Client) poll() time.Duration {
	if c.Poll > 0 {
		return c.Poll
	}
	return 250 * time.Millisecond
}

// Exec runs a command in the guest and waits for it to finish.
//
// env may carry secrets: it travels only on the channel and is never logged or
// stored. user, when set, is the guest account the command runs as.
func (c Client) Exec(ctx context.Context, command []string, env map[string]string, dir, user string) (Response, error) {
	resp, err := c.do(ctx, Request{Op: OpExec, Command: command, Env: env, Dir: dir, User: user})
	if err != nil {
		return Response{}, err
	}
	if resp.Error != "" {
		return resp, fmt.Errorf("guest exec: %s", resp.Error)
	}
	return resp, nil
}

// ExecStream runs a command in the guest and copies its output to stdout and
// stderr as the guest produces it, then returns the command's exit code. A nil
// writer discards that stream.
//
// When ctx ends, the guest is asked to stop the command, the output produced up
// to then is still delivered and the error is ctx.Err(). Guests whose agent
// predates streaming run the command buffered instead: the output arrives when
// it finishes and a cancelled command's output is lost.
//
// env may carry secrets: it travels only on the channel and is never logged or
// stored. user, when set, is the guest account the command runs as.
func (c Client) ExecStream(ctx context.Context, command []string, env map[string]string, dir, user string, stdout, stderr io.Writer) (int, error) {
	return c.ExecStreamIO(ctx, command, env, dir, user, StreamIO{Stdout: stdout, Stderr: stderr})
}

// Size is the size of a terminal in character cells.
type Size struct{ Rows, Cols uint16 }

// StreamIO is what ExecStreamIO connects to the guest command.
type StreamIO struct {
	// Stdin, when set, is copied to the command's standard input until it
	// ends, and the command then sees end of file. It is read in its own
	// goroutine, which outlives the command when Stdin never returns.
	Stdin io.Reader
	// Stdout and Stderr receive the command's output; a nil one discards it.
	Stdout, Stderr io.Writer
	// TTY runs the command on a pseudo-terminal of the given Size. The
	// terminal merges stderr into stdout, so Stderr stays unused. Every Size
	// received on Resize is applied to the terminal.
	TTY    bool
	Size   Size
	Resize <-chan Size
}

// ExecStreamIO is ExecStream with standard input and an optional terminal.
//
// A guest agent that predates stdin support runs the command with no input; a
// note about that is written to Stderr. One that predates terminals cannot run
// a TTY command and the call fails.
func (c Client) ExecStreamIO(ctx context.Context, command []string, env map[string]string, dir, user string, sio StreamIO) (int, error) {
	req := Request{Op: OpExecStream, Command: command, Env: env, Dir: dir, User: user}
	if sio.Stdin != nil || sio.TTY {
		resp, err := c.do(ctx, Request{Op: OpPing})
		if err != nil {
			return 0, err
		}
		have := map[string]bool{}
		for _, f := range resp.Features {
			have[f] = true
		}
		if sio.TTY && !have[FeatureTTY] {
			return 0, errors.New("the guest agent does not support a terminal (-t); rebuild the image with a newer backroom")
		}
		if sio.Stdin != nil && !have[FeatureStdin] {
			_ = writeAll(sio.Stderr, []byte("backroom: the guest agent predates stdin support, so the command gets no input; rebuild the image with a newer backroom\n"))
			sio.Stdin = nil
		}
		req.Stdin = sio.Stdin != nil
		req.TTY, req.Rows, req.Cols = sio.TTY, sio.Size.Rows, sio.Size.Cols
	}
	code, err := c.execStream(ctx, req, sio)
	if !errors.Is(err, errStreamUnsupported) {
		return code, err
	}
	resp, err := c.Exec(ctx, command, env, dir, user)
	if err != nil {
		return 0, err
	}
	if err := writeAll(sio.Stdout, resp.Stdout); err != nil {
		return resp.ExitCode, err
	}
	return resp.ExitCode, writeAll(sio.Stderr, resp.Stderr)
}

var errStreamUnsupported = errors.New("guest agent does not support streaming exec")

func writeAll(w io.Writer, p []byte) error {
	if w == nil || len(p) == 0 {
		return nil
	}
	_, err := w.Write(p)
	return err
}

// stdinChunk is the most stdin or tunnel bytes one frame carries.
const stdinChunk = 32 * 1024

// credit is the sender's side of a window: it lets the sender have at most
// size bytes outstanding, that is sent and not yet acknowledged.
type credit struct {
	mu     sync.Mutex
	cond   *sync.Cond
	size   int
	used   int
	closed bool
}

func newCredit(size int) *credit {
	c := &credit{size: size}
	c.cond = sync.NewCond(&c.mu)
	return c
}

// acquire waits until n more bytes fit in the window. It reports false once
// the credit is closed. A chunk always fits an empty window.
func (c *credit) acquire(n int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for !c.closed && c.used > 0 && c.used+n > c.size {
		c.cond.Wait()
	}
	if c.closed {
		return false
	}
	c.used += n
	return true
}

func (c *credit) release(n int) {
	c.mu.Lock()
	c.used -= n
	c.mu.Unlock()
	c.cond.Broadcast()
}

// drain waits until everything sent is acknowledged. It reports false once the
// credit is closed with some of it still outstanding.
func (c *credit) drain() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for !c.closed && c.used > 0 {
		c.cond.Wait()
	}
	return c.used == 0
}

func (c *credit) outstanding() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.used > 0
}

func (c *credit) close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.cond.Broadcast()
}

func (c Client) execStream(ctx context.Context, req Request, sio StreamIO) (int, error) {
	if err := c.checkLine(req); err != nil {
		return 0, err
	}
	ch, pong, err := c.connect(ctx, false)
	if err != nil {
		return 0, err
	}
	defer func() { _ = ch.conn.Close() }()
	if pong.Error != "" { // a broker that could not reach the guest says so
		return 0, fmt.Errorf("guest exec: %s", pong.Error)
	}

	if req.ID, err = newID(); err != nil {
		return 0, err
	}
	stopWatch := ch.watch(ctx, req.ID, c.Paused)
	defer stopWatch()
	if err := ch.write(req); err != nil {
		return 0, ch.failure(ctx, err)
	}

	send := func(r Request) {
		r.ID = req.ID
		_ = ch.write(r) // a failed write shows as the read failing
	}
	cancelGuest := func() { send(Request{Op: OpCancel}) }
	// When ctx ends, ask the guest to stop the command and keep reading for its
	// last output. Closing the connection after a grace period is what bounds
	// a guest that never answers.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			t := time.AfterFunc(cancelGrace, func() { _ = ch.conn.Close() })
			defer t.Stop()
			cancelGuest()
			<-done
		case <-done:
		}
	}()

	window := newCredit(c.stdinWindow())
	defer window.close()
	if req.Stdin {
		go pumpStdin(sio.Stdin, c.stdinSize(), window, send)
	}
	if req.TTY && sio.Resize != nil {
		go func() {
			for {
				select {
				case sz, ok := <-sio.Resize:
					if !ok {
						return
					}
					send(Request{Op: OpResize, Rows: sz.Rows, Cols: sz.Cols})
				case <-done:
					return
				}
			}
		}()
	}

	check := newOutputCheck()
	for {
		resp, err := ch.answerTo(ctx, req.ID)
		if err != nil {
			return 0, err
		}
		if resp.Done {
			connDebugf(ch.conn, "response id=%d done exit=%d error=%t", resp.ID, resp.ExitCode, resp.Error != "")
		}
		switch {
		case resp.Done:
			if err := check.end(resp); err != nil {
				connDebugf(ch.conn, "response id=%d: %v", resp.ID, err)
				return resp.ExitCode, fmt.Errorf("guest exec: %w", err)
			}
			if resp.Error != "" {
				return resp.ExitCode, fmt.Errorf("guest exec: %s", resp.Error)
			}
			return resp.ExitCode, ctx.Err()
		case resp.Stream != "":
			if !check.take(resp) {
				connDebugf(ch.conn, "response id=%d: a %s frame of %dB arrived damaged", resp.ID, resp.Stream, len(resp.Data))
				continue
			}
			w := sio.Stdout
			if resp.Stream == StreamStderr {
				w = sio.Stderr
			}
			if err := ch.deliver(func() error { return writeAll(w, resp.Data) }); err != nil {
				cancelGuest()
				return 0, err
			}
		case resp.Ack > 0:
			window.release(resp.Ack)
		case isUnknownOp(resp.Error):
			return 0, errStreamUnsupported
		case resp.Error != "":
			return 0, fmt.Errorf("guest exec: %s", resp.Error)
		}
	}
}

// ErrOutputLost is the error of an exec whose output, or final answer, the
// channel lost or damaged on the way from the guest: a Linux guest's COM1
// under Hyper-V loses runs of the bytes it sends (decision 0071). The command
// ran, but what it wrote did not all arrive. When the final answer is what
// arrived damaged, the exit code that comes with the error is not the
// command's.
var ErrOutputLost = errors.New("some of the command's output was lost on the way from the guest")

// outputCheck follows the output frames of one exec against the sums and
// totals the agent sends with them. Frames from an agent built before those
// carry no sum and pass unchecked.
//
// A run the line loses from a frame's data changes its sum, and one that takes
// the frame's newline merges it into the next line, which then reads as that
// next frame alone. The totals catch the second: a serial line keeps the order
// of what it carries, so the bytes of a stream that arrive whole can only fall
// short of what the agent sent.
type outputCheck struct {
	written map[string]int64 // bytes of each stream handed on
	damaged int              // frames that arrived damaged
	summed  bool             // a frame carried a sum
}

func newOutputCheck() *outputCheck {
	return &outputCheck{written: map[string]int64{}}
}

// take reports whether frame arrived whole, so its data goes to the caller.
func (c *outputCheck) take(frame Response) bool {
	if frame.Sum == "" {
		c.written[frame.Stream] += int64(len(frame.Data))
		return true
	}
	c.summed = true
	if chunkSum(frame.Data) != frame.Sum {
		c.damaged++
		return false
	}
	c.written[frame.Stream] += int64(len(frame.Data))
	return true
}

// end checks the final frame against what came before it. The error wraps
// ErrOutputLost.
func (c *outputCheck) end(final Response) error {
	if final.Sum == "" {
		if c.summed {
			return fmt.Errorf("%w: the command's final answer arrived without its sum, so it was damaged", ErrOutputLost)
		}
		return nil // an agent built before decision 0071
	}
	if sum := doneSum(final); sum != final.Sum {
		return fmt.Errorf("%w: the command's final answer arrived damaged (CRC-32C %s where the agent sent %s), so its exit code is unknown", ErrOutputLost, sum, final.Sum)
	}
	// A frame whose stream name the line changed counts as missing from its
	// own stream, and its bytes under another name as a difference too.
	var missing, sent int64
	short := false
	for name, n := range final.Sent {
		sent += n
		missing += max(n-c.written[name], 0)
	}
	for name, n := range c.written {
		short = short || n != final.Sent[name]
	}
	if !short && missing == 0 && c.damaged == 0 {
		return nil
	}
	return fmt.Errorf("%w: %d of the %d bytes it wrote did not arrive whole, and the command exited with %d", ErrOutputLost, missing, sent, final.ExitCode)
}

// pumpStdin copies r to the guest as stdin frames, never more than the window
// ahead of what the guest consumed, and ends with the EOF marker. It stops when
// the window is closed.
func pumpStdin(r io.Reader, size int, window *credit, send func(Request)) {
	buf := make([]byte, size)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if !window.acquire(n) {
				return
			}
			send(Request{Op: OpStdin, Data: append([]byte(nil), buf[:n]...)})
		}
		if err != nil {
			send(Request{Op: OpStdin, EOF: true})
			return
		}
	}
}

// connect dials the agent and returns once an agent has answered a ping on the
// new connection, with that answer and a reader holding whatever followed it.
// A serial line takes bytes whether or not anything in the guest reads them,
// so a request written while the guest restarts is lost and its answer never
// comes; holding the request until an agent answers keeps it from being sent
// into nothing.
//
// While the channel carries nothing back the ping is sent again every
// pingResend, so an agent that starts reading meanwhile answers one. Each ping
// has a new id because a broker refuses an id it still waits on. Once nothing
// has come back for readerWait the connection is closed, which frees a channel
// that takes one client at a time, and connect fails with ErrUnanswered. Bytes
// of any kind count as an answer for the wait: an agent still writing an
// abandoned request's answer, which takes minutes over a COM port, answers the
// ping after it.
//
// With Redial set, a connection the channel refuses, or closes before anything
// came back, counts as nothing coming back too, and connect dials again.
//
// With hold set connect keeps the connection however long nothing comes back,
// and returns only on the answer to the last ping it sent. The guest has then
// read everything sent before that ping, so the connection can be left (see
// Client.Hold). It pings less often the longer it waits (see heldPingShare).
func (c Client) connect(ctx context.Context, hold bool) (*channel, Response, error) {
	start := time.Now()
	for pause := redialFirst; ; pause = min(2*pause, redialMax) {
		ch, pong, err := c.connectOnce(ctx, hold)
		if away := (turnedAwayError{}); !c.Redial || !errors.As(err, &away) {
			return ch, pong, err
		}
		if time.Since(start) >= readerWait {
			return nil, Response{}, fmt.Errorf("%w in %s, so the request was not sent; the guest's serial port takes one command at a time, and another may be using it (%w)", ErrUnanswered, readerWait, err)
		}
		Debugf("the channel turned the connection away before anything came back: dialing again in %s", pause)
		select {
		case <-ctx.Done():
			return nil, Response{}, fmt.Errorf("%w (%w)", ctx.Err(), err)
		case <-time.After(pause):
		}
	}
}

// turnedAwayError is the error of a connection that was refused, or ended before
// anything came back on it. At most pings went out, so dialing again repeats no
// request.
type turnedAwayError struct{ error }

func (e turnedAwayError) Unwrap() error { return e.error }

// connectOnce is connect on one connection.
func (c Client) connectOnce(ctx context.Context, hold bool) (*channel, Response, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		err = fmt.Errorf("connect to guest agent: %w", err)
		if notListening(err) {
			err = turnedAwayError{err}
		}
		return nil, Response{}, err
	}
	heard := &lastRead{r: conn, start: time.Now()}
	ch := &channel{pingEvery: c.PingEvery, conn: conn, br: bufio.NewReader(heard), heard: heard}
	closeConn := sync.OnceFunc(func() { _ = conn.Close() })
	failed := func(err error) error {
		closeConn()
		if ctx.Err() == nil && !heard.any.Load() {
			return turnedAwayError{ctxOr(ctx, err)}
		}
		return ctxOr(ctx, err)
	}

	// Closing the connection also ends a ping the channel does not take, which
	// would otherwise keep the pinger from seeing ctx end.
	defer context.AfterFunc(ctx, func() {
		connDebugf(conn, "context ended (%v): closing the connection", ctx.Err())
		closeConn()
	})()

	var mu sync.Mutex
	pings := map[uint64]bool{}
	var newest uint64
	answered := false // no ping goes out behind the answer that ends the wait
	ping := func() error {
		id, err := newID()
		if err != nil {
			return err
		}
		mu.Lock()
		if answered {
			mu.Unlock()
			return nil
		}
		pings[id], newest = true, id
		mu.Unlock()
		return ch.write(Request{ID: id, Op: OpPing})
	}
	if err := ping(); err != nil {
		return nil, Response{}, failed(err)
	}

	var gaveUp atomic.Bool
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(pingResend)
		defer tick.Stop()
		pinged := time.Now()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			switch quiet := heard.since(); {
			case hold && time.Since(pinged) < quiet/heldPingShare:
			case quiet >= readerWait && !hold:
				connDebugf(conn, "nothing came back in %s: closing the connection", quiet.Round(time.Millisecond))
				gaveUp.Store(true)
				closeConn()
				return
			case quiet >= pingResend:
				pinged = time.Now()
				_ = ping() // a failed write shows as the read failing
			}
		}
	}()

	pong, err := func() (Response, error) {
		for {
			resp, err := ch.read()
			if err != nil {
				return Response{}, err
			}
			mu.Lock()
			ours := pings[resp.ID]
			answered = ours && (!hold || resp.ID == newest)
			done := answered
			mu.Unlock()
			switch {
			case done:
				connDebugf(conn, "response id=%d to op=%s", resp.ID, OpPing)
				return resp, nil
			case ours:
				connDebugf(conn, "response id=%d to op=%s, with a later one still unread", resp.ID, OpPing)
			default:
				connDebugf(conn, "ignored an answer to id=%d (another request's)", resp.ID)
			}
		}
	}()
	// The request goes out only after the pinger has stopped, so the two
	// never write at once.
	close(stop)
	<-stopped
	// gaveUp comes first: a pong read just as the pinger gave up arrived on a
	// connection that is already closed.
	if gaveUp.Load() {
		return nil, Response{}, fmt.Errorf("%w in %s, so the request was not sent; the guest may be restarting, or its agent may have stopped", ErrUnanswered, readerWait)
	}
	if err != nil {
		return nil, Response{}, failed(err)
	}
	return ch, pong, nil
}

// notListening reports whether err is how a dial fails on a unix socket that
// takes no client right now. VMware removes the socket's file and makes a new
// one each time it listens again, so for a moment there is none.
func notListening(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist)
}

// lastRead is a reader that remembers when it last returned bytes. Times are
// offsets from start, so they follow the monotonic clock.
type lastRead struct {
	r     io.Reader
	start time.Time
	last  atomic.Int64 // nanoseconds after start
	any   atomic.Bool  // whether it ever returned bytes; last stays 0 for some that arrive in the first clock tick
}

func (l *lastRead) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	if n > 0 {
		l.any.Store(true)
		l.touch()
	}
	return n, err
}

func (l *lastRead) touch() { l.last.Store(int64(time.Since(l.start))) }

// at is when the reader last returned bytes, as an offset from start.
func (l *lastRead) at() int64 { return l.last.Load() }

// since is how long ago the reader last returned bytes, or was made.
func (l *lastRead) since() time.Duration {
	return time.Since(l.start) - time.Duration(l.last.Load())
}

// newID is a random request id.
func newID() (uint64, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint64(b[:]), nil
}

// do sends req on a new connection and returns the agent's one answer to it.
// An answer that arrived damaged fails with an error that wraps errDamaged
// (see channel.onlyAnswerTo).
func (c Client) do(ctx context.Context, req Request) (Response, error) {
	if err := c.checkLine(req); err != nil {
		return Response{}, err
	}
	ch, pong, err := c.connect(ctx, false)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = ch.conn.Close() }()
	if req.Op == OpPing || pong.Error != "" {
		// connect's ping answers a ping. An error is a broker's that could not
		// reach the guest, and the caller words it like the agent's own.
		return pong, nil
	}
	// Closing the connection is how a cancelled context unblocks the read.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			connDebugf(ch.conn, "context ended (%v): closing the connection", ctx.Err())
			_ = ch.conn.Close()
		case <-done:
		}
	}()

	if req.ID, err = newID(); err != nil {
		return Response{}, err
	}
	stopWatch := ch.watch(ctx, req.ID, c.Paused)
	defer stopWatch()
	if err := ch.write(req); err != nil {
		return Response{}, ch.failure(ctx, err)
	}
	resp, err := ch.onlyAnswerTo(ctx, req)
	if err != nil {
		return Response{}, err
	}
	connDebugf(ch.conn, "response id=%d exit=%d error=%t", resp.ID, resp.ExitCode, resp.Error != "")
	return resp, nil
}

// dial connects to the agent. With BACKROOM_DEBUG_AGENT set the connection
// traces its traffic to stderr (see DebugEnv).
func (c Client) dial(ctx context.Context) (io.ReadWriteCloser, error) {
	var conn io.ReadWriteCloser
	var err error
	if c.Dial != nil {
		conn, err = c.Dial(ctx)
	} else {
		var d net.Dialer
		conn, err = d.DialContext(ctx, "unix", c.Socket)
	}
	if err != nil {
		Debugf("dial failed: %v", err)
		return nil, err
	}
	return wrapDebug(conn), nil
}

func ctxOr(ctx context.Context, err error) error {
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	if errors.Is(err, net.ErrClosed) {
		return errors.New("guest agent connection closed")
	}
	return fmt.Errorf("guest agent: %w", err)
}
