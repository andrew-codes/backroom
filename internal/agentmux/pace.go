package agentmux

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
)

// askAgain is how long a paced write waits for the answer to its ping before it
// sends another. A ping is only lost with everything before it, when the guest
// or its agent restarts. Otherwise the answer waits behind what the guest is
// sending, which can take minutes over a COM port, and a ping every few seconds
// would add to that.
const askAgain = agent.DefaultPing

// errDiscarded is the error of a write to a connection the broker has let go.
var errDiscarded = errors.New("the console closed")

// upstream is one connection to the guest agent.
type upstream struct {
	conn io.ReadWriteCloser
	wmu  sync.Mutex // one line at a time, held while the line waits for room
	pace *pace      // nil when the guest's receive buffer has no limit

	askAgain time.Duration

	gone    context.Context //nolint:containedctx // the connection's life, not a call's
	discard context.CancelFunc
}

// newUpstream wraps conn. With a limit it keeps the bytes the guest has not read
// under it: see pace.
func newUpstream(conn io.ReadWriteCloser, limit int) *upstream {
	u := &upstream{conn: conn, askAgain: askAgain}
	u.gone, u.discard = context.WithCancel(context.Background())
	if limit > 0 {
		u.pace = &pace{limit: int64(limit), asked: map[uint64]int64{}, streams: map[uint64]*sentData{}, moved: make(chan struct{}, 1)}
	}
	return u
}

func (u *upstream) close() {
	u.discard()
	_ = u.conn.Close()
}

// write sends one line of a client, once the guest has room for it.
func (u *upstream) write(h header, line []byte) error {
	u.wmu.Lock()
	defer u.wmu.Unlock()
	// The leading newline ends any partial line left in the guest's buffer.
	buf := append(append([]byte{'\n'}, line...), '\n')
	if u.pace != nil {
		if err := u.waitForRoom(len(buf)); err != nil {
			return err
		}
		u.pace.wrote(h, len(buf))
	}
	_, err := u.conn.Write(buf)
	return err
}

// waitForRoom returns once n more bytes fit the guest's receive buffer. When
// the answers on their way do not make the room, a ping does: its answer proves
// that the agent has read everything before it. The caller holds wmu, so the
// ping is the last line written and its answer always makes the room.
func (u *upstream) waitForRoom(n int) error {
	for !u.pace.fits(n) {
		id, err := newID()
		if err != nil {
			return err
		}
		ping, err := json.Marshal(agent.Request{ID: id, Op: agent.OpPing})
		if err != nil {
			return err
		}
		// This ping goes out without waiting for room itself. If it does not fit,
		// it is what the port drops, being last, and the next one replaces it.
		ping = append(append([]byte{'\n'}, ping...), '\n')
		u.pace.wrote(header{ID: id, Op: agent.OpPing}, len(ping))
		if _, err := u.conn.Write(ping); err != nil {
			return err
		}
		again := time.NewTimer(u.askAgain)
		for waiting := true; waiting && !u.pace.fits(n); {
			select {
			case <-u.pace.moved:
			case <-again.C:
				waiting = false
			case <-u.gone.Done():
				again.Stop()
				return errDiscarded
			}
		}
		again.Stop()
	}
	return nil
}

// pace counts the bytes written to the guest that nothing yet proves it has
// read, so that they never outgrow its receive buffer.
//
// The COM port of a Windows guest silently drops what does not fit that buffer,
// whichever clients the bytes came from, and the port says nothing about how
// full it is. The agent reads its lines in order, though, so an answer to one
// line proves that it has read that line and every one before it. Positions
// below count the bytes written since the connection opened.
type pace struct {
	limit int64

	mu      sync.Mutex
	end     int64            // where the last line written ends
	read    int64            // up to where the agent has proven to have read
	asked   map[uint64]int64 // where a request's line ends, by request ID
	streams map[uint64]*sentData
	moved   chan struct{} // holds a value once read has grown
}

// sentData is the data one stream (an exec's stdin, a tunnel) has sent. The
// agent acknowledges it by the byte, not by the line.
type sentData struct {
	sent, acked int64
	lines       []dataLine
}

// dataLine is a line of a stream: the stream's bytes up to and with this line,
// and where the line ends.
type dataLine struct{ upTo, end int64 }

// fits reports whether n more bytes can go out. A line over the limit goes out
// alone, as every line did without pacing.
func (p *pace) fits(n int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.read == p.end || p.end-p.read+int64(n) <= p.limit
}

// wrote counts a line of n bytes. It runs before the line goes out, because the
// answer can come back before the write returns.
func (p *pace) wrote(h header, n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.end += int64(n)
	if !isFollowUp(h.Op) {
		p.asked[h.ID] = p.end
		return
	}
	if len(h.Data) == 0 {
		return // it has no answer; one to a later line covers it
	}
	s := p.streams[h.ID]
	if s == nil {
		s = &sentData{}
		p.streams[h.ID] = s
	}
	s.sent += int64(len(h.Data))
	s.lines = append(s.lines, dataLine{upTo: s.sent, end: p.end})
}

// heard takes the proof out of one answer line.
func (p *pace) heard(h header) {
	p.mu.Lock()
	defer p.mu.Unlock()
	end, wasAsked := p.asked[h.ID]
	if wasAsked {
		delete(p.asked, h.ID)
	}
	if s := p.streams[h.ID]; s != nil {
		s.acked += int64(h.Ack)
		for len(s.lines) > 0 && s.lines[0].upTo <= s.acked {
			end = max(end, s.lines[0].end)
			s.lines = s.lines[1:]
		}
		if h.Done {
			delete(p.streams, h.ID)
		}
	}
	if end <= p.read {
		return
	}
	p.read = end
	for id, at := range p.asked {
		if at <= end {
			delete(p.asked, id) // its answer proves nothing new
		}
	}
	select {
	case p.moved <- struct{}{}:
	default:
	}
}

// forget drops the stream of a client that left.
func (p *pace) forget(id uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.streams, id)
}

func newID() (uint64, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint64(b[:]), nil
}
