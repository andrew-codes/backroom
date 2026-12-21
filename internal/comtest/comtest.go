// Package comtest has a stand-in for the COM port of a Windows guest, for tests
// of what reaches the guest's agent. Only tests import it.
package comtest

import (
	"io"
	"sync"
	"time"
)

// receiveBuffer is what serial.sys keeps for a reader (decision 0046).
const receiveBuffer = 4096

// quiet is how long the host has to stop writing before the guest reads. A
// guest on a busy host runs that far behind: what the host sends without
// waiting is all in the port before the agent gets to it.
const quiet = 200 * time.Microsecond

// Port is the line between a host and COM1 of a guest. Like the real one it
// takes every byte the host writes, and drops what does not fit the receive
// buffer, without a word to either side.
type Port struct {
	mu      sync.Mutex
	changed *sync.Cond
	unread  []byte
	writes  int
	dropped int
	opened  int  // which opening of the port by the guest is the current one
	closed  bool // the host hung up

	toHost *io.PipeReader
	guest  *io.PipeWriter
}

// New returns a port that nothing in the guest has open yet.
func New() *Port {
	p := &Port{}
	p.changed = sync.NewCond(&p.mu)
	p.toHost, p.guest = io.Pipe()
	return p
}

// Dropped is how many bytes the guest never got.
func (p *Port) Dropped() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dropped
}

// Read returns what the guest sent. With Write and Close it is the host's end.
func (p *Port) Read(b []byte) (int, error) { return p.toHost.Read(b) }

// Write sends b to the guest. It never fails for lack of room.
func (p *Port) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0, io.ErrClosedPipe
	}
	fits := min(len(b), receiveBuffer-len(p.unread))
	p.unread = append(p.unread, b[:fits]...)
	p.dropped += len(b) - fits
	p.writes++
	p.changed.Broadcast()
	return len(b), nil
}

// Close hangs up the host's end, which also ends the guest's.
func (p *Port) Close() error {
	p.mu.Lock()
	p.closed = true
	p.changed.Broadcast()
	p.mu.Unlock()
	return p.toHost.Close()
}

// Open returns the guest's end for an agent to serve. It ends the one opened
// before, as when the agent restarts, and loses what that one had not read.
func (p *Port) Open() io.ReadWriter {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.opened++
	p.unread = nil
	p.changed.Broadcast()
	return &guestEnd{port: p, opening: p.opened}
}

type guestEnd struct {
	port    *Port
	opening int
}

// over reports whether this end was replaced or hung up; the caller holds mu.
func (g *guestEnd) over() bool { return g.port.closed || g.port.opened != g.opening }

func (g *guestEnd) Read(b []byte) (int, error) {
	p := g.port
	p.mu.Lock()
	defer p.mu.Unlock()
	for seen := -1; seen != p.writes; {
		for len(p.unread) == 0 && !g.over() {
			p.changed.Wait()
		}
		if g.over() {
			return 0, io.EOF
		}
		seen = p.writes
		p.mu.Unlock()
		time.Sleep(quiet)
		p.mu.Lock()
	}
	if g.over() {
		return 0, io.EOF
	}
	n := copy(b, p.unread)
	p.unread = p.unread[n:]
	return n, nil
}

func (g *guestEnd) Write(b []byte) (int, error) {
	g.port.mu.Lock()
	over := g.over()
	g.port.mu.Unlock()
	if over {
		return 0, io.ErrClosedPipe
	}
	return g.port.guest.Write(b)
}
