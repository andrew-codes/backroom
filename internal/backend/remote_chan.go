//go:build linux || darwin

package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/portfwd"
	"github.com/andrew-codes/backroom/internal/remote"
)

// remotePortsAvailable says whether this build can forward ports to remote
// guests. It needs a detached helper process and a unix socket, so Windows
// hosts get a typed not-supported error instead (decision 0037). A variable so
// a test can cover the refusal on every OS.
var remotePortsAvailable = true

// RemoteChannelCommand is the hidden backroom command that holds a remote
// guest's agent channel open: it owns the guest's console connection, serves
// every other backroom command through it and binds the guest's `ports` on
// 127.0.0.1. `backroom up` starts it and it ends with the guest.
const RemoteChannelCommand = "__remotechan"

// Files in the guest's record directory.
const (
	chanSockFile  = "chan.sock"
	chanPIDFile   = "chan.pid"
	chanReadyFile = "chan.ready"
	chanLogFile   = "chan.log"
)

// chanReadyTimeout is how long Start waits for the helper to bind and to prove
// the agent supports tunnels; reaching the guest through a hypervisor takes a
// round trip or several.
var chanReadyTimeout = 90 * time.Second

// chanWatch is how often the helper checks that its guest still runs.
var chanWatch = 10 * time.Second

// remoteChannel starts and stops the helper of one guest.
type remoteChannel interface {
	// Start runs the helper for the guest and returns its pid once the ports
	// are bound and the guest agent has been seen to support them.
	Start(ctx context.Context, dir string, guest channelGuest, forwards []config.Forward) (int, error)
}

// execChannel re-runs the backroom binary as the helper. exe and env override
// the command; tests point them at a stand-in.
type execChannel struct {
	exe string
	env []string
}

var _ remoteChannel = execChannel{}

// maxChanSockPath is the shortest sun_path limit, less the NUL.
const maxChanSockPath = 100

// chanSockPath is where the helper of the guest in dir listens: in dir, unless
// that path is too long for a unix socket (a long home, user or guest name),
// then a short name derived from dir in a per-user 0700 directory under the
// temp directory (see ensureSockDir). The socket is mode 0600 either way.
func chanSockPath(dir string) string {
	if p := filepath.Join(dir, chanSockFile); len(p) < maxChanSockPath {
		return p
	}
	sum := sha256.Sum256([]byte(dir))
	return filepath.Join(os.TempDir(), "bkc-"+strconv.Itoa(os.Geteuid()), hex.EncodeToString(sum[:8])+".sock")
}

// ensureSockDir makes the directory of sock if it is a per-user fallback
// directory, and refuses one that is not a real directory owned by this user
// and closed to others, so no other local user can pre-bind or read the socket.
func ensureSockDir(sock string) error {
	d := filepath.Dir(sock)
	if !strings.HasPrefix(filepath.Base(d), "bkc-") {
		return nil
	}
	if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	fi, err := os.Lstat(d)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || !ok || int(st.Uid) != os.Geteuid() || fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is not a private directory owned by this user", d)
	}
	return nil
}

// ownSocket reports whether sock is a unix socket owned by this user. Another
// user's socket is never dialed: it could capture commands and copied files.
func ownSocket(sock string) bool {
	fi, err := os.Lstat(sock)
	if err != nil || fi.Mode().Type() != os.ModeSocket {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}

// Start implements remoteChannel.
func (c execChannel) Start(ctx context.Context, dir string, guest channelGuest, forwards []config.Forward) (int, error) {
	sock := chanSockPath(dir)
	if len(sock) >= maxChanSockPath {
		return 0, fmt.Errorf("socket path %q is %d bytes, over the %d-byte unix socket limit; set TMPDIR to a shorter directory", sock, len(sock), maxChanSockPath)
	}
	if err := ensureSockDir(sock); err != nil {
		return 0, err
	}
	exe := c.exe
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return 0, err
		}
	}
	ready, logPath := filepath.Join(dir, chanReadyFile), filepath.Join(dir, chanLogFile)
	_ = os.Remove(ready)
	_ = os.Remove(sock)
	_ = os.Remove(logPath)
	args := []string{RemoteChannelCommand, "-kind", guest.kind, "-name", guest.name, "-guest-os", guest.os, "-sock", sock, "-ready", ready}
	for _, f := range forwards {
		args = append(args, "-forward", portfwd.FormatForward(portfwd.Forward{Host: f.Host, Guest: f.Guest, Protocol: f.Protocol}))
	}
	pid, exited, err := startDetached(exe, args, c.env, logPath)
	if err != nil {
		return 0, err
	}
	if err := os.WriteFile(filepath.Join(dir, chanPIDFile), []byte(strconv.Itoa(pid)), 0o600); err != nil {
		killPID(pid)
		return 0, err
	}
	deadline := time.After(chanReadyTimeout)
	for {
		if data, err := os.ReadFile(ready); err == nil { //nolint:gosec // inside the vm dir
			msg := strings.TrimSpace(string(data))
			if msg == "ok" {
				return pid, nil
			}
			killPID(pid)
			return 0, errors.New(strings.TrimPrefix(msg, "error: "))
		}
		select {
		case <-exited:
			return 0, errors.New("the port forwarding helper exited: " + tail(logPath))
		case <-ctx.Done():
			killPID(pid)
			return 0, ctx.Err()
		case <-deadline:
			killPID(pid)
			return 0, fmt.Errorf("the port forwarding helper was not ready within %s: %s", chanReadyTimeout, tail(logPath))
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// channelAlive reports whether the helper of the guest in dir answers.
func channelAlive(dir string) bool {
	sock := chanSockPath(dir)
	if !ownSocket(sock) {
		return false
	}
	c, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// dialChannel connects to the helper's socket, if there is a live helper.
func dialChannel(ctx context.Context, dir string) (net.Conn, bool) {
	sock := chanSockPath(dir)
	if !ownSocket(sock) {
		return nil, false
	}
	d := net.Dialer{Timeout: 2 * time.Second}
	c, err := d.DialContext(ctx, "unix", sock)
	if err != nil {
		return nil, false
	}
	return c, true
}

// stopChannel ends the helper of the guest in dir and removes its files. It
// signals only a helper that still answers on its socket, so a pid file left
// by a crash never points at an unrelated process.
func stopChannel(dir string) {
	if channelAlive(dir) {
		if data, err := os.ReadFile(filepath.Join(dir, chanPIDFile)); err == nil { //nolint:gosec // inside the vm dir
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGTERM)
				for range 150 {
					if !channelAlive(dir) {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if channelAlive(dir) {
					killPID(pid)
				}
			}
		}
	}
	_ = os.Remove(chanSockPath(dir))
	for _, f := range []string{chanPIDFile, chanReadyFile} {
		_ = os.Remove(filepath.Join(dir, f))
	}
}

// chanOptions are the helper's settings.
type chanOptions struct {
	Name     string
	GuestOS  string
	Sock     string
	Ready    string
	Forwards []portfwd.Forward
	// Idle is how long the console is kept with nothing in flight (zero means
	// agentmux.DefaultIdle) and Watch how often the guest is checked.
	Idle  time.Duration
	Watch time.Duration
	// PingEvery is agent.Client.PingEvery, for the tunnels and the console.
	PingEvery time.Duration
}

// RunRemoteChannel is the body of the hidden command: it reads the settings
// from args (the flags the launcher writes), opens the hypervisor from the same
// environment and credentials as every other command, and serves until ctx
// ends or the guest is gone.
func RunRemoteChannel(ctx context.Context, args []string, stderr io.Writer) error {
	return runRemoteChannel(ctx, args, stderr, func(kind, _ string) (remote.Host, error) {
		src := remote.SystemSource()
		p, err := remote.LoadProfile(src, kind)
		if err != nil {
			return nil, err
		}
		return remote.Open(p, src)
	})
}

// runRemoteChannel is RunRemoteChannel with the hypervisor opener replaced, so
// a test can run the real helper against a fake host.
func runRemoteChannel(ctx context.Context, args []string, stderr io.Writer, open func(kind, name string) (remote.Host, error)) error {
	fs := flag.NewFlagSet(RemoteChannelCommand, flag.ContinueOnError)
	fs.SetOutput(stderr)
	kind := fs.String("kind", "", "proxmox or libvirt")
	var o chanOptions
	fs.StringVar(&o.Name, "name", "", "guest name")
	fs.StringVar(&o.GuestOS, "guest-os", image.OSLinux, "linux or windows")
	fs.StringVar(&o.Sock, "sock", "", "unix socket the other commands connect to")
	fs.StringVar(&o.Ready, "ready", "", "file written once serving, or with the error")
	var fws forwardFlags
	fs.Var(&fws, "forward", "host:guest[/proto], repeatable")
	if err := fs.Parse(args); err != nil {
		return err
	}
	o.Forwards = fws
	if *kind == "" || o.Name == "" || o.Sock == "" {
		return errors.New("remotechan: -kind, -name and -sock are required")
	}
	host, err := open(*kind, o.Name)
	if err != nil {
		return writeChanReady(o.Ready, err)
	}
	o.Watch = chanWatch
	return serveChannel(ctx, host, o)
}

type forwardFlags []portfwd.Forward

func (f *forwardFlags) String() string { return fmt.Sprint(*f) }

func (f *forwardFlags) Set(v string) error {
	fw, err := portfwd.ParseForward(v)
	if err != nil {
		return err
	}
	*f = append(*f, fw)
	return nil
}

// writeChanReady reports the helper's outcome to the launcher and returns err
// so the caller can end with it. A nil err writes "ok".
func writeChanReady(path string, err error) error {
	if path == "" {
		return err
	}
	msg := "ok\n"
	if err != nil {
		msg = "error: " + strings.ReplaceAll(err.Error(), "\n", " ") + "\n"
	}
	tmp := path + ".tmp"
	if werr := os.WriteFile(tmp, []byte(msg), 0o600); werr == nil {
		_ = os.Rename(tmp, path)
	}
	return err
}

// agentReadyTimeout is how long the helper keeps asking the agent what it
// supports. A console can swallow the first bytes written after it attaches,
// so one ping may go unanswered; WaitReady-style retries settle that.
var agentReadyTimeout = 90 * time.Second

// agentFeatures pings until the agent answers, with a short timeout per try,
// and returns the features it advertises.
func agentFeatures(ctx context.Context, c agent.Client, total time.Duration) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, total)
	defer cancel()
	var last error
	for {
		tctx, tcancel := context.WithTimeout(ctx, 5*time.Second)
		feats, err := c.Features(tctx)
		tcancel()
		if err == nil {
			return feats, nil
		}
		last = err
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("no answer after %s: %w", total, last)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// serveChannel holds the guest's console through a broker, serves the other
// commands on o.Sock and forwards o.Forwards through tunnels.
func serveChannel(ctx context.Context, host remote.Host, o chanOptions) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	client := agent.Client{Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
		return host.DialAgent(ctx, o.Name)
	}}
	if o.GuestOS == image.OSWindows {
		client.Chunk = agent.COMChunk
	}
	client.PingEvery = o.PingEvery
	client, broker := shareConsole(client, o.Idle)
	defer broker.Close()

	if err := ensureSockDir(o.Sock); err != nil {
		return writeChanReady(o.Ready, err)
	}
	_ = os.Remove(o.Sock)
	l, err := net.Listen("unix", o.Sock)
	if err != nil {
		return writeChanReady(o.Ready, fmt.Errorf("listen on %s: %w", o.Sock, err))
	}
	defer func() { _ = os.Remove(o.Sock) }()
	if err := os.Chmod(o.Sock, 0o600); err != nil {
		_ = l.Close()
		return writeChanReady(o.Ready, err)
	}
	go func() { _ = broker.Serve(ctx, l) }()

	if len(o.Forwards) > 0 {
		feats, err := agentFeatures(ctx, client, agentReadyTimeout)
		if err != nil {
			return writeChanReady(o.Ready, fmt.Errorf("reach the guest agent: %w", err))
		}
		if !slices.Contains(feats, agent.FeatureTunnel) {
			return writeChanReady(o.Ready, errors.New("the guest agent in this image does not support port forwarding over the channel; rebuild the image with a newer backroom"))
		}
		f, err := portfwd.StartDial(o.Forwards, func(ctx context.Context, proto string, port int) (io.ReadWriteCloser, error) {
			return client.Tunnel(ctx, port, proto)
		})
		if err != nil {
			return writeChanReady(o.Ready, err)
		}
		defer f.Close()
	}
	if err := writeChanReady(o.Ready, nil); err != nil {
		return err
	}

	if o.Watch <= 0 {
		<-ctx.Done()
		return nil
	}
	tick := time.NewTicker(o.Watch)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			g, err := host.Get(ctx, o.Name)
			if errors.Is(err, remote.ErrNotFound) || (err == nil && g.State != remote.StateRunning) {
				return nil // the guest stopped or was deleted: nothing left to forward to
			}
		}
	}
}
