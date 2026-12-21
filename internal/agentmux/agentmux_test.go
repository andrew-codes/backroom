package agentmux

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
)

// recorder remembers what the guest side read, so a test can see which lines
// reached the console.
type recorder struct {
	io.ReadWriteCloser
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (r recorder) Read(p []byte) (int, error) {
	n, err := r.ReadWriteCloser.Read(p)
	r.mu.Lock()
	r.buf.Write(p[:n])
	r.mu.Unlock()
	return n, err
}

// fakeConsole is a console whose far end runs the real agent. Each dial is a
// new connection, as with a hypervisor console; there can be one at a time.
type fakeConsole struct {
	dials atomic.Int32
	mu    sync.Mutex
	seen  bytes.Buffer
	last  net.Conn // the host end of the newest connection
	fail  atomic.Pointer[error]
}

func (f *fakeConsole) dial(context.Context) (io.ReadWriteCloser, error) {
	if e := f.fail.Load(); e != nil {
		return nil, *e
	}
	f.dials.Add(1)
	host, guest := net.Pipe()
	f.mu.Lock()
	f.last = host
	f.mu.Unlock()
	go func() {
		_ = agent.Serve(context.Background(), recorder{guest, &f.mu, &f.seen})
		_ = guest.Close()
	}()
	return host, nil
}

func (f *fakeConsole) lines() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen.String()
}

func newBroker(t *testing.T, idle time.Duration) (*Broker, *fakeConsole) {
	t.Helper()
	fc := &fakeConsole{}
	b := New(fc.dial, idle)
	t.Cleanup(b.Close)
	return b, fc
}

func skipWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
}

func echoServer(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer func() { _ = c.Close() }(); _, _ = io.Copy(c, c) }()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

// Many clients, one console connection: exec, cp-style calls and a tunnel all
// at once, which a bare console cannot carry.
func TestBrokerSharesOneConsoleAmongConcurrentClients(t *testing.T) {
	skipWindows(t)
	b, fc := newBroker(t, -1)
	c := agent.Client{Dial: b.Dial}
	port := echoServer(t)

	tn, err := c.Tunnel(context.Background(), port, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tn.Close() }()
	payload := make([]byte, 1<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	echoed := make(chan []byte, 1)
	go func() {
		got := make([]byte, len(payload))
		_, _ = io.ReadFull(tn, got)
		echoed <- got
	}()
	go func() { _, _ = tn.Write(payload) }()

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out bytes.Buffer
			want := fmt.Sprintf("n%d", i)
			code, err := c.ExecStream(context.Background(), []string{"sh", "-c", "echo " + want}, nil, "", "", &out, io.Discard)
			if err != nil || code != 0 || strings.TrimSpace(out.String()) != want {
				t.Errorf("exec %d = %d, %v, %q", i, code, err, out.String())
			}
			if err := c.Ping(context.Background()); err != nil {
				t.Errorf("ping %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	if got := <-echoed; !bytes.Equal(got, payload) {
		t.Error("the tunnel's bytes were corrupted while commands ran next to it")
	}
	if n := fc.dials.Load(); n != 1 {
		t.Errorf("console opened %d times, want 1", n)
	}
}

func TestBrokerServesUnixSocketClients(t *testing.T) {
	skipWindows(t)
	b, _ := newBroker(t, -1)
	dir, err := os.MkdirTemp("", "bkmux")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	sock := filepath.Join(dir, "c.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- b.Serve(ctx, l) }()

	c := agent.Client{Socket: sock}
	var out bytes.Buffer
	if code, err := c.ExecStream(ctx, []string{"sh", "-c", "echo hi"}, nil, "", "", &out, io.Discard); err != nil || code != 0 || out.String() != "hi\n" {
		t.Fatalf("exec = %d, %v, %q", code, err, out.String())
	}
	cancel()
	if err := <-served; err != nil {
		t.Errorf("Serve = %v", err)
	}
	if _, err := net.Dial("unix", sock); err == nil {
		t.Error("the socket still accepts after Serve ended")
	}
}

func TestBrokerServeReportsAcceptFailure(t *testing.T) {
	b, _ := newBroker(t, -1)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close() // accept fails at once, and the context is still live
	if err := b.Serve(context.Background(), l); err == nil {
		t.Error("an accept failure must be returned")
	}
}

func TestBrokerUpstreamFailureEndsRequestsAndTheNextOneReconnects(t *testing.T) {
	skipWindows(t)
	b, fc := newBroker(t, -1)
	c := agent.Client{Dial: b.Dial}

	started := make(chan struct{})
	res := make(chan error, 1)
	go func() {
		_, err := c.ExecStream(context.Background(), []string{"sh", "-c", "echo up; sleep 30"}, nil, "", "", writerFunc(func(p []byte) (int, error) {
			select {
			case <-started:
			default:
				close(started)
			}
			return len(p), nil
		}), io.Discard)
		res <- err
	}()
	<-started
	fc.mu.Lock()
	_ = fc.last.Close() // the console drops
	fc.mu.Unlock()
	select {
	case err := <-res:
		if err == nil {
			t.Error("a request whose console dropped must fail")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the request hung after the console dropped")
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatalf("ping after reconnect: %v", err)
	}
	if n := fc.dials.Load(); n != 2 {
		t.Errorf("console opened %d times, want 2", n)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestBrokerDialFailureIsReportedToTheClient(t *testing.T) {
	b, fc := newBroker(t, -1)
	boom := errors.New("console refused")
	fc.fail.Store(&boom)
	err := agent.Client{Dial: b.Dial}.Ping(context.Background())
	if err == nil || !strings.Contains(err.Error(), "console refused") {
		t.Fatalf("ping = %v, want the console's error", err)
	}
	fc.fail.Store(nil)
	if err := (agent.Client{Dial: b.Dial}).Ping(context.Background()); err != nil {
		t.Errorf("ping once the console is back: %v", err)
	}
}

func TestBrokerReleasesTheConsoleWhenIdleAndReopensIt(t *testing.T) {
	b, fc := newBroker(t, 30*time.Millisecond)
	c := agent.Client{Dial: b.Dial}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for b.Connected() {
		if time.Now().After(deadline) {
			t.Fatal("the idle console was never released")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatalf("ping after release: %v", err)
	}
	if n := fc.dials.Load(); n != 2 {
		t.Errorf("console opened %d times, want 2", n)
	}
}

func TestBrokerKeepsTheConsoleWhileARequestIsInFlight(t *testing.T) {
	skipWindows(t)
	b, fc := newBroker(t, 20*time.Millisecond)
	c := agent.Client{Dial: b.Dial}
	var out bytes.Buffer
	// The command outlives several idle periods.
	if code, err := c.ExecStream(context.Background(), []string{"sh", "-c", "sleep 0.3; echo late"}, nil, "", "", &out, io.Discard); err != nil || code != 0 || out.String() != "late\n" {
		t.Fatalf("exec = %d, %v, %q", code, err, out.String())
	}
	if n := fc.dials.Load(); n != 1 {
		t.Errorf("console opened %d times during one request, want 1", n)
	}
}

// A client that goes away must not leave its command or tunnel running in the
// guest: the broker cancels what it started.
func TestBrokerCancelsStreamsOfAClientThatLeft(t *testing.T) {
	skipWindows(t)
	b, fc := newBroker(t, -1)
	port := echoServer(t)
	tn, err := (agent.Client{Dial: b.Dial}).Tunnel(context.Background(), port, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := b.Dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte(`{"id":77,"op":"exec-stream","command":["sleep","30"]}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return b.Active() == 2 })
	_ = conn.Close() // the exec client leaves; the tunnel client stays
	waitFor(t, func() bool { return b.Active() == 1 })
	waitFor(t, func() bool { return strings.Contains(fc.lines(), `"id":77,"op":"cancel"`) })
	_ = tn.Close()
	waitFor(t, func() bool { return b.Active() == 0 })
}

func TestBrokerDropsFollowUpsOfOtherClientsAndNoise(t *testing.T) {
	skipWindows(t)
	b, fc := newBroker(t, -1)
	owner, err := b.Dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close() }()
	if _, err := owner.Write([]byte(`{"id":5,"op":"exec-stream","command":["sleep","30"]}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return b.Active() == 1 })

	other, err := b.Dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	// Garbage, a cancel of a request that is not this client's, and one that is unknown.
	for _, l := range []string{"not json", `{"id":5,"op":"cancel"}`, `{"id":999,"op":"stdin","data":"eA=="}`, `{"id":1}`, ""} {
		if _, err := other.Write([]byte(l + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	// A request with the same id as one in flight is refused, not mixed up.
	if _, err := other.Write([]byte(`{"id":5,"op":"ping"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 512)
	n, err := other.Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), "request id in use") {
		t.Fatalf("duplicate id answer = %q, %v", buf[:n], err)
	}
	if strings.Contains(fc.lines(), `"op":"cancel"`) {
		t.Error("another client's cancel reached the guest")
	}
	if b.Active() != 1 {
		t.Errorf("active = %d, the owner's request must be untouched", b.Active())
	}
}

func TestBrokerCloseEndsEverything(t *testing.T) {
	b, _ := newBroker(t, -1)
	conn, err := b.Dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := (agent.Client{Dial: b.Dial}).Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.Close()
	_ = conn.(net.Conn).SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("a client of a closed broker must see the end")
	}
	if _, err := b.Dial(context.Background()); err == nil {
		t.Error("a closed broker must refuse clients")
	}
	if b.Connected() {
		t.Error("the console must be released on Close")
	}
}

// Intent: a `backroom cp` stopped with Ctrl-C while its console is still opening
// ends then, and not when the dial gives up two minutes later.
func TestBrokerCloseEndsADialInProgress(t *testing.T) {
	dialing := make(chan struct{})
	b := New(func(ctx context.Context) (io.ReadWriteCloser, error) {
		close(dialing)
		<-ctx.Done()
		return nil, ctx.Err()
	}, -1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = (agent.Client{Dial: b.Dial}).Ping(ctx) }()
	<-dialing
	closed := make(chan struct{})
	go func() {
		b.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Error("Close waited for the dial")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A console whose guest restarts loses what the broker writes until the agent
// reads again. The client pings again while nothing comes back; the broker
// still waits on the lost ping's id, so the next one must carry a new id to get
// through instead of being refused as a duplicate.
func TestBrokerCarriesAPingSentAgainAfterOneWasLost(t *testing.T) {
	b := New(func(context.Context) (io.ReadWriteCloser, error) {
		host, guest := net.Pipe()
		go func() {
			defer func() { _ = guest.Close() }()
			br := bufio.NewReader(guest)
			for lost := 0; lost < 1; {
				line, err := br.ReadBytes('\n')
				if err != nil {
					return
				}
				if len(bytes.TrimSpace(line)) > 0 {
					lost++
				}
			}
			_ = agent.Serve(context.Background(), struct {
				io.Reader
				io.Writer
			}{br, guest})
		}()
		return host, nil
	}, -1)
	t.Cleanup(b.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := (agent.Client{Dial: b.Dial}).Ping(ctx); err != nil {
		t.Fatalf("ping once the agent reads again: %v", err)
	}
}
