package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// While the agent holds a request and nothing comes back, the client pings it
// every Client.PingEvery, and ends the wait once watchSilent pings in a row
// brought nothing back (see channel.watch). At DefaultPing that is five minutes:
// longer than connect waits, because ending this wait by mistake loses a running
// build, and longer than the four minutes a 192 KiB get chunk took over the
// slowest console measured, which a broker's client sees only as one whole line.
const (
	watchPing   = DefaultPing
	watchSilent = 20
)

// DefaultPing is Client.PingEvery when that is zero (decision 0060).
const DefaultPing = 15 * time.Second

// ErrAnswerLost is the error of a request that was sent and whose answer will
// not come. Unlike with ErrUnanswered, the guest may have run it.
var ErrAnswerLost = errors.New("lost the guest agent's answer")

// answerStart is how every encoded Response begins.
var answerStart = []byte(`{"id":`)

// DropStale returns line without the piece of an earlier answer in front of the
// answer it ends with. A client that leaves while the guest is still answering
// leaves such a piece in the serial console, cut anywhere and without its
// newline, and the next client reads the agent's next answer on the same line.
//
// The last answerStart in a line is where its answer begins: ID is Response's
// first field and always written, and inside a string JSON escapes the quote
// after the brace.
func DropStale(line []byte) []byte {
	if i := bytes.LastIndex(line, answerStart); i > 0 {
		return line[i:]
	}
	return line
}

// channel is a connection on which an agent has answered a ping.
type channel struct {
	pingEvery time.Duration // Client.PingEvery

	conn  io.ReadWriteCloser
	br    *bufio.Reader
	heard *lastRead
	wmu   sync.Mutex // one line at a time

	// delivering is set while the client hands output to its own caller and so
	// reads nothing: quiet that says nothing about the agent.
	delivering atomic.Bool
	silent     atomic.Bool // the watch closed conn
}

// write sends one request line.
func (ch *channel) write(r Request) error {
	line, err := requestLine(r)
	if err != nil {
		return err
	}
	ch.wmu.Lock()
	defer ch.wmu.Unlock()
	return ch.writeLine(r, line)
}

// writeLine sends an encoded request; the caller holds wmu.
func (ch *channel) writeLine(r Request, line []byte) error {
	switch r.Op {
	case OpStdin, OpTunnelData, OpTunnelAck: // a line per chunk would drown the rest
	default:
		connDebugf(ch.conn, "request id=%d op=%s bytes=%d", r.ID, r.Op, len(line))
	}
	_, err := ch.conn.Write(line)
	return err
}

// requestLine encodes r as one line of the channel. The leading newline ends
// any partial line left in the guest's buffer.
func requestLine(r Request) ([]byte, error) {
	data, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	return append(append([]byte{'\n'}, data...), '\n'), nil
}

// read returns the next answer, whatever request it belongs to, and skips lines
// that are none.
func (ch *channel) read() (Response, error) {
	for {
		l, err := ch.next()
		if err != nil || l.bad == nil {
			return l.resp, err
		}
		connDebugf(ch.conn, "ignored a line of %dB (noise)", len(l.answer))
	}
}

// answerLine is one line read from the channel.
type answerLine struct {
	text   []byte   // the whole line
	answer []byte   // text without a piece of an earlier answer in front
	resp   Response // what answer holds, when bad is nil
	bad    error    // why answer does not parse
}

// next reads the next line.
func (ch *channel) next() (answerLine, error) {
	text, err := ch.br.ReadBytes('\n')
	if err != nil {
		return answerLine{}, err
	}
	l := answerLine{text: text, answer: DropStale(text)}
	if n := len(text) - len(l.answer); n > 0 {
		connDebugf(ch.conn, "skipped %dB of an earlier answer in front of a line", n)
	}
	l.bad = json.Unmarshal(l.answer, &l.resp)
	return l, nil
}

// answerTo returns the next answer to request id. It fails with ErrAnswerLost
// once that answer will not come: see watch.
func (ch *channel) answerTo(ctx context.Context, id uint64) (Response, error) {
	return ch.answerOf(ctx, id, nil)
}

// errDamaged marks an answer that reached the host damaged, and so will not
// come whole: a Linux guest on Hyper-V loses runs of the bytes it sends over
// COM1 (decision 0070). An error that wraps it wraps ErrAnswerLost too.
var errDamaged = errors.New("it arrived damaged")

// onlyAnswerTo is answerTo for req, a request with one answer. It also fails,
// with an error that wraps errDamaged, once that answer arrived damaged:
//   - A line holds its opening, {"id":<id>, but does not end with it whole.
//     The line does not parse, or a later answer ends it because the newline
//     was lost.
//   - req is a get, and an answer with a chunk comes with another ID: the
//     channel lost bytes of the ID, or of the ID and what follows it. The late
//     answer to a get an earlier client left looks the same, and asking again
//     only costs time.
//   - The agent says it no longer holds req after a line that does not parse
//     came. That is how an answer looks whose opening was lost.
//
// A stream's frames all have the request's ID, so answerTo cannot tell a
// damaged frame by its opening from a whole one behind it.
func (ch *channel) onlyAnswerTo(ctx context.Context, req Request) (Response, error) {
	return ch.answerOf(ctx, req.ID, &req)
}

// answerOf is answerTo, and onlyAnswerTo for one when it is set.
func (ch *channel) answerOf(ctx context.Context, id uint64, one *Request) (Response, error) {
	var opening []byte
	if one != nil {
		opening = fmt.Appendf(nil, `{"id":%d,`, id)
	}
	var noise answerLine // the last line since the request that did not parse
	for {
		l, err := ch.next()
		switch {
		case err != nil:
			return Response{}, ch.failure(ctx, err)
		case l.bad == nil && l.resp.ID == id:
			return l.resp, nil
		case opening != nil && bytes.Contains(l.text, opening):
			connDebugf(ch.conn, "the answer to id=%d arrived damaged in a line of %dB", id, len(l.text))
			if l.bad != nil {
				return Response{}, fmt.Errorf("%w: %w: %d bytes that do not parse (%w)", ErrAnswerLost, errDamaged, len(l.text), l.bad)
			}
			return Response{}, fmt.Errorf("%w: %w: %d bytes that end with the answer to another request", ErrAnswerLost, errDamaged, len(l.text))
		case l.bad != nil:
			noise = l
			connDebugf(ch.conn, "ignored a line of %dB (noise)", len(l.answer))
			continue
		case one != nil && one.Op == OpGet && (l.resp.Data != nil || l.resp.Done || l.resp.Sum != ""):
			connDebugf(ch.conn, "the answer to get id=%d arrived damaged, as one to id=%d", id, l.resp.ID)
			return Response{}, fmt.Errorf("%w: %w: a chunk came with ID %d where the request's is %d", ErrAnswerLost, errDamaged, l.resp.ID, id)
		case l.resp.Unknown == id:
			connDebugf(ch.conn, "the agent does not hold request id=%d", id)
			if err := ctx.Err(); err != nil {
				return Response{}, err
			}
			if one != nil && noise.bad != nil {
				return Response{}, fmt.Errorf("%w: %w: the agent sent it, and %d bytes that do not parse came (%w)", ErrAnswerLost, errDamaged, len(noise.text), noise.bad)
			}
			return Response{}, fmt.Errorf("%w: the agent does not know the request, so the guest or its agent restarted, or the request or its answer was lost on the way; the guest may have run it", ErrAnswerLost)
		}
		connDebugf(ch.conn, "ignored an answer to id=%d (another request's)", l.resp.ID)
	}
}

// deliver runs f, which hands output to the client's caller and may block for
// as long as that caller likes.
func (ch *channel) deliver(f func() error) error {
	ch.delivering.Store(true)
	defer func() {
		ch.heard.touch() // the quiet starts over once the client reads again
		ch.delivering.Store(false)
	}()
	return f()
}

// failure words the error of a read or write on the channel.
func (ch *channel) failure(ctx context.Context, err error) error {
	if ctx.Err() == nil && ch.silent.Load() {
		return ch.silenceError()
	}
	return ctxOr(ctx, err)
}

// silenceError is the error of a channel that the watch closed because nothing
// came back (see watchFor).
func (ch *channel) silenceError() error {
	return fmt.Errorf("%w: nothing came back in %s, so the guest or its agent may have stopped; the guest may still be running the request", ErrAnswerLost, watchSilent*ch.every())
}

// watch makes sure that waiting for the answer to request id ends, however long
// a command runs: it starts before the request is written and runs until stop
// is called. See watchFor.
func (ch *channel) watch(ctx context.Context, id uint64, paused func(context.Context) bool) (stop func()) {
	return ch.watchFor(ctx, id, func() (int64, bool) { return 0, true }, paused)
}

// watchFor makes sure that waiting for what the agent owes request id ends.
// awaited says whether the agent owes anything now, and how many bytes of the
// request's stream it should have received (see Request.Of).
//
// Each time the channel was quiet for a whole ping interval it sends a ping that
// names the request. An agent that restarted, or lost the request, its data or
// its answer, says so, which ends the wait in whoever reads the answers. An
// agent built before Request.Of just answers, so with it only silence ends the
// wait.
//
// Once watchSilent pings in a row brought no byte back it closes the
// connection, which also ends a write the guest does not take. Pings are
// counted rather than time, so a host that slept does not count the sleep.
// While paused reports that the VM is paused no ping counts and none is sent;
// it is only asked when a ping went unanswered, since asking can cost a
// PowerShell start.
func (ch *channel) watchFor(ctx context.Context, id uint64, awaited func() (offset int64, ok bool), paused func(context.Context) bool) (stop func()) {
	ctx, stop = context.WithCancel(context.WithoutCancel(ctx))
	last := ch.heard.at()
	go func() {
		tick := time.NewTicker(ch.every())
		defer tick.Stop()
		for unanswered := 0; ; {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			offset, waiting := awaited()
			if now := ch.heard.at(); now != last || !waiting || ch.delivering.Load() {
				last, unanswered = now, 0
				continue
			}
			if unanswered > 0 && paused != nil && isPaused(ctx, paused, ch.every()) {
				continue
			}
			if unanswered >= watchSilent {
				if ctx.Err() == nil {
					connDebugf(ch.conn, "%d pings brought nothing back: closing the connection", unanswered)
					ch.silent.Store(true)
					_ = ch.conn.Close()
				}
				return
			}
			unanswered++
			ch.pingAbout(id, offset)
		}
	}()
	return stop
}

func (ch *channel) every() time.Duration {
	if ch.pingEvery > 0 {
		return ch.pingEvery
	}
	return watchPing
}

func isPaused(ctx context.Context, paused func(context.Context) bool, limit time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return paused(ctx)
}

// pingAbout asks the agent whether it still holds request id, and got the first
// offset bytes of its stream. It never blocks: a write to a guest that
// takes no bytes does not return, and the watch must go on to end the wait. With
// another write under way it sends nothing.
func (ch *channel) pingAbout(id uint64, offset int64) {
	ping := Request{Op: OpPing, Of: id, Offset: offset}
	var err error
	if ping.ID, err = newID(); err != nil {
		return
	}
	line, err := requestLine(ping)
	if err != nil || !ch.wmu.TryLock() {
		return
	}
	go func() {
		defer ch.wmu.Unlock()
		_ = ch.writeLine(ping, line) // a failed write shows as the read failing
	}()
}
