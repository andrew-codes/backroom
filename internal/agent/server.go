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
	"sort"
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
		ran && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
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

// runExec runs an OpExec request and answers with all of its output at once.
//
// It takes the output as runExecStream does (runPiped), so a process the
// command left behind cannot hold the answer back for as long as it lives, and
// an answer the agent had to cut says so in its Error (decision 0083).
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
	resp.ExitCode, resp.Error = runPiped(cmd, &stdout, &stderr)
	resp.Stdout, resp.Stderr = stdout.Bytes(), stderr.Bytes()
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
//
// Each frame carries the CRC-32C of its data, and sent counts the bytes sent
// for the final frame. A Linux guest's COM1 under Hyper-V loses runs of the
// bytes it sends, and with these the host tells a frame lost or damaged on the
// way (decision 0071).
type frameWriter struct {
	id     uint64
	stream string
	send   func(Response) error
	stop   context.CancelFunc
	sent   int64
}

func (w *frameWriter) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > chunkSize {
			chunk = chunk[:chunkSize]
		}
		if err := w.send(Response{ID: w.id, Stream: w.stream, Data: chunk, Sum: chunkSum(chunk)}); err != nil {
			w.stop()
			return n, err
		}
		w.sent += int64(len(chunk))
		n += len(chunk)
		p = p[len(chunk):]
	}
	return n, nil
}

// seal finishes the final frame of a stream: Sent says how many bytes each
// output sent, and Sum covers the exit code, the error and Sent (doneSum), so
// the host can tell a final frame the line damaged into another one that
// parses. A stream with no output frame has no entry in Sent.
func seal(final Response, outs ...*frameWriter) Response {
	for _, w := range outs {
		if w.sent == 0 {
			continue
		}
		if final.Sent == nil {
			final.Sent = map[string]int64{}
		}
		final.Sent[w.stream] = w.sent
	}
	final.Sum = doneSum(final)
	return final
}

// doneSum is the CRC-32C of what a stream's final frame says: its exit code,
// its error and, by stream name in order, the bytes each output sent.
func doneSum(final Response) string {
	b := fmt.Appendf(nil, "%d\n%s\n", final.ExitCode, final.Error)
	names := make([]string, 0, len(final.Sent))
	for name := range final.Sent {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		b = fmt.Appendf(b, "%s=%d\n", name, final.Sent[name])
	}
	return chunkSum(b)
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
//
// The Done frame comes after every byte the command wrote before it exited,
// however long sending them takes (see copyOutput). When the agent had to stop
// reading output that was still coming, the frame's Error says so.
func runExecStream(ctx context.Context, st *execStream, req Request, send func(Response) error) {
	final := Response{ID: req.ID, Done: true}
	stdout := &frameWriter{id: req.ID, stream: StreamStdout, send: send, stop: st.cancel}
	stderr := &frameWriter{id: req.ID, stream: StreamStderr, send: send, stop: st.cancel}
	defer func() { _ = send(seal(final, stdout, stderr)) }()
	if len(req.Command) == 0 {
		final.Error = "exec: empty command"
		return
	}
	cmd, err := command(ctx, req)
	if err != nil {
		final.Error, final.ExitCode = err.Error(), 127
		return
	}
	ack := func(n int) { _ = send(Response{ID: req.ID, Ack: n}) }
	if req.TTY {
		final.ExitCode, final.Error = runOnTerminal(ctx, cmd, st, req, stdout, ack)
		return
	}
	if st.stdin != nil {
		in, err := cmd.StdinPipe()
		if err != nil {
			final.Error, final.ExitCode = err.Error(), 127
			return
		}
		defer st.stdin.close()
		go st.stdin.run(in, func() { _ = in.Close() }, ack)
	}
	final.ExitCode, final.Error = runPiped(cmd, stdout, stderr)
}

// runPiped runs cmd in a process group of its own (ownGroup), with its stdout and
// stderr on pipes of the agent's own, and copies them to stdout and stderr with
// copyOutput. It returns the exit code and error text of the final answer once
// the command has exited and both copies have ended.
//
// The pipes are the agent's, not the ones exec.Cmd makes for a writer, because
// exec.Cmd bounds its copy with WaitDelay from the exit on, which counts the
// time spent sending, so on a slow console it cuts the output (decision 0071).
func runPiped(cmd *exec.Cmd, stdout, stderr io.Writer) (int, string) {
	ownGroup(cmd)
	type output struct {
		r, w *os.File
		dst  io.Writer
	}
	outs := []*output{{dst: stdout}, {dst: stderr}}
	for _, o := range outs {
		var err error
		if o.r, o.w, err = os.Pipe(); err != nil {
			for _, o := range outs {
				closeFiles(o.r, o.w)
			}
			return 127, err.Error()
		}
	}
	cmd.Stdout, cmd.Stderr = outs[0].w, outs[1].w
	err := cmd.Start()
	for _, o := range outs {
		closeFiles(o.w) // the command has its own copy
	}
	if err != nil {
		for _, o := range outs {
			closeFiles(o.r)
		}
		return exitStatus(cmd, err)
	}
	exited := make(chan struct{})
	cuts := make(chan bool, len(outs))
	for _, o := range outs {
		go func() {
			cut, _ := copyOutput(o.dst, o.r, func() { closeFiles(o.r) }, exited)
			cuts <- cut
		}()
	}
	code, msg := exitStatus(cmd, cmd.Wait())
	close(exited)
	cut := false
	for range outs {
		cut = <-cuts || cut
	}
	if cut && msg == "" {
		msg = outputCut
	}
	return code, msg
}

// closeFiles closes each file that is not nil.
func closeFiles(files ...*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

// isUnknownOp reports whether an agent error says the op is not supported.
func isUnknownOp(msg string) bool { return strings.HasPrefix(msg, errUnknownOpPrefix) }
