package comtest

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"
)

const (
	// uartFIFO is what a 16550 keeps for a guest that does not read.
	uartFIFO = 16
	// socketBuffer is what the host keeps of what a client sent and VMware did
	// not read yet: macOS's default for a unix socket, the smallest of the hosts.
	socketBuffer = 8192
	// relisten is how long VMware takes to listen again after a client left.
	relisten = 20 * time.Millisecond
)

// VMware is the serial port of a guest on VMware as its host sees it, with
// serial0.tryNoRxLoss on. A client trace and `ss` on Workstation Pro on Linux
// showed this (decision 0087):
//   - It takes one client and stops listening until that one left, so any other
//     is refused.
//   - It reads the client only while the port has room. A guest that does not
//     read its port therefore keeps VMware from seeing its client leave.
//   - The firmware reads the port for a while after power on, and what it reads
//     is lost.
//
// What VMware does with a client that left unseen once the guest does read is
// not known. The trace ended before that, so Recovers picks one of the two.
type VMware struct {
	// Recovers makes VMware see that client's end once the guest has read what
	// was left of it. Without it VMware holds that client for good.
	Recovers bool

	mu       sync.Mutex
	changed  *sync.Cond
	pumps    sync.WaitGroup
	held     bool // it has a client, or does not listen again yet
	off      bool
	firmware bool
	fifo     []byte
	client   *client
	dials    int
	stranded int // bytes a client left behind unread when it hung up
}

// client is one connection: what the host sent and VMware did not read, and
// what the guest sent and the host did not read.
type client struct {
	toGuest, toHost []byte
	left            bool // the host hung up
	missed          bool // it did so while VMware was not reading
}

// NewVMware returns the port of a guest that was just powered on.
func NewVMware() *VMware {
	v := &VMware{firmware: true}
	v.changed = sync.NewCond(&v.mu)
	return v
}

func (v *VMware) update(f func()) {
	v.mu.Lock()
	defer v.mu.Unlock()
	f()
	v.changed.Broadcast()
}

// Dials is how many clients VMware took.
func (v *VMware) Dials() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.dials
}

// Stranded is how many bytes clients left behind that no guest had read.
func (v *VMware) Stranded() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.stranded
}

// Waiting is how many bytes the guest finds once it reads the port.
func (v *VMware) Waiting() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.client == nil {
		return len(v.fifo)
	}
	return len(v.fifo) + len(v.client.toGuest)
}

// FirmwareDone ends the time in which the firmware reads the port.
func (v *VMware) FirmwareDone() { v.update(func() { v.firmware = false }) }

// Open returns the guest's end for an agent to serve. Like a serial driver it
// clears the FIFO first.
func (v *VMware) Open() io.ReadWriter {
	v.update(func() { v.firmware, v.fifo = false, nil })
	return vmwareGuest{v}
}

// PowerOff ends every read and write of both ends.
func (v *VMware) PowerOff() {
	v.update(func() { v.off = true })
	v.pumps.Wait()
}

// Dial connects a client, or fails as a unix socket nobody listens on does.
func (v *VMware) Dial(context.Context) (io.ReadWriteCloser, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.held || v.off {
		return nil, &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	}
	c := &client{}
	v.held, v.client = true, c
	v.dials++
	v.pumps.Go(func() { v.pump(c) })
	return &vmwareHost{v: v, c: c}, nil
}

// Listen serves the port on a unix socket at path until PowerOff. Like VMware it
// leaves the socket's file behind while it has a client, and makes a new one
// each time it listens again.
func (v *VMware) Listen(path string) error {
	for {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			return err
		}
		l.SetUnlinkOnClose(false)
		conn, err := l.Accept()
		_ = l.Close()
		if err != nil {
			return err
		}
		host, err := v.Dial(context.Background())
		if err != nil {
			return err
		}
		go func() {
			_, _ = io.Copy(conn, host)
			_ = conn.Close()
		}()
		_, _ = io.Copy(host, conn)
		_ = host.Close()
		v.mu.Lock()
		for v.held && !v.off {
			v.changed.Wait()
		}
		off := v.off
		v.mu.Unlock()
		if off {
			return nil
		}
	}
}

// pump is VMware reading its client c into the port.
func (v *VMware) pump(c *client) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for !v.off {
		full := len(v.fifo) >= uartFIFO
		switch {
		case v.firmware && len(c.toGuest) > 0:
			c.toGuest = nil
			v.changed.Broadcast()
		case !full && len(c.toGuest) > 0:
			n := min(uartFIFO-len(v.fifo), len(c.toGuest))
			v.fifo = append(v.fifo, c.toGuest[:n]...)
			c.toGuest = c.toGuest[n:]
			v.changed.Broadcast()
		case !full && c.left && (!c.missed || v.Recovers):
			v.client = nil
			v.mu.Unlock()
			time.Sleep(relisten)
			v.mu.Lock()
			v.held = false
			v.changed.Broadcast()
			return
		default:
			v.changed.Wait()
		}
	}
}

// vmwareHost is the host's end of a client's connection.
type vmwareHost struct {
	v *VMware
	c *client
}

func (h *vmwareHost) Read(b []byte) (int, error) {
	h.v.mu.Lock()
	defer h.v.mu.Unlock()
	for len(h.c.toHost) == 0 && !h.c.left && !h.v.off {
		h.v.changed.Wait()
	}
	if h.c.left {
		return 0, net.ErrClosed
	}
	if len(h.c.toHost) == 0 {
		return 0, io.EOF
	}
	n := copy(b, h.c.toHost)
	h.c.toHost = h.c.toHost[n:]
	return n, nil
}

func (h *vmwareHost) Write(b []byte) (int, error) {
	h.v.mu.Lock()
	defer h.v.mu.Unlock()
	for sent := 0; ; {
		if h.c.left || h.v.off {
			return sent, net.ErrClosed
		}
		n := min(socketBuffer-len(h.c.toGuest), len(b)-sent)
		h.c.toGuest = append(h.c.toGuest, b[sent:sent+n]...)
		h.v.changed.Broadcast()
		if sent += n; sent == len(b) {
			return sent, nil
		}
		h.v.changed.Wait()
	}
}

func (h *vmwareHost) Close() error {
	h.v.update(func() {
		if h.c.left {
			return
		}
		h.c.left = true
		h.c.missed = len(h.v.fifo) >= uartFIFO
		h.v.stranded += len(h.c.toGuest)
		if !h.v.firmware {
			h.v.stranded += len(h.v.fifo)
		}
	})
	return nil
}

// vmwareGuest is the guest's end. What the guest sends while no client is
// connected is lost.
type vmwareGuest struct{ v *VMware }

func (g vmwareGuest) Read(b []byte) (int, error) {
	g.v.mu.Lock()
	defer g.v.mu.Unlock()
	for len(g.v.fifo) == 0 && !g.v.off {
		g.v.changed.Wait()
	}
	if g.v.off {
		return 0, io.EOF
	}
	n := copy(b, g.v.fifo)
	g.v.fifo = g.v.fifo[n:]
	g.v.changed.Broadcast()
	return n, nil
}

func (g vmwareGuest) Write(b []byte) (int, error) {
	g.v.mu.Lock()
	defer g.v.mu.Unlock()
	if g.v.off {
		return 0, io.ErrClosedPipe
	}
	if c := g.v.client; c != nil && !c.left {
		c.toHost = append(c.toHost, b...)
		g.v.changed.Broadcast()
	}
	return len(b), nil
}
