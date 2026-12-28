//go:build linux || darwin

package backend

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/comtest"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/portfwd"
	"github.com/andrew-codes/backroom/internal/remote"
)

// windowsGuest runs the real agent behind COM1.
type windowsGuest struct {
	*fakeRemoteHost
	com *comtest.Port
}

func (g *windowsGuest) DialAgent(context.Context, string) (io.ReadWriteCloser, error) {
	g.restartAgent()
	return g.com, nil
}

// restartAgent ends the agent that runs, with every connection it has to a
// service, and starts one that knows nothing of them.
func (g *windowsGuest) restartAgent() {
	port := g.com.Open()
	go func() { _ = agent.Serve(context.Background(), port) }()
}

// upload is one connection a service in the guest got.
type upload struct {
	data []byte
	err  error // nil when the service saw the stream end in order
}

// idLen is how many bytes at the start of an upload name it.
const idLen = 8

// uploadService reads each connection to its end, keeps what it got under the
// upload's name, and answers with the SHA-256 of all it read.
type uploadService struct {
	port    int
	mu      sync.Mutex
	changed *sync.Cond
	begun   map[string]bool
	got     map[string]upload
}

func newUploadService(t *testing.T) *uploadService {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	s := &uploadService{port: l.Addr().(*net.TCPAddr).Port, begun: map[string]bool{}, got: map[string]upload{}}
	s.changed = sync.NewCond(&s.mu)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				id := make([]byte, idLen)
				if _, err := io.ReadFull(c, id); err != nil {
					t.Errorf("a connection ended before it named its upload: %v", err)
					return
				}
				s.set(func() { s.begun[string(id)] = true })
				rest, err := io.ReadAll(c)
				data := append(id, rest...)
				s.set(func() { s.got[string(id)] = upload{data, err} })
				if err == nil {
					_, _ = fmt.Fprintf(c, "%x", sha256.Sum256(data))
				}
			}()
		}
	}()
	return s
}

func (s *uploadService) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
	s.changed.Broadcast()
}

// awaitBegun waits until the service has read the name of the upload.
func (s *uploadService) awaitBegun(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.begun[id] {
		s.changed.Wait()
	}
}

func (s *uploadService) awaitEnd(id string) upload {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if u, ok := s.got[id]; ok {
			return u
		}
		s.changed.Wait()
	}
}

// echoUDP answers every datagram with itself.
func echoUDP(t *testing.T) int {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = pc.WriteTo(buf[:n], from)
		}
	}()
	return pc.LocalAddr().(*net.UDPAddr).Port
}

// windowsPorts runs the ports helper of a Windows guest, with one tcp port that
// reaches the upload service and one udp port that reaches an echo.
func windowsPorts(t *testing.T, pingEvery time.Duration) (g *windowsGuest, svc *uploadService, commands agent.Client, tcp, udp string) {
	t.Helper()
	g = &windowsGuest{fakeRemoteHost: newFakeRemoteHost(), com: comtest.New()}
	g.guests["win"] = &remote.Guest{Name: "win", State: remote.StateRunning}
	svc = newUploadService(t)
	hostTCP, hostUDP := freeTCPPort(t), freeTCPPort(t)
	dir := shortDir(t)
	o := chanOptions{
		Name: "win", GuestOS: image.OSWindows, Idle: -1, PingEvery: pingEvery,
		Sock: filepath.Join(dir, "c.sock"), Ready: filepath.Join(dir, "ready"),
		Forwards: []portfwd.Forward{{Host: hostTCP, Guest: svc.port}, {Host: hostUDP, Guest: echoUDP(t), Protocol: "udp"}},
	}
	startServeChannel(t, g, o)
	if got := readReady(t, o.Ready); got != "ok" {
		t.Fatalf("ready = %q", got)
	}
	return g, svc, agent.Client{Socket: o.Sock, Chunk: agent.COMChunk},
		net.JoinHostPort("127.0.0.1", strconv.Itoa(hostTCP)), net.JoinHostPort("127.0.0.1", strconv.Itoa(hostUDP))
}

// Intent: bytes sent through a forwarded port to a Windows guest on COM1 arrive
// complete and unchanged, or the connection fails with an error (decision
// 0069). Each case runs up to 8 uploads at once, some of which their client
// breaks off, next to datagrams and to commands with input over the same
// console. Sizes gather around the ends of the 2 KiB pieces.
func TestForwardedPortsOfAWindowsGuestKeepEveryByte(t *testing.T) {
	const cases, seed = 60, 62
	g, svc, commands, tcp, udp := windowsPorts(t, 0)
	src := rand.NewChaCha8([32]byte{seed})
	r := rand.New(src)
	random := func(n int) []byte {
		data := make([]byte, n)
		_, _ = src.Read(data)
		return data
	}
	size := func() int {
		if r.IntN(2) == 0 {
			return max(0, 2048*r.IntN(8)+r.IntN(5)-2)
		}
		return r.IntN(20_000)
	}
	broken := 0
	for i := range cases {
		var all sync.WaitGroup
		for n := range 1 + r.IntN(8) {
			id := fmt.Sprintf("%04d.%03d", i, n)
			data := append([]byte(id), random(size())...)
			breakAt := -1
			if r.IntN(4) == 0 {
				breakAt = idLen + r.IntN(len(data)-idLen+1)
				broken++
			}
			all.Go(func() {
				var err error
				if breakAt >= 0 {
					err = breakOffUpload(tcp, svc, data[:breakAt])
				} else {
					err = sendUpload(tcp, data)
				}
				if err != nil {
					t.Errorf("%s: %d bytes, broken off at %d: %v", id, len(data), breakAt, err)
				}
				got := svc.awaitEnd(id)
				if !bytes.HasPrefix(data, got.data) {
					t.Errorf("%s: the service read bytes that were not sent in that order", id)
				}
				if got.err == nil && len(got.data) != len(data) {
					t.Errorf("%s: the service took %d of %d bytes for all of them", id, len(got.data), len(data))
				}
			})
		}
		if r.IntN(2) == 0 {
			datagram := random(1 + r.IntN(2700))
			all.Go(func() {
				if got, err := echoDatagram(udp, datagram); err != nil || !bytes.Equal(got, datagram) {
					t.Errorf("case %d: a datagram of %d bytes came back as %d (%v)", i, len(datagram), len(got), err)
				}
			})
		}
		for range r.IntN(3) {
			line, input := strings.Repeat("a", r.IntN(3000)), random(size())
			all.Go(func() {
				var out bytes.Buffer
				code, err := commands.ExecStreamIO(t.Context(), []string{"sh", "-c", "cat; printf %s " + line}, nil, "", "",
					agent.StreamIO{Stdin: bytes.NewReader(input), Stdout: &out, Stderr: io.Discard})
				if err != nil || code != 0 || !bytes.Equal(out.Bytes(), append(input, line...)) {
					t.Errorf("case %d: a command with %d bytes of input = %d, %v, %d bytes", i, len(input), code, err, out.Len())
				}
			})
		}
		all.Wait()
		if t.Failed() {
			t.FailNow()
		}
	}
	if n := g.com.Dropped(); n != 0 {
		t.Errorf("COM1 dropped %d bytes", n)
	}
	if broken == 0 {
		t.Error("no case broke an upload off")
	}
}

// breakOffUpload sends part of an upload and resets the connection.
func breakOffUpload(addr string, svc *uploadService, part []byte) error {
	c, err := net.Dial("tcp", addr)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write(part[:idLen]); err != nil {
		return err
	}
	svc.awaitBegun(string(part[:idLen]))
	if _, err := c.Write(part[idLen:]); err != nil {
		return err
	}
	return c.(*net.TCPConn).SetLinger(0) // what makes the close a reset
}

// sendUpload sends data and returns nil once the service answered with its
// SHA-256.
func sendUpload(addr string, data []byte) error {
	c, err := net.Dial("tcp", addr)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write(data); err != nil {
		return err
	}
	if err := c.(*net.TCPConn).CloseWrite(); err != nil {
		return err
	}
	answer, err := io.ReadAll(c)
	if err != nil {
		return err
	}
	if want := fmt.Sprintf("%x", sha256.Sum256(data)); string(answer) != want {
		return fmt.Errorf("the service answered %q, want %q", answer, want)
	}
	return nil
}

func echoDatagram(addr string, datagram []byte) ([]byte, error) {
	c, err := net.Dial("udp", addr)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := c.Write(datagram); err != nil {
		return nil, err
	}
	buf := make([]byte, 64<<10)
	n, err := c.Read(buf)
	return buf[:n], err
}

// Intent: a connection whose bytes the guest lost fails at both ends within the
// 30 seconds the docs name, and new ones work (decision 0069). Each upload is
// far from done when the agent restarts.
func TestForwardedPortsOfAWindowsGuestFailWhenTheAgentRestarts(t *testing.T) {
	const uploads = 8
	t.Run("deadline", func(t *testing.T) {
		checkWindowsPortRestartDeadline(t, uploads)
	})
	t.Run("tcp-reset-and-recovery", func(t *testing.T) {
		// A short interval: this half checks the resets, and the deadline
		// half holds the default interval to the 30 seconds.
		g, svc, _, tcp, _ := windowsPorts(t, time.Second)
		id := func(n int) string { return fmt.Sprintf("cut..%03d", n) }
		clients := make([]*net.TCPConn, 0, uploads)
		for n := range uploads {
			c, err := net.Dial("tcp", tcp)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			if _, err := io.WriteString(c, id(n)); err != nil {
				t.Fatal(err)
			}
			clients = append(clients, c.(*net.TCPConn))
		}
		for n := range clients {
			svc.awaitBegun(id(n))
		}
		t.Logf("restarting the agent with %d unfinished uploads", len(clients))
		g.restartAgent()
		for _, c := range clients {
			// A reset can already be waiting in the socket. Check it on read.
			_ = c.CloseWrite()
		}
		for n, c := range clients {
			if _, err := io.Copy(io.Discard, c); !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("%s: the client read %v, want a TCP reset", id(n), err)
			}
			if got := svc.awaitEnd(id(n)); !errors.Is(got.err, syscall.ECONNRESET) {
				t.Errorf("%s: the service read %v, want a TCP reset", id(n), got.err)
			}
		}
		if err := sendUpload(tcp, []byte("again...and whole")); err != nil {
			t.Fatal(err)
		}
		if !t.Failed() {
			t.Logf("all %d uploads saw TCP resets at both ends; the next upload arrived whole", uploads)
		}
	})
}

// Real sockets keep synctest's clock from advancing. Check the deadline with
// the real paced broker and tunnel watchdog over an in-memory console instead.
func checkWindowsPortRestartDeadline(t *testing.T, uploads int) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		console, guest := net.Pipe()
		client, broker := shareConsole(agent.Client{
			Dial:  func(context.Context) (io.ReadWriteCloser, error) { return console, nil },
			Chunk: agent.COMChunk,
		}, -1)
		defer broker.Close()
		ready, restart := make(chan struct{}), make(chan struct{})
		go serveUploadsUntilRestart(t.Context(), guest, ready, restart, uploads)
		tunnels := make([]*agent.Tunnel, 0, uploads)
		for range uploads {
			tn, err := client.Tunnel(t.Context(), 80, "tcp")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tn.Close() })
			tunnels = append(tunnels, tn)
		}
		// Put the acknowledgements after the watchdogs start so their first
		// tick sees activity and the test covers the longer two-tick wait.
		time.Sleep(time.Nanosecond)
		failed := make([]chan error, 0, uploads)
		for _, tn := range tunnels {
			if _, err := tn.Write([]byte("start")); err != nil {
				t.Fatal(err)
			}
			if _, err := tn.Write(make([]byte, agent.COMChunk)); err != nil {
				t.Fatal(err)
			}
			result := make(chan error, 1)
			failed = append(failed, result)
			go func() {
				_, err := tn.Read(make([]byte, 1))
				result <- err
			}()
		}
		synctest.Wait()
		select {
		case <-ready:
		default:
			t.Fatal("not all uploads have an unacknowledged piece before restart")
		}
		for n, result := range failed {
			select {
			case err := <-result:
				t.Fatalf("upload %d ended before restart: %v", n, err)
			default:
			}
		}
		close(restart)
		const deadline = 30 * time.Second
		time.Sleep(deadline)
		synctest.Wait()
		for n, result := range failed {
			select {
			case err := <-result:
				if !errors.Is(err, agent.ErrAnswerLost) {
					t.Errorf("upload %d ended with %v, want ErrAnswerLost", n, err)
				}
			default:
				t.Errorf("upload %d did not fail within %s of the restart", n, deadline)
			}
		}
		if !t.Failed() {
			t.Logf("all %d waiting uploads reported ErrAnswerLost within %s on the fake clock", uploads, deadline)
		}
	})
}

// The old agent acknowledges each prefix but loses the next piece. The new
// agent starts with no tunnels and answers pings on the same console.
func serveUploadsUntilRestart(ctx context.Context, conn net.Conn, ready chan<- struct{}, restart <-chan struct{}, uploads int) {
	defer func() { _ = conn.Close() }()
	sc, enc := bufio.NewScanner(conn), json.NewEncoder(conn)
	for lost := 0; sc.Scan(); {
		var req agent.Request
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			continue
		}
		resp := agent.Response{ID: req.ID}
		switch req.Op {
		case agent.OpTunnel:
			resp.Stream = agent.StreamTunnel
		case agent.OpTunnelData:
			if req.Offset != int64(len(req.Data)) {
				lost++
				if lost == uploads {
					close(ready)
					select {
					case <-ctx.Done():
					case <-restart:
						_ = agent.Serve(ctx, conn)
					}
					return
				}
				continue
			}
			resp.Ack = len(req.Data)
		case agent.OpPing:
		default:
			continue
		}
		if err := enc.Encode(resp); err != nil {
			return
		}
	}
}

// Intent: the same, through the helper process that `backroom up` starts: it
// learns from its command line that the guest is Windows (decision 0069).
func TestPortsHelperProcessOfAWindowsGuestKeepsEveryByte(t *testing.T) {
	dir, svc, hostPort := shortDir(t), newUploadService(t), freeTCPPort(t)
	ch := execChannel{exe: os.Args[0], env: []string{envFakeRemoteChan + "=com1"}}
	guest := channelGuest{kind: "libvirt", name: "win", os: image.OSWindows}
	if _, err := ch.Start(t.Context(), dir, guest, []config.Forward{{Host: hostPort, Guest: svc.port}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopChannel(dir) })
	data := make([]byte, 60_000)
	_, _ = rand.NewChaCha8([32]byte{62}).Read(data)
	if err := sendUpload(net.JoinHostPort("127.0.0.1", strconv.Itoa(hostPort)), data); err != nil {
		t.Errorf("60,000 bytes: %v", err)
	}
}
