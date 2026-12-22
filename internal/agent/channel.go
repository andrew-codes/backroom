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
// every watchPing, and ends the wait once watchSilent pings in a row brought
// nothing back (see channel.watch). Five minutes is longer than connect waits
// because ending this wait by mistake loses a running build, and longer than
// the four minutes a 192 KiB get chunk took over the slowest console measured,
// which a broker's client sees only as one whole line.
const (
	watchPing   = 15 * time.Second
	watchSilent = 20
)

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
		line, err := ch.br.ReadBytes('\n')
		if err != nil {
			return Response{}, err
		}
		answer := DropStale(line)
		if n := len(line) - len(answer); n > 0 {
			connDebugf(ch.conn, "skipped %dB of an earlier answer in front of a line", n)
		}
		var resp Response
		if json.Unmarshal(answer, &resp) == nil {
			return resp, nil
		}
		connDebugf(ch.conn, "ignored a line of %dB (noise)", len(answer))
	}
}

// answerTo returns the next answer to request id. It fails with ErrAnswerLost
// once that answer will not come: see watch.
func (ch *channel) answerTo(ctx context.Context, id uint64) (Response, error) {
	for {
		resp, err := ch.read()
		switch {
		case err != nil:
			return Response{}, ch.failure(ctx, err)
		case resp.ID == id:
			return resp, nil
		case resp.Unknown == id:
			connDebugf(ch.conn, "the agent does not hold request id=%d", id)
			if err := ctx.Err(); err != nil {
				return Response{}, err
			}
			return Response{}, fmt.Errorf("%w: the agent does not know the request, so the guest or its agent restarted, or the request or its answer was lost on the way; the guest may have run it", ErrAnswerLost)
		}
		connDebugf(ch.conn, "ignored an answer to id=%d (another request's)", resp.ID)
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
		return silenceError()
	}
	return ctxOr(ctx, err)
}

// silenceError is the error of a channel that the watch closed because nothing
// came back (see watchFor).
func silenceError() error {
	return fmt.Errorf("%w: nothing came back in %s, so the guest or its agent may have stopped; the guest may still be running the request", ErrAnswerLost, watchSilent*watchPing)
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
// Each time the channel was quiet for a whole watchPing it sends a ping that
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
		tick := time.NewTicker(watchPing)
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
			if unanswered > 0 && paused != nil && isPaused(ctx, paused) {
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

func isPaused(ctx context.Context, paused func(context.Context) bool) bool {
	ctx, cancel := context.WithTimeout(ctx, watchPing)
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
