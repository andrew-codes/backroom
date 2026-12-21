//go:build linux || darwin

package backend

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/portfwd"
	"github.com/andrew-codes/backroom/internal/remote"
)

func (f *fakeRemoteHost) dialCountNow() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dialCount
}

func echoListener(t *testing.T) int {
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

func readReady(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if data, err := os.ReadFile(path); err == nil {
			return strings.TrimSpace(string(data))
		}
		if time.Now().After(deadline) {
			t.Fatal("the helper never reported ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func startServeChannel(t *testing.T, host remote.Host, o chanOptions) (done <-chan error, cancel context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	res := make(chan error, 1)
	go func() { res <- serveChannel(ctx, host, o) }()
	return res, cancel
}

// The helper binds the ports and serves every other command through the one
// console, which is what lets `exec` work while a forward is in use.
func TestServeChannelForwardsPortsAndSharesTheConsole(t *testing.T) {
	dir := shortDir(t)
	fake := newFakeRemoteHost()
	fake.guests["web"] = &remote.Guest{Name: "web", State: remote.StateRunning}
	guestPort, hostPort := echoListener(t), freeTCPPort(t)
	o := chanOptions{
		Name: "web", Sock: filepath.Join(dir, "c.sock"), Ready: filepath.Join(dir, "ready"),
		Forwards: []portfwd.Forward{{Host: hostPort, Guest: guestPort}}, Idle: -1,
	}
	done, cancel := startServeChannel(t, fake, o)
	if got := readReady(t, o.Ready); got != "ok" {
		t.Fatalf("ready = %q", got)
	}

	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(hostPort)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	// While the forwarded connection is open, a command works too.
	var out bytes.Buffer
	cl := agent.Client{Socket: o.Sock}
	if code, err := cl.ExecStream(context.Background(), []string{"sh", "-c", "echo shared"}, nil, "", "", &out, io.Discard); err != nil || code != 0 || out.String() != "shared\n" {
		t.Fatalf("exec next to a forward = %d, %v, %q", code, err, out.String())
	}
	if _, err := c.Write([]byte("through the channel")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len("through the channel"))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "through the channel" {
		t.Fatalf("echo = %q, %v", buf, err)
	}
	if n := fake.dialCountNow(); n != 1 {
		t.Errorf("the console was opened %d times, want 1", n)
	}
	info, err := os.Stat(o.Sock)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("socket = %v, %v; want mode 0600", info, err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Errorf("serveChannel = %v", err)
	}
	if _, err := os.Stat(o.Sock); !errors.Is(err, os.ErrNotExist) {
		t.Error("the socket must go with the helper")
	}
	if _, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(hostPort))); err == nil {
		t.Error("the forward is still bound")
	}
}

func TestServeChannelEndsWhenTheGuestStops(t *testing.T) {
	dir := shortDir(t)
	fake := newFakeRemoteHost()
	fake.guests["web"] = &remote.Guest{Name: "web", State: remote.StateRunning}
	o := chanOptions{Name: "web", Sock: filepath.Join(dir, "c.sock"), Ready: filepath.Join(dir, "ready"),
		Forwards: []portfwd.Forward{{Host: freeTCPPort(t), Guest: echoListener(t)}}, Watch: 10 * time.Millisecond}
	done, _ := startServeChannel(t, fake, o)
	readReady(t, o.Ready)

	// A transient API error must not end it; the guest stopping does.
	fake.mu.Lock()
	fake.fail["get"] = errors.New("api blip")
	fake.mu.Unlock()
	select {
	case err := <-done:
		t.Fatalf("ended on a transient error: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	fake.mu.Lock()
	delete(fake.fail, "get")
	fake.mu.Unlock()
	fake.setState("web", remote.StateStopped)
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serveChannel = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the helper outlived its guest")
	}
}

func TestServeChannelEndsWhenTheGuestIsDeleted(t *testing.T) {
	dir := shortDir(t)
	fake := newFakeRemoteHost()
	o := chanOptions{Name: "gone", Sock: filepath.Join(dir, "c.sock"), Ready: filepath.Join(dir, "ready"), Watch: 10 * time.Millisecond}
	done, _ := startServeChannel(t, fake, o)
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serveChannel = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the helper outlived its deleted guest")
	}
}

func TestServeChannelReportsWhyItCannotServe(t *testing.T) {
	guestPort := echoListener(t)
	t.Run("agent without tunnels", func(t *testing.T) {
		dir := shortDir(t)
		old := &oldAgentHost{fakeRemoteHost: newFakeRemoteHost()}
		o := chanOptions{Name: "web", Sock: filepath.Join(dir, "c.sock"), Ready: filepath.Join(dir, "ready"),
			Forwards: []portfwd.Forward{{Host: freeTCPPort(t), Guest: guestPort}}}
		done, _ := startServeChannel(t, old, o)
		got := readReady(t, o.Ready)
		if !strings.HasPrefix(got, "error: ") || !strings.Contains(got, "does not support port forwarding") {
			t.Errorf("ready = %q", got)
		}
		if err := <-done; err == nil {
			t.Error("serveChannel must fail")
		}
	})
	t.Run("agent unreachable", func(t *testing.T) {
		old := agentReadyTimeout
		agentReadyTimeout = 400 * time.Millisecond
		defer func() { agentReadyTimeout = old }()
		dir := shortDir(t)
		fake := newFakeRemoteHost()
		fake.agentUp = false
		o := chanOptions{Name: "web", Sock: filepath.Join(dir, "c.sock"), Ready: filepath.Join(dir, "ready"),
			Forwards: []portfwd.Forward{{Host: freeTCPPort(t), Guest: guestPort}}}
		done, _ := startServeChannel(t, fake, o)
		if got := readReady(t, o.Ready); !strings.Contains(got, "reach the guest agent") || !strings.Contains(got, "serial console not reachable") {
			t.Errorf("ready = %q", got)
		}
		if err := <-done; err == nil {
			t.Error("serveChannel must fail")
		}
	})
	t.Run("host port taken", func(t *testing.T) {
		dir := shortDir(t)
		taken, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = taken.Close() }()
		busy := taken.Addr().(*net.TCPAddr).Port
		o := chanOptions{Name: "web", Sock: filepath.Join(dir, "c.sock"), Ready: filepath.Join(dir, "ready"),
			Forwards: []portfwd.Forward{{Host: busy, Guest: guestPort}}}
		done, _ := startServeChannel(t, newFakeRemoteHost(), o)
		if got := readReady(t, o.Ready); !strings.Contains(got, strconv.Itoa(busy)) {
			t.Errorf("ready = %q, want the port named", got)
		}
		if err := <-done; err == nil {
			t.Error("serveChannel must fail")
		}
	})
	t.Run("socket path unusable", func(t *testing.T) {
		dir := shortDir(t)
		o := chanOptions{Name: "web", Sock: filepath.Join(dir, "missing", "c.sock"), Ready: filepath.Join(dir, "ready")}
		done, _ := startServeChannel(t, newFakeRemoteHost(), o)
		if got := readReady(t, o.Ready); !strings.Contains(got, "listen on") {
			t.Errorf("ready = %q", got)
		}
		if err := <-done; err == nil {
			t.Error("serveChannel must fail")
		}
	})
}

// oldAgentHost's guest runs an agent that predates tunnels: it answers ping
// without the feature.
type oldAgentHost struct{ *fakeRemoteHost }

func (h *oldAgentHost) DialAgent(context.Context, string) (io.ReadWriteCloser, error) {
	host, guest := net.Pipe()
	go func() {
		defer func() { _ = guest.Close() }()
		buf := make([]byte, 4096)
		for {
			n, err := guest.Read(buf)
			if err != nil {
				return
			}
			for _, line := range strings.Split(strings.TrimSpace(string(buf[:n])), "\n") {
				if i := strings.Index(line, `"id":`); i >= 0 {
					id := strings.FieldsFunc(line[i+5:], func(r rune) bool { return r == ',' || r == '}' })[0]
					_, _ = guest.Write([]byte(`{"id":` + id + `,"features":["stdin"]}` + "\n"))
				}
			}
		}
	}()
	return host, nil
}

func TestRunRemoteChannelValidatesItsArguments(t *testing.T) {
	if err := RunRemoteChannel(context.Background(), nil, io.Discard); err == nil || !strings.Contains(err.Error(), "required") {
		t.Errorf("no args = %v", err)
	}
	if err := RunRemoteChannel(context.Background(), []string{"-forward", "nope"}, io.Discard); err == nil {
		t.Error("a bad forward must fail")
	}
	// No hypervisor settings in the environment: the reason goes to the ready file.
	for _, k := range []string{"BACKROOM_REMOTE_CREDENTIALS"} {
		t.Setenv(k, "")
	}
	dir := shortDir(t)
	ready := filepath.Join(dir, "ready")
	err := RunRemoteChannel(context.Background(), []string{"-kind", "nosuch", "-name", "x", "-sock", filepath.Join(dir, "s"), "-ready", ready}, io.Discard)
	if err == nil {
		t.Fatal("an unknown kind must fail")
	}
	if got := readReady(t, ready); !strings.HasPrefix(got, "error: ") {
		t.Errorf("ready = %q", got)
	}
}

// execChannel really starts a process: this test binary run as the helper
// against a fake hypervisor, so the launch, the ready handshake and the stop
// are real.
func TestExecChannelStartsAndStopsTheHelper(t *testing.T) {
	dir := shortDir(t)
	guestPort, hostPort := echoListener(t), freeTCPPort(t)
	ch := execChannel{exe: os.Args[0], env: []string{envFakeRemoteChan + "=1"}}
	pid, err := ch.Start(context.Background(), dir, channelGuest{kind: "libvirt", name: "web", os: "linux"}, []config.Forward{{Host: hostPort, Guest: guestPort}})
	if err != nil {
		t.Fatal(err)
	}
	if !channelAlive(dir) {
		t.Fatal("the helper does not answer on its socket")
	}
	conn, ok := dialChannel(context.Background(), dir)
	if !ok {
		t.Fatal("dialChannel found no helper")
	}
	_ = conn.Close()
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(hostPort)))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte("ping"))
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ping" {
		t.Errorf("echo = %q, %v", buf, err)
	}
	_ = c.Close()
	if data, _ := os.ReadFile(filepath.Join(dir, chanPIDFile)); string(data) != strconv.Itoa(pid) {
		t.Errorf("pid file = %q, want %d", data, pid)
	}

	stopChannel(dir)
	if channelAlive(dir) {
		t.Error("the helper survived stopChannel")
	}
	for _, f := range []string{chanSockPath(dir), filepath.Join(dir, chanPIDFile), filepath.Join(dir, chanReadyFile)} {
		if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left behind", f)
		}
	}
	stopChannel(dir) // nothing to stop is fine
	if _, ok := dialChannel(context.Background(), dir); ok {
		t.Error("dialChannel connected to nothing")
	}
}

func TestExecChannelStartFailures(t *testing.T) {
	dir := shortDir(t)
	ch := execChannel{exe: os.Args[0], env: []string{envFakeRemoteChan + "=1"}}
	// The helper reports a port it cannot bind.
	taken, _ := net.Listen("tcp", "127.0.0.1:0")
	defer func() { _ = taken.Close() }()
	busy := taken.Addr().(*net.TCPAddr).Port
	if _, err := ch.Start(context.Background(), dir, channelGuest{kind: "libvirt", name: "web", os: "linux"}, []config.Forward{{Host: busy, Guest: 80}}); err == nil || !strings.Contains(err.Error(), strconv.Itoa(busy)) {
		t.Errorf("busy port = %v", err)
	}
	// A helper that dies before reporting.
	dying := execChannel{exe: "false"}
	if _, err := dying.Start(context.Background(), dir, channelGuest{kind: "libvirt", name: "web", os: "linux"}, []config.Forward{{Host: 1, Guest: 1}}); err == nil || !strings.Contains(err.Error(), "exited") {
		t.Errorf("dying helper = %v", err)
	}
	silent := execChannel{exe: os.Args[0], env: []string{envFakeRemoteChan + "=silent"}}
	// One that never reports is abandoned when the context ends.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := (silent).Start(ctx, dir, channelGuest{kind: "libvirt", name: "web", os: "linux"}, []config.Forward{{Host: 1, Guest: 1}}); err == nil {
		t.Error("a silent helper was accepted")
	}
	// One that never reports within the timeout.
	old := chanReadyTimeout
	chanReadyTimeout = 100 * time.Millisecond
	defer func() { chanReadyTimeout = old }()
	if _, err := (silent).Start(context.Background(), dir, channelGuest{kind: "libvirt", name: "web", os: "linux"}, []config.Forward{{Host: 1, Guest: 1}}); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Errorf("timeout = %v", err)
	}
	// A binary that cannot start.
	if _, err := (execChannel{exe: filepath.Join(dir, "nope")}).Start(context.Background(), dir, channelGuest{kind: "libvirt", name: "web", os: "linux"}, nil); err == nil {
		t.Error("a missing helper was accepted")
	}
	// A TMPDIR too long for a unix socket is refused with its length.
	long := filepath.Join(dir, strings.Repeat("d", 120))
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", filepath.Join(dir, strings.Repeat("t", 120)))
	if _, err := ch.Start(context.Background(), long, channelGuest{kind: "libvirt", name: "web", os: "linux"}, nil); err == nil || !strings.Contains(err.Error(), "unix socket limit") {
		t.Errorf("long path = %v", err)
	}
}

// With a helper running, every command goes through its socket, not through a
// console of its own; the guest's stop ends the helper.
func TestRemoteCommandsUseTheHelperAndStopEndsIt(t *testing.T) {
	home := shortDir(t)
	fake := newFakeRemoteHost()
	b := newTestRemoteBackend(home, fake, "ann", time.Hour)
	b.now = func() time.Time { return time.Unix(1_700_000_000, 0) }
	b.chans = execChannel{exe: os.Args[0], env: []string{envFakeRemoteChan + "=1"}}
	ctx := context.Background()
	spec := rSpec(t, "web")
	spec.Config.Ports = []config.Port{{Host: config.Single(freeTCPPort(t)), Guest: config.Single(echoListener(t))}}
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	dir := b.dir("web")
	if !channelAlive(dir) {
		t.Fatal("up must leave the helper running")
	}
	before := fake.dialCountNow()
	res, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"sh", "-c", "echo via-helper"}})
	if err != nil || res.ExitCode != 0 || string(res.Stdout) != "via-helper\n" {
		t.Fatalf("exec = %+v, %v", res, err)
	}
	if got := fake.dialCountNow(); got != before {
		t.Errorf("exec opened the console itself (%d -> %d dials) instead of using the helper", before, got)
	}
	// A second up finds the helper alive and starts no second one.
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}

	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if channelAlive(dir) {
		t.Error("stop left the helper running")
	}
	// Delete also ends a helper that is running.
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if !channelAlive(dir) {
		t.Fatal("restart must bring the helper back")
	}
	if err := b.Delete(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if channelAlive(dir) {
		t.Error("delete left the helper running")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Error("the record must go")
	}
}

// A record directory too deep for a unix socket gets a short socket path under
// the temp directory, and the helper works from there.
func TestExecChannelUsesAShortSocketForALongRecordDirectory(t *testing.T) {
	dir := filepath.Join(shortDir(t), strings.Repeat("d", 120))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := chanSockPath(dir)
	if len(sock) >= maxChanSockPath || filepath.Dir(filepath.Dir(sock)) != filepath.Clean(os.TempDir()) {
		t.Fatalf("socket path = %q (%d bytes)", sock, len(sock))
	}
	if chanSockPath(dir) != sock || chanSockPath(dir+"x") == sock {
		t.Error("the fallback path must be stable per directory and differ between directories")
	}
	ch := execChannel{exe: os.Args[0], env: []string{envFakeRemoteChan + "=1"}}
	if _, err := ch.Start(context.Background(), dir, channelGuest{kind: "libvirt", name: "web", os: "linux"}, []config.Forward{{Host: freeTCPPort(t), Guest: echoListener(t)}}); err != nil {
		t.Fatal(err)
	}
	if !channelAlive(dir) {
		t.Fatal("the helper does not answer on the fallback socket")
	}
	if c, ok := dialChannel(context.Background(), dir); !ok {
		t.Error("dialChannel cannot find the helper")
	} else {
		_ = c.Close()
	}
	stopChannel(dir)
	if channelAlive(dir) {
		t.Error("the helper survived")
	}
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Error("the fallback socket is left behind")
	}
}

// A console can swallow what is written just after it attaches, so the helper
// asks again instead of failing on the first unanswered ping.
func TestAgentFeaturesRetriesUntilTheAgentAnswers(t *testing.T) {
	tries := 0
	c := agent.Client{Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
		tries++
		if tries < 3 {
			return nil, errors.New("console not attached yet")
		}
		return agentDial(ctx, "web")
	}}
	feats, err := agentFeatures(context.Background(), c, 30*time.Second)
	if err != nil || !slices.Contains(feats, agent.FeatureTunnel) || tries != 3 {
		t.Fatalf("features = %v, %v after %d tries", feats, err, tries)
	}
	dead := agent.Client{Dial: func(context.Context) (io.ReadWriteCloser, error) { return nil, errors.New("no console") }}
	if _, err := agentFeatures(context.Background(), dead, 600*time.Millisecond); err == nil || !strings.Contains(err.Error(), "no console") {
		t.Errorf("a console that never works = %v", err)
	}
}

// A fallback socket directory that is open to other users is refused, so a
// local attacker cannot pre-bind the socket the commands dial.
func TestEnsureSockDirRefusesAnOpenDirectory(t *testing.T) {
	base := t.TempDir()
	d := filepath.Join(base, "bkc-test")
	if err := os.Mkdir(d, 0o755); err != nil { //nolint:gosec // the unsafe mode is the point
		t.Fatal(err)
	}
	if err := os.Chmod(d, 0o755); err != nil { //nolint:gosec // the unsafe mode is the point
		t.Fatal(err)
	}
	if err := ensureSockDir(filepath.Join(d, "x.sock")); err == nil {
		t.Fatal("a group- or world-accessible socket directory must be refused")
	}
	if err := os.Chmod(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ensureSockDir(filepath.Join(d, "x.sock")); err != nil {
		t.Fatalf("a private directory must be accepted: %v", err)
	}
}
