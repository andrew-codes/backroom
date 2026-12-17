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
	"sync"
	"time"
)

// cancelGrace is how long ExecStream keeps reading after its context ends, for
// the output the guest produced and the stopped command's exit code. It is a
// variable so tests can shorten it.
var cancelGrace = 5 * time.Second

// Client is the host side of the channel. Socket is the unix socket QEMU
// exposes for the guest's serial port. Dial, when set, replaces the unix
// socket dial; the Hyper-V driver uses it to reach the guest's COM1 named pipe.
type Client struct {
	Socket string
	Dial   func(ctx context.Context) (io.ReadWriteCloser, error)
	// Poll is the pause between pings in WaitReady; zero means 250ms. A driver
	// whose guest is up in well under a second sets it lower.
	Poll time.Duration
	// Chunk is the most bytes of a put stream or of stdin that one request
	// carries; zero means ChunkSize (and stdinChunk for stdin). A guest on a
	// COM port sets COMChunk. A get is not limited: the guest to host
	// direction already writes in small pieces.
	Chunk int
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

// stdinSize is the most stdin one frame carries: Chunk, else stdinChunk.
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
func (c Client) WaitReady(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	for attempt := 1; ; attempt++ {
		pctx, pcancel := context.WithTimeout(ctx, 2*time.Second)
		last = c.Ping(pctx)
		pcancel()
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

// stdinChunk is the most stdin bytes one frame carries.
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
	conn, err := c.dial(ctx)
	if err != nil {
		return 0, fmt.Errorf("connect to guest agent: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var idb [8]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return 0, err
	}
	req.ID = binary.BigEndian.Uint64(idb[:])
	data, err := json.Marshal(req)
	if err != nil {
		return 0, err
	}
	// The leading newline ends any partial line left in the guest's buffer.
	connDebugf(conn, "request id=%d op=%s bytes=%d", req.ID, req.Op, len(data)+2)
	if _, err := conn.Write(append(append([]byte{'\n'}, data...), '\n')); err != nil {
		return 0, ctxOr(ctx, err)
	}

	var wmu sync.Mutex
	send := func(r Request) {
		r.ID = req.ID
		b, err := json.Marshal(r)
		if err != nil {
			return
		}
		wmu.Lock()
		defer wmu.Unlock()
		if r.Op != OpStdin { // a line per stdin chunk would drown the rest
			connDebugf(conn, "request id=%d op=%s bytes=%d", r.ID, r.Op, len(b)+2)
		}
		_, _ = conn.Write(append(append([]byte{'\n'}, b...), '\n'))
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
			t := time.AfterFunc(cancelGrace, func() { _ = conn.Close() })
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

	br := bufio.NewReader(conn)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return 0, ctxOr(ctx, err)
		}
		var resp Response
		if json.Unmarshal(line, &resp) != nil || resp.ID != req.ID {
			connDebugf(conn, "ignored a line of %dB (noise or another request's answer)", len(line))
			continue // noise or the answer to an abandoned request
		}
		if resp.Done {
			connDebugf(conn, "response id=%d done exit=%d error=%t", resp.ID, resp.ExitCode, resp.Error != "")
		}
		switch {
		case resp.Done:
			if resp.Error != "" {
				return resp.ExitCode, fmt.Errorf("guest exec: %s", resp.Error)
			}
			return resp.ExitCode, ctx.Err()
		case resp.Stream != "":
			w := sio.Stdout
			if resp.Stream == StreamStderr {
				w = sio.Stderr
			}
			if err := writeAll(w, resp.Data); err != nil {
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

func (c Client) do(ctx context.Context, req Request) (Response, error) {
	if err := c.checkLine(req); err != nil {
		return Response{}, err
	}
	conn, err := c.dial(ctx)
	if err != nil {
		return Response{}, fmt.Errorf("connect to guest agent: %w", err)
	}
	defer func() { _ = conn.Close() }()
	// Closing the connection is how a cancelled context unblocks the read.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			connDebugf(conn, "context ended (%v): closing the connection", ctx.Err())
			_ = conn.Close()
		case <-done:
		}
	}()

	var idb [8]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return Response{}, err
	}
	req.ID = binary.BigEndian.Uint64(idb[:])
	data, err := json.Marshal(req)
	if err != nil {
		return Response{}, err
	}
	// The leading newline ends any partial line left in the guest's buffer.
	connDebugf(conn, "request id=%d op=%s bytes=%d", req.ID, req.Op, len(data)+2)
	if _, err := conn.Write(append(append([]byte{'\n'}, data...), '\n')); err != nil {
		return Response{}, ctxOr(ctx, err)
	}

	br := bufio.NewReader(conn)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return Response{}, ctxOr(ctx, err)
		}
		var resp Response
		if json.Unmarshal(line, &resp) == nil && resp.ID == req.ID {
			connDebugf(conn, "response id=%d exit=%d error=%t", resp.ID, resp.ExitCode, resp.Error != "")
			return resp, nil
		}
		// Anything else is noise or the answer to an abandoned request.
		connDebugf(conn, "ignored a line of %dB (noise or another request's answer)", len(line))
	}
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
