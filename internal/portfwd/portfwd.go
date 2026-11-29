// Package portfwd forwards host ports to a guest over the network. The host
// side listens on 127.0.0.1, like qemu's hostfwd; the guest side is an address
// that is looked up on every new connection, because a NAT guest only gets its
// address after it has booted. It is pure Go so it is unit-tested on every OS.
package portfwd

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"
)

// Forward is one host port forwarded to one guest port. Protocol is "tcp" or
// "udp"; empty means tcp.
type Forward struct {
	Host     int
	Guest    int
	Protocol string
}

// Resolver returns the guest's current IP address.
type Resolver func() (string, error)

const (
	dialTimeout = 5 * time.Second
	// udpIdle is how long a UDP client may stay silent before its session ends.
	udpIdle = 60 * time.Second
	// maxDatagram is the biggest datagram that is relayed.
	maxDatagram = 64 * 1024
)

// Forwarder owns the listeners of a set of forwards.
type Forwarder struct {
	resolve Resolver
	mu      sync.Mutex
	closers map[io.Closer]struct{}
	closed  bool
	wg      sync.WaitGroup
}

// Start binds every forward on 127.0.0.1 and relays to the address resolve
// returns. A forward that cannot bind fails the whole start, naming the port,
// and nothing stays bound.
func Start(forwards []Forward, resolve Resolver) (*Forwarder, error) {
	f := &Forwarder{resolve: resolve}
	for _, fw := range forwards {
		var err error
		switch fw.Protocol {
		case "", "tcp":
			err = f.listenTCP(fw)
		case "udp":
			err = f.listenUDP(fw)
		default:
			err = fmt.Errorf("unknown protocol %q", fw.Protocol)
		}
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("forward 127.0.0.1:%d to guest port %d: %w", fw.Host, fw.Guest, err)
		}
	}
	return f, nil
}

// Close stops listening and ends every relayed connection.
func (f *Forwarder) Close() {
	f.mu.Lock()
	f.closed = true
	cs := f.closers
	f.closers = nil
	f.mu.Unlock()
	for c := range cs {
		_ = c.Close()
	}
	f.wg.Wait()
}

// track registers c so Close ends it; false means the forwarder is closed.
func (f *Forwarder) track(c io.Closer) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return false
	}
	if f.closers == nil {
		f.closers = map[io.Closer]struct{}{}
	}
	f.closers[c] = struct{}{}
	return true
}

func (f *Forwarder) untrack(c io.Closer) {
	f.mu.Lock()
	delete(f.closers, c)
	f.mu.Unlock()
}

func (f *Forwarder) target(port int) (string, error) {
	ip, err := f.resolve()
	if err != nil {
		return "", err
	}
	return net.JoinHostPort(ip, strconv.Itoa(port)), nil
}

func (f *Forwarder) listenTCP(fw Forward) error {
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(fw.Host)))
	if err != nil {
		return err
	}
	f.track(l)
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			f.wg.Add(1)
			go func() {
				defer f.wg.Done()
				f.relayTCP(c, fw.Guest)
			}()
		}
	}()
	return nil
}

func (f *Forwarder) relayTCP(c net.Conn, guestPort int) {
	defer func() { _ = c.Close() }()
	addr, err := f.target(guestPort)
	if err != nil {
		return
	}
	g, err := net.DialTimeout("tcp", addr, dialTimeout)
	if err != nil {
		return
	}
	defer func() { _ = g.Close() }()
	if !f.track(c) {
		return
	}
	defer f.untrack(c)
	if !f.track(g) {
		return
	}
	defer f.untrack(g)
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(g, c)
	go pipe(c, g)
	<-done
	<-done
}

func (f *Forwarder) listenUDP(fw Forward) error {
	pc, err := net.ListenPacket("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(fw.Host)))
	if err != nil {
		return err
	}
	f.track(pc)
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		f.serveUDP(pc, fw.Guest)
	}()
	return nil
}

// serveUDP relays datagrams. Each client address gets its own socket to the
// guest, so replies find their way back to the right client.
func (f *Forwarder) serveUDP(pc net.PacketConn, guestPort int) {
	var mu sync.Mutex
	sessions := map[string]net.Conn{}
	buf := make([]byte, maxDatagram)
	for {
		n, client, err := pc.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		key := client.String()
		mu.Lock()
		g := sessions[key]
		mu.Unlock()
		if g == nil {
			addr, err := f.target(guestPort)
			if err != nil {
				continue
			}
			if g, err = net.Dial("udp", addr); err != nil {
				continue
			}
			if !f.track(g) {
				_ = g.Close()
				return
			}
			mu.Lock()
			sessions[key] = g
			mu.Unlock()
			f.wg.Add(1)
			go func() {
				defer f.wg.Done()
				defer func() {
					mu.Lock()
					delete(sessions, key)
					mu.Unlock()
					f.untrack(g)
					_ = g.Close()
				}()
				reply := make([]byte, maxDatagram)
				for {
					_ = g.SetReadDeadline(time.Now().Add(udpIdle))
					m, err := g.Read(reply)
					if err != nil {
						return
					}
					if _, err := pc.WriteTo(reply[:m], client); err != nil {
						return
					}
				}
			}()
		}
		_, _ = g.Write(buf[:n])
	}
}
