package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// chunkSize caps the output carried by one frame, which also bounds the
// agent's memory per stream: a frame is sent before the next read.
const chunkSize = 32 * 1024

// serveSeq numbers the Serve calls of this process, so a trace tells a request
// loop that ended from the one that replaced it.
var serveSeq atomic.Uint64

// Serve answers requests read from rw until it fails or reaches EOF. It runs
// inside the guest. Each request is handled concurrently; writes are
// serialized so responses never interleave.
//
// While a trace is installed (SetTrace) it logs its entry and exit with the
// error that ended it, each request by op and id, and each frame it writes.
func Serve(ctx context.Context, rw io.ReadWriter) (serveErr error) {
	sid := serveSeq.Add(1)
	tracef("serve#%d: enter", sid)
	// Registered first, so it runs after wg.Wait and reports the real end.
	defer func() { tracef("serve#%d: exit err=%v", sid, serveErr) }()

	var mu sync.Mutex
	var wg sync.WaitGroup
	defer wg.Wait()

	// A streaming command is stopped when the connection ends or the host
	// cancels it. Waiting for wg comes after the cancel (defers run last in
	// first out).
	sctx, cancelAll := context.WithCancel(ctx)
	defer cancelAll()
	var streams sync.Map // request ID to *execStream

	// held has the ID of every request that still owes the host an answer. It
	// answers a ping's Of, so an ID goes in before the next line is read and
	// out only after the last answer is written: a host told the agent does
	// not hold its request stops waiting for that answer.
	var held sync.Map
	hold := func(id uint64) (release func()) {
		held.Store(id, true)
		return func() { held.Delete(id) }
	}

	frames := newFrameTrace(sid)
	write := func(resp Response) error {
		data, err := json.Marshal(resp)
		if err != nil {
			tracef("serve#%d: resp id=%d is not encodable: %v", sid, resp.ID, err)
			return err
		}
		line := append(data, '\n')
		mu.Lock()
		defer mu.Unlock()
		start := time.Now()
		n, err := rw.Write(line)
		failure := err
		if err == nil && n < len(line) {
			failure = io.ErrShortWrite // only reported: what Serve returns is unchanged
		}
		frames.note(resp, len(line), n, failure, time.Since(start))
		return err
	}

	// A request's answers go only to the host that sent it. On a channel that
	// outlives its host's connection (see hostWatcher), they are dropped once
	// that host has gone, and its streaming commands are stopped.
	hostLeft := func() <-chan struct{} { return nil }
	if w, ok := rw.(hostWatcher); ok {
		hostLeft = w.HostLeft
	}
	forHost := func(req Request, left <-chan struct{}) func(Response) error {
		var once sync.Once
		return func(resp Response) error {
			select {
			case <-left:
				once.Do(func() {
					tracef("serve#%d: id=%d op=%s: its host has gone, so its answers are dropped", sid, req.ID, req.Op)
				})
				return errHostLeft
			default:
			}
			return write(resp)
		}
	}
	stopOnLeave := func(ctx context.Context, left <-chan struct{}, cancel context.CancelFunc) {
		if left == nil {
			return
		}
		go func() {
			select {
			case <-left:
				cancel()
			case <-ctx.Done():
			}
		}()
	}

	br := bufio.NewReader(rw)
	dropped := 0
	reqs := newRequestTrace()
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var req Request
			// Garbage lines (a half-written request, line noise) are dropped.
			if json.Unmarshal(line, &req) == nil && req.Op != "" {
				if reqs.traced(req) {
					tracef("serve#%d: req id=%d op=%s line=%dB", sid, req.ID, req.Op, len(line))
				}
				left := hostLeft()
				send := forHost(req, left)
				switch req.Op {
				case OpCancel:
					if st, ok := streams.Load(req.ID); ok {
						st.(*execStream).cancel()
					}
				case OpTunnelAck:
					if st, ok := streams.Load(req.ID); ok && st.(*execStream).credit != nil {
						st.(*execStream).credit.release(req.Length)
					}
				case OpStdin, OpTunnelData:
					if st, ok := streams.Load(req.ID); ok && st.(*execStream).stdin != nil {
						st.(*execStream).take(req)
					}
				case OpResize:
					if st, ok := streams.Load(req.ID); ok {
						st.(*execStream).resizeTo(req.Rows, req.Cols)
					}
				case OpTunnel:
					rctx, cancel := context.WithCancel(sctx)
					st := &execStream{cancel: cancel, stdin: newStdinPump(), credit: newCredit(TunnelWindow)}
					streams.Store(req.ID, st)
					stopOnLeave(rctx, left, cancel)
					release := hold(req.ID)
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer release()
						defer streams.Delete(req.ID)
						defer cancel()
						runTunnel(rctx, st, req, send)
					}()
				case OpExecStream:
					// Registered before the next line is read, so a cancel,
					// stdin or resize that follows always finds it.
					rctx, cancel := context.WithCancel(sctx)
					st := &execStream{cancel: cancel}
					if req.Stdin {
						st.stdin = newStdinPump()
					}
					streams.Store(req.ID, st)
					stopOnLeave(rctx, left, cancel)
					release := hold(req.ID)
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer release()
						defer streams.Delete(req.ID)
						defer cancel()
						runExecStream(rctx, st, req, send)
					}()
				default:
					// A put or get is in use from when it is read until its
					// answer is written: a get's answer takes minutes to
					// cross a COM port, which must not count as idle, and a
					// chunk read before its transfer's abort keeps the abort
					// in force until the chunk has been refused.
					releaseXfer := transfers.hold(req)
					release := hold(req.ID)
					var unknown uint64
					if req.Op == OpPing && req.Of != 0 {
						if _, ok := held.Load(req.Of); !ok {
							unknown = req.Of
							tracef("serve#%d: ping id=%d asks about id=%d, which is not held", sid, req.ID, req.Of)
						} else if st, ok := streams.Load(req.Of); ok && st.(*execStream).received < req.Offset {
							unknown = req.Of
							tracef("serve#%d: ping id=%d asks about id=%d, which got %dB of %dB", sid, req.ID, req.Of, st.(*execStream).received, req.Offset)
						}
					}
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer release()
						defer releaseXfer()
						start := time.Now()
						resp := handle(ctx, req)
						resp.Unknown = unknown
						tracef("serve#%d: handled id=%d op=%s in %s", sid, req.ID, req.Op, time.Since(start).Round(time.Millisecond))
						_ = send(resp)
					}()
				}
			} else if dropped++; dropped <= droppedTraceLimit {
				// Only the size: a dropped line may be half a request.
				tracef("serve#%d: dropped a line of %dB that is not a request", sid, len(line))
			}
		}
		if err != nil {
			if dropped > droppedTraceLimit {
				tracef("serve#%d: dropped %d lines in all", sid, dropped)
			}
			tracef("serve#%d: request loop ends: %v", sid, err)
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// hostWatcher is a channel whose host end can go away while the channel stays
// open: a COM port, whose line outlives each client of the VM's COM pipe on
// the host. HostLeft returns a channel that is closed the next time the host's
// end goes away; nil when the channel cannot tell.
type hostWatcher interface {
	HostLeft() <-chan struct{}
}

// errHostLeft is the error of a write for a host that has gone.
var errHostLeft = errors.New("the host that sent the request has gone")

func handle(ctx context.Context, req Request) Response {
	switch req.Op {
	case OpPing:
		return Response{ID: req.ID, Features: features()}
	case OpExec:
		return runExec(ctx, req)
	case OpPut:
		return failed(req.ID, transfers.put(req))
	case OpGet:
		return transfers.get(req)
	case OpAbort:
		return failed(req.ID, transfers.abort(req.Xfer))
	case OpMount:
		return failed(req.ID, runMount(req))
	default:
		return Response{ID: req.ID, Error: fmt.Sprintf("%s %q", errUnknownOpPrefix, req.Op)}
	}
}

// command builds the process for an exec request.
func command(ctx context.Context, req Request) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, req.Command[0], req.Command[1:]...) //nolint:gosec // running host-supplied commands is the agent's job
	cmd.Dir = req.Dir
	userEnv, err := setUser(cmd, req.User)
	if err != nil {
		return nil, err
	}
	cmd.Env = append(os.Environ(), userEnv...)
	if req.TTY {
		cmd.Env = append(cmd.Env, "TERM=xterm") // a default; the request's env wins below
	}
	for k, v := range req.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd, nil
}

// exitStatus maps the error of a finished command to the exit code and the
// error text a Response carries.
func exitStatus(cmd *exec.Cmd, err error) (code int, msg string) {
	var exitErr *exec.ExitError
	ran := cmd.ProcessState != nil
	switch {
	case err == nil,
		ran && (errors.Is(err, exec.ErrWaitDelay) ||
			errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		return cmd.ProcessState.ExitCode() & 0xff, ""
	case errors.As(err, &exitErr):
		if code = exitErr.ExitCode(); code < 0 { // killed by a signal
			code = 255
		}
		return code, ""
	default:
		return 127, err.Error()
	}
}

func runExec(ctx context.Context, req Request) Response {
	resp := Response{ID: req.ID}
	if len(req.Command) == 0 {
		resp.Error = "exec: empty command"
		return resp
	}
	var stdout, stderr bytes.Buffer
	cmd, err := command(ctx, req)
	if err != nil {
		resp.Error = err.Error()
		resp.ExitCode = 127
		return resp
	}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	resp.Stdout, resp.Stderr = stdout.Bytes(), stderr.Bytes()
	resp.ExitCode, resp.Error = exitStatus(cmd, err)
	return resp
}

// failed turns an error into the response of a request.
func failed(id uint64, err error) Response {
	if err != nil {
		return Response{ID: id, Error: err.Error()}
	}
	return Response{ID: id}
}

// frameWriter sends everything written to it as output frames of one stream.
// Write returns once the frames are on the wire, so a host that reads slowly
// slows the command down instead of growing a buffer. A failed send means the
// host is gone; it stops the command.
type frameWriter struct {
	id     uint64
	stream string
	send   func(Response) error
	stop   context.CancelFunc
}

func (w frameWriter) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > chunkSize {
			chunk = chunk[:chunkSize]
		}
		if err := w.send(Response{ID: w.id, Stream: w.stream, Data: chunk}); err != nil {
			w.stop()
			return n, err
		}
		n += len(chunk)
		p = p[len(chunk):]
	}
	return n, nil
}

// execStream is what the server keeps of a running OpExecStream request, so
// later cancel, stdin and resize requests with the same ID find it.
type execStream struct {
	cancel context.CancelFunc
	stdin  *stdinPump // nil unless the request announced stdin
	credit *credit    // the tunnel's output window; nil for a command

	received int64       // bytes of its input so far; only the request loop uses it
	lost     atomic.Bool // some of its input did not arrive

	mu     sync.Mutex
	resize func(rows, cols uint16) // set once the pseudo-terminal exists
}

// take passes on one frame of the host's input. A frame that does not end where
// the host says it does follows a loss, which ends the stream before the
// service sees bytes that do not belong together.
func (s *execStream) take(req Request) {
	s.received += int64(len(req.Data))
	if req.Offset != 0 && req.Offset != s.received {
		s.lost.Store(true)
		s.cancel()
		return
	}
	s.stdin.push(req.Data, req.EOF)
}

func (s *execStream) setResize(f func(rows, cols uint16)) {
	s.mu.Lock()
	s.resize = f
	s.mu.Unlock()
}

func (s *execStream) resizeTo(rows, cols uint16) {
	s.mu.Lock()
	f := s.resize
	s.mu.Unlock()
	if f != nil && rows > 0 && cols > 0 {
		f(rows, cols)
	}
}

// stdinPump hands the stdin frames of one command to its input, one chunk at a
// time. push never blocks, so a command that does not read its stdin cannot
// stall the request loop (and with it cancel and resize); the host's window
// (StdinWindow) bounds what can pile up.
type stdinPump struct {
	mu     sync.Mutex
	cond   *sync.Cond
	queue  [][]byte
	eof    bool
	closed bool
}

func newStdinPump() *stdinPump {
	p := &stdinPump{}
	p.cond = sync.NewCond(&p.mu)
	return p
}

func (p *stdinPump) push(data []byte, eof bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	if len(data) > 0 {
		p.queue = append(p.queue, data)
	}
	if eof {
		p.eof = true
	}
	p.cond.Signal()
}

// close stops run; chunks still queued are dropped.
func (p *stdinPump) close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.cond.Broadcast()
}

// next waits for the next chunk. more is false once there is none: the end
// marker came after the last one, or the pump was closed.
func (p *stdinPump) next() (chunk []byte, more bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.queue) == 0 && !p.eof && !p.closed {
		p.cond.Wait()
	}
	if p.closed || len(p.queue) == 0 {
		return nil, false
	}
	chunk = p.queue[0]
	p.queue = p.queue[1:]
	return chunk, true
}

// left says what is there once next has no more: chunks that were still queued
// when the pump was closed, or else whether the end marker had come.
func (p *stdinPump) left() (chunks, ended bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.queue) > 0, p.eof && len(p.queue) == 0
}

// run writes the queued chunks to w and calls ack with the size of each one
// once w took it. After the end marker and the last chunk it calls finish. A
// failing w (the command closed its stdin) makes run discard the rest, still
// acknowledging, so the host never stalls on a command that stopped reading.
func (p *stdinPump) run(w io.Writer, finish func(), ack func(int)) {
	broken := false
	for {
		chunk, more := p.next()
		if !more {
			if _, ended := p.left(); ended {
				finish()
			}
			return
		}
		if !broken {
			if _, err := w.Write(chunk); err != nil {
				broken = true
			}
		}
		ack(len(chunk))
	}
}

// runExecStream runs an OpExecStream request and sends its output as frames,
// ending with the Done frame. Cancelling the stream's context stops the
// command; the output it produced up to then has already been sent.
func runExecStream(ctx context.Context, st *execStream, req Request, send func(Response) error) {
	final := Response{ID: req.ID, Done: true}
	if len(req.Command) == 0 {
		final.Error = "exec: empty command"
		_ = send(final)
		return
	}
	cmd, err := command(ctx, req)
	if err != nil {
		final.Error, final.ExitCode = err.Error(), 127
		_ = send(final)
		return
	}
	ack := func(n int) { _ = send(Response{ID: req.ID, Ack: n}) }
	stdout := frameWriter{id: req.ID, stream: StreamStdout, send: send, stop: st.cancel}
	if req.TTY {
		final.ExitCode, final.Error = runOnTerminal(ctx, cmd, st, req, stdout, ack)
		_ = send(final)
		return
	}
	stopOnCancel(cmd)
	cmd.Stdout = stdout
	cmd.Stderr = frameWriter{id: req.ID, stream: StreamStderr, send: send, stop: st.cancel}
	if st.stdin != nil {
		in, err := cmd.StdinPipe()
		if err != nil {
			final.Error, final.ExitCode = err.Error(), 127
			_ = send(final)
			return
		}
		defer st.stdin.close()
		go st.stdin.run(in, func() { _ = in.Close() }, ack)
	}
	final.ExitCode, final.Error = exitStatus(cmd, cmd.Run())
	_ = send(final)
}

// isUnknownOp reports whether an agent error says the op is not supported.
func isUnknownOp(msg string) bool { return strings.HasPrefix(msg, errUnknownOpPrefix) }
