// Package portfwd forwards host ports to a guest over the network. The host
// side listens on 127.0.0.1, like qemu's hostfwd; the guest side is an address
// that is looked up on every new connection, because a NAT guest only gets its
// address after it has booted. It is pure Go so it is unit-tested on every OS.
package portfwd

import (
	"context"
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

// Dialer opens one connection to a guest port: proto is "tcp" or "udp". The
// connection need not be a socket; a guest reached through the agent channel
// hands back a tunnel. For udp, one Write is one datagram and one Read returns
// one datagram.
type Dialer func(ctx context.Context, proto string, port int) (io.ReadWriteCloser, error)

const (
	dialTimeout = 5 * time.Second
	// tunnelOpenTimeout bounds opening one relayed connection; a tunnel over a
	// control plane needs longer than a LAN connect.
	tunnelOpenTimeout = 30 * time.Second
	// udpIdle is how long a UDP client may stay silent before its session ends.
	udpIdle = 60 * time.Second
	// maxDatagram is the biggest datagram that is relayed.
	maxDatagram = 64 * 1024
)

// Forwarder owns the listeners of a set of forwards.
type Forwarder struct {
	dial    Dialer
	mu      sync.Mutex
	closers map[io.Closer]struct{}
	closed  bool
	wg      sync.WaitGroup
}

// Start binds every forward on 127.0.0.1 and relays to the address resolve
// returns. A forward that cannot bind fails the whole start, naming the port,
// and nothing stays bound.
func Start(forwards []Forward, resolve Resolver) (*Forwarder, error) {
	return StartDial(forwards, func(ctx context.Context, proto string, port int) (io.ReadWriteCloser, error) {
		ip, err := resolve()
		if err != nil {
			return nil, err
		}
		d := net.Dialer{Timeout: dialTimeout}
		return d.DialContext(ctx, proto, net.JoinHostPort(ip, strconv.Itoa(port)))
	})
}

// StartDial is Start for a guest that has no address to dial: every relayed
// connection, and every UDP client, gets its own connection from dial.
func StartDial(forwards []Forward, dial Dialer) (*Forwarder, error) {
	f := &Forwarder{dial: dial}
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

// CheckFree says whether Start could bind every forward now: it returns the
// error Start would, and keeps nothing bound.
func CheckFree(forwards []Forward) error {
	f, err := StartDial(forwards, func(context.Context, string, int) (io.ReadWriteCloser, error) {
		return nil, errors.New("only checking the port")
	})
	if err != nil {
		return err
	}
	f.Close()
	return nil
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
	ctx, cancel := context.WithTimeout(context.Background(), tunnelOpenTimeout)
	g, err := f.dial(ctx, "tcp", guestPort)
	cancel()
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
	pipe := func(dst io.Writer, src io.Reader) {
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

// udpSession is the guest side of one UDP client; it is closed once nothing
// moved for udpIdle. A timer, not a read deadline, so a tunnel (which is no
// socket) can end the same way.
type udpSession struct {
	io.ReadWriteCloser
	idle *time.Timer
}

func (u *udpSession) Close() error {
	u.idle.Stop()
	return u.ReadWriteCloser.Close()
}

// serveUDP relays datagrams. Each client address gets its own socket to the
// guest, so replies find their way back to the right client.
func (f *Forwarder) serveUDP(pc net.PacketConn, guestPort int) {
	var mu sync.Mutex
	sessions := map[string]*udpSession{}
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
			ctx, cancel := context.WithTimeout(context.Background(), tunnelOpenTimeout)
			conn, err := f.dial(ctx, "udp", guestPort)
			cancel()
			if err != nil {
				continue
			}
			g = &udpSession{ReadWriteCloser: conn}
			g.idle = time.AfterFunc(udpIdle, func() { _ = conn.Close() })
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
					m, err := g.Read(reply)
					if err != nil {
						return
					}
					g.idle.Reset(udpIdle)
					if _, err := pc.WriteTo(reply[:m], client); err != nil {
						return
					}
				}
			}()
		}
		g.idle.Reset(udpIdle)
		_, _ = g.Write(buf[:n])
	}
}
