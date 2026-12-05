package agent

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// This file holds the two diagnostic channels of the guest control channel.
//
// The guest agent traces to a logger its main installs with SetTrace: which
// request lines arrive, which frames go back, and how the serial port's reads
// and writes complete. The host traces to stderr when BACKROOM_DEBUG_AGENT is
// set: each dial, request, read, write and close of the connection to the
// agent. Both name a request by its op and id only. Neither ever carries
// environment variables, stdin, Data bytes, command lines, command output or
// the error text of a command, which can hold secrets.

// DebugEnv is the environment variable that turns on the host's trace of its
// connections to the guest agent. Any value but "", "0" and "false" enables it.
const DebugEnv = "BACKROOM_DEBUG_AGENT"

var (
	traceMu   sync.RWMutex
	traceSink func(format string, args ...any)
)

// SetTrace installs the logger that receives the agent's request-level trace
// lines. A nil f turns the trace off, which is the default: Serve then logs
// nothing.
func SetTrace(f func(format string, args ...any)) {
	traceMu.Lock()
	traceSink = f
	traceMu.Unlock()
}

func tracing() bool {
	traceMu.RLock()
	defer traceMu.RUnlock()
	return traceSink != nil
}

func tracef(format string, args ...any) {
	traceMu.RLock()
	f := traceSink
	traceMu.RUnlock()
	if f != nil {
		f(format, args...)
	}
}

// DebugEnabled reports whether the host side trace is on (see DebugEnv).
func DebugEnabled() bool {
	switch strings.ToLower(os.Getenv(DebugEnv)) {
	case "", "0", "false":
		return false
	}
	return true
}

var (
	debugMu  sync.Mutex
	debugOut io.Writer = os.Stderr
)

// Debugf writes one timestamped line to stderr when DebugEnv is set, and
// nothing otherwise. The host side of every layer between `backroom exec` and
// the guest agent (Client, the Hyper-V pipe) traces through it.
func Debugf(format string, args ...any) {
	if !DebugEnabled() {
		return
	}
	debugMu.Lock()
	defer debugMu.Unlock()
	_, _ = fmt.Fprintf(debugOut, "%s backroom-debug: %s\n", time.Now().Format(TraceTime), fmt.Sprintf(format, args...))
}

// TraceTime is the timestamp layout of both traces, with milliseconds so a
// line of the host's trace can be lined up with one of the agent's log. The
// agent's main stamps its own log lines with it.
const TraceTime = "2006-01-02T15:04:05.000Z07:00"

var connSeq atomic.Uint64

// debugConn is a connection to the guest agent that traces its byte-level
// traffic: how many bytes each read and write moved, how long it took, and the
// error that ended it. It never looks at the bytes.
type debugConn struct {
	io.ReadWriteCloser
	label string
	start time.Time

	mu                    sync.Mutex
	reads, writes         int
	readBytes, wroteBytes int
}

// wrapDebug returns conn itself while the host trace is off.
func wrapDebug(conn io.ReadWriteCloser) io.ReadWriteCloser {
	if !DebugEnabled() {
		return conn
	}
	dc := &debugConn{ReadWriteCloser: conn, label: fmt.Sprintf("conn#%d", connSeq.Add(1)), start: time.Now()}
	Debugf("%s dial ok", dc.label)
	return dc
}

func (c *debugConn) Read(b []byte) (int, error) {
	start := time.Now()
	n, err := c.ReadWriteCloser.Read(b)
	c.mu.Lock()
	c.reads++
	c.readBytes += n
	c.mu.Unlock()
	Debugf("%s read want=%d got=%d err=%v took=%s", c.label, len(b), n, err, time.Since(start).Round(time.Millisecond))
	return n, err
}

func (c *debugConn) Write(b []byte) (int, error) {
	start := time.Now()
	n, err := c.ReadWriteCloser.Write(b)
	c.mu.Lock()
	c.writes++
	c.wroteBytes += n
	c.mu.Unlock()
	Debugf("%s write bytes=%d wrote=%d err=%v took=%s", c.label, len(b), n, err, time.Since(start).Round(time.Millisecond))
	return n, err
}

func (c *debugConn) Close() error {
	err := c.ReadWriteCloser.Close()
	c.mu.Lock()
	reads, readBytes, writes, wrote := c.reads, c.readBytes, c.writes, c.wroteBytes
	c.mu.Unlock()
	Debugf("%s close err=%v open=%s reads=%d/%dB writes=%d/%dB", c.label, err,
		time.Since(c.start).Round(time.Millisecond), reads, readBytes, writes, wrote)
	return err
}

// connDebugf traces one line about a connection, prefixed with its label. It
// does nothing for a connection that is not traced.
func connDebugf(conn io.Closer, format string, args ...any) {
	if dc, ok := conn.(*debugConn); ok {
		Debugf("%s %s", dc.label, fmt.Sprintf(format, args...))
	}
}

// Bounds that keep the agent's trace short: a long stream of output frames
// must not turn into a long log.
const (
	// droppedTraceLimit is how many lines that are not requests are traced one
	// by one; later ones are only counted.
	droppedTraceLimit = 5
	// streamFrameTraceLimit is how many output and ack frames of one request are
	// traced one by one; later ones are summed into its final frame.
	streamFrameTraceLimit = 4
	// slowWrite is how long a frame may take to write before it is traced
	// whatever else is true: a write that waits for the host is the symptom of
	// a reply that never arrives.
	slowWrite = time.Second
)

// frameTrace traces the frames Serve writes. A frame that answers a request
// alone, a final frame, and any frame that failed, was cut short or was slow
// are traced in full; the output and ack frames of a stream are traced for
// the first few, then counted into the final frame's line. It names a frame by
// its id, kind and sizes, never by its content.
type frameTrace struct {
	sid     uint64
	mu      sync.Mutex
	streams map[uint64]*frameTotal
}

type frameTotal struct{ frames, bytes int }

func newFrameTrace(sid uint64) *frameTrace {
	return &frameTrace{sid: sid, streams: map[uint64]*frameTotal{}}
}

// note records one frame of size bytes, of which wrote reached the port.
func (t *frameTrace) note(resp Response, size, wrote int, err error, took time.Duration) {
	if !tracing() {
		return
	}
	streaming := resp.Stream != "" || resp.Ack > 0
	t.mu.Lock()
	tot := t.streams[resp.ID]
	if tot == nil {
		tot = &frameTotal{}
		t.streams[resp.ID] = tot
	}
	tot.frames++
	tot.bytes += wrote
	frames, total := tot.frames, tot.bytes
	if !streaming {
		delete(t.streams, resp.ID)
	}
	t.mu.Unlock()

	if streaming && frames > streamFrameTraceLimit && err == nil && took < slowWrite {
		return
	}
	tracef("serve#%d: resp id=%d %s size=%dB wrote=%dB took=%s err=%v frames=%d total=%dB",
		t.sid, resp.ID, frameKind(resp), size, wrote, took.Round(time.Millisecond), err, frames, total)
}

// frameKind describes a response without its content.
func frameKind(r Response) string {
	var kind string
	switch {
	case r.Stream != "":
		kind = "stream=" + r.Stream
	case r.Ack > 0:
		kind = "ack"
	case r.Done:
		kind = "done"
	default:
		kind = "reply"
	}
	if r.Stream == "" && r.Ack == 0 {
		kind += fmt.Sprintf(" exit=%d", r.ExitCode)
		if r.Error != "" {
			kind += " error=set" // the text may name a command
		}
	}
	return kind
}

// requestTrace keeps the trace of the request lines short. A request is traced
// every time, except the data frames of a stream (stdin, tunnel data and
// acks), which arrive by the hundred: those are traced for the first few of
// each request id.
type requestTrace struct{ seen map[uint64]int }

func newRequestTrace() *requestTrace { return &requestTrace{seen: map[uint64]int{}} }

// maxTracedStreams bounds the ids requestTrace remembers.
const maxTracedStreams = 256

// traced reports whether to trace req. Serve's request loop is its only
// caller, so it needs no lock.
func (t *requestTrace) traced(req Request) bool {
	switch req.Op {
	case OpStdin, OpTunnelData, OpTunnelAck:
	default:
		return true
	}
	if len(t.seen) >= maxTracedStreams {
		clear(t.seen)
	}
	t.seen[req.ID]++
	return t.seen[req.ID] <= streamFrameTraceLimit
}
