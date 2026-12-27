// Package vzhost is the logic of the per-VM host process: it serves the control
// socket, forwards exec to the guest agent and runs the stop sequence. The
// Virtualization framework sits behind the Machine interface (implemented in
// cmd/backroom-vzhost with cgo), so everything here is unit-tested on any OS.
package vzhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/vzctl"
)

// Guest states reported by Machine.State.
const (
	StateRunning = "running"
	StatePaused  = "paused"
	StateStopped = "stopped"
	StateError   = "error"
)

// ErrNoFrame is what Machine.Screenshot returns until the guest's display has
// reached the host process.
var ErrNoFrame = errors.New("the guest has not drawn a frame yet")

// frameWait bounds the wait for that first frame. The display is attached when
// the guest starts, so only a guest that has not drawn yet makes it run out.
const frameWait = 10 * time.Second

// Machine is one running guest.
type Machine interface {
	// State returns running, stopped, error or a transitional name.
	State() string
	// RequestStop presses the guest's power button. It reports whether the
	// request could be made, not whether the guest acts on it: a macOS guest at
	// its desktop asks its user to confirm, and at its login window does nothing.
	RequestStop() (bool, error)
	// ForceStop powers the guest off immediately.
	ForceStop() error
	// Dial opens a connection to a guest vsock port.
	Dial(ctx context.Context, port uint32) (net.Conn, error)
	// Screenshot renders the guest display to PNG, offscreen. It returns
	// ErrNoFrame at once while there is nothing to render.
	Screenshot() ([]byte, error)
	// Key presses one key with the given modifier flags.
	Key(k vzctl.Key, flags uint64) error
	// Stopped is closed when the guest has stopped or failed.
	Stopped() <-chan struct{}
	// Pause freezes the guest, keeping its memory. Resume continues it.
	Pause() error
	Resume() error
	// SaveState writes the memory and device state of a paused guest to path.
	// The guest is unchanged afterwards.
	SaveState(path string) error
	// Pointer moves (click false) or clicks (click true) at guest pixel x, y.
	Pointer(click bool, x, y int) error
}

// Host serves one Machine.
type Host struct {
	M Machine
	// Grace is how long a clean shutdown may take before ForceStop. Poll is
	// how often the state is checked meanwhile.
	Grace, Poll time.Duration
	// Shutdown is the command that has the guest shut itself down, run by its
	// agent. Empty means that only RequestStop can ask the guest.
	Shutdown []string
	// FrameWait is how long a screenshot waits for the guest's first frame.
	FrameWait time.Duration

	once sync.Once
	done chan struct{}
	init sync.Once
}

func (h *Host) ch() chan struct{} {
	h.init.Do(func() { h.done = make(chan struct{}) })
	return h.done
}

// Done is closed when the guest has stopped.
func (h *Host) Done() <-chan struct{} { return h.ch() }

// Finish marks the guest as stopped. It is safe to call more than once.
func (h *Host) Finish() { h.once.Do(func() { close(h.ch()) }) }

// Serve answers requests on l until it is closed.
func (h *Host) Serve(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go h.handle(c)
	}
}

func (h *Host) handle(c net.Conn) {
	defer func() { _ = c.Close() }()
	var req vzctl.Request
	if err := vzctl.ReadFrame(c, &req); err != nil {
		return
	}
	resp := h.Dispatch(req)
	_ = vzctl.WriteFrame(c, resp)
	if req.Op == vzctl.OpSave && resp.OK {
		// The state is on disk and the caller has been told. The guest is
		// paused and its memory is saved, so the process ends with it: nothing
		// is left to shut down cleanly.
		h.Finish()
	}
}

// Dispatch executes one request.
func (h *Host) Dispatch(req vzctl.Request) vzctl.Response {
	switch req.Op {
	case vzctl.OpStatus:
		return vzctl.Response{OK: true, State: h.M.State()}
	case vzctl.OpStop:
		grace := h.Grace
		if req.GraceMS > 0 {
			grace = time.Duration(req.GraceMS) * time.Millisecond
		}
		go h.StopWithin(grace)
		return vzctl.Response{OK: true}
	case vzctl.OpScreenshot:
		png, err := h.screenshot()
		if err != nil {
			return vzctl.Response{Error: "screenshot: " + err.Error()}
		}
		return vzctl.Response{OK: true, PNG: png}
	case vzctl.OpInput:
		return h.input(req)
	case vzctl.OpPause:
		return h.setPaused(true)
	case vzctl.OpResume:
		return h.setPaused(false)
	case vzctl.OpSave:
		return h.save(req.Path)
	default:
		return vzctl.Response{Error: "unsupported op " + req.Op}
	}
}

// screenshot waits for the guest's first frame: without one there is no
// picture, only a black rectangle that looks like a guest with a dark screen.
func (h *Host) screenshot() ([]byte, error) {
	deadline := time.Now().Add(h.FrameWait)
	for {
		png, err := h.M.Screenshot()
		if !errors.Is(err, ErrNoFrame) || !time.Now().Before(deadline) {
			return png, err
		}
		time.Sleep(h.Poll)
	}
}

// setPaused pauses or resumes the guest. Doing either twice is a no-op, so the
// verbs are safe to repeat; a guest in any other state cannot do either.
func (h *Host) setPaused(pause bool) vzctl.Response {
	state := h.M.State()
	switch {
	case pause && state == StatePaused, !pause && state == StateRunning:
		return vzctl.Response{OK: true, State: state}
	case pause && state != StateRunning:
		return vzctl.Response{Error: "cannot pause a guest that is " + state}
	case !pause && state != StatePaused:
		return vzctl.Response{Error: "cannot resume a guest that is " + state}
	}
	op, do := "resume", h.M.Resume
	if pause {
		op, do = "pause", h.M.Pause
	}
	if err := do(); err != nil {
		return vzctl.Response{Error: op + ": " + err.Error()}
	}
	return vzctl.Response{OK: true, State: h.M.State()}
}

// save pauses a running guest and writes its state to path, through a
// temporary file that is synced and renamed so a crash never leaves a partial
// file under that name. If it fails the guest is resumed, so a failed save
// costs nothing.
func (h *Host) save(path string) vzctl.Response {
	if path == "" {
		return vzctl.Response{Error: "save: no state file given"}
	}
	state := h.M.State()
	wasRunning := state == StateRunning
	if !wasRunning && state != StatePaused {
		return vzctl.Response{Error: "cannot save a guest that is " + state}
	}
	if wasRunning {
		if err := h.M.Pause(); err != nil {
			return vzctl.Response{Error: "pause: " + err.Error()}
		}
	}
	tmp := path + ".tmp"
	err := h.M.SaveState(tmp)
	if err == nil {
		err = syncFile(tmp)
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		if wasRunning {
			_ = h.M.Resume()
		}
		return vzctl.Response{Error: "save: " + err.Error()}
	}
	return vzctl.Response{OK: true, State: StatePaused}
}

// syncFile flushes the file at path to stable storage.
func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // the state file the framework just wrote
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// ServeAgent proxies every connection accepted on l to the guest agent's vsock
// port, so the host side can use internal/agent.Client against a plain unix
// socket exactly like the Linux driver does. Until the agent is up the guest
// refuses the connection and the client sees it close, which Client.WaitReady
// treats as "not ready yet".
func (h *Host) ServeAgent(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go h.proxy(c)
	}
}

func (h *Host) proxy(c net.Conn) {
	defer func() { _ = c.Close() }()
	g, err := h.M.Dial(context.Background(), vzctl.AgentPort)
	if err != nil {
		return
	}
	defer func() { _ = g.Close() }()
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		done <- struct{}{}
	}
	go pipe(g, c)
	go pipe(c, g)
	<-done
}

// CheckPoint reports an error when pixel (x, y) is outside a w by h display.
func CheckPoint(x, y, w, h int) error {
	if x < 0 || y < 0 || x >= w || y >= h {
		return fmt.Errorf("point %d,%d is outside the %dx%d guest display", x, y, w, h)
	}
	return nil
}

const typeDelay = 15 * time.Millisecond

func (h *Host) input(req vzctl.Request) vzctl.Response {
	fail := func(err error) vzctl.Response { return vzctl.Response{Error: err.Error()} }
	switch req.Kind {
	case "key":
		k, flags, err := vzctl.ParseKey(req.Keys)
		if err != nil {
			return fail(err)
		}
		if err := h.M.Key(k, flags); err != nil {
			return fail(err)
		}
	case "type":
		for _, r := range req.Keys {
			k, err := vzctl.KeyForRune(r)
			if err != nil {
				return fail(err)
			}
			if err := h.M.Key(k, 0); err != nil {
				return fail(err)
			}
			time.Sleep(typeDelay)
		}
	case "click", "move":
		if err := h.M.Pointer(req.Kind == "click", req.X, req.Y); err != nil {
			return fail(err)
		}
	default:
		return vzctl.Response{Error: "unknown input kind " + req.Kind}
	}
	return vzctl.Response{OK: true}
}

// Stop shuts the guest down cleanly, forcing it off after Grace, then calls Finish.
func (h *Host) Stop() { h.StopWithin(h.Grace) }

// StopWithin is Stop with a caller-chosen grace period. It asks the guest's
// agent, and RequestStop only while the agent cannot be reached. The agent is
// asked again until it takes the command, because a guest that is still booting
// has no agent yet.
func (h *Host) StopWithin(grace time.Duration) {
	defer h.Finish()
	deadline := time.Now().Add(grace)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	if h.M.State() == StatePaused {
		_ = h.M.Resume() // a frozen guest cannot act on a shutdown request
	}
	for asked, requested := false, false; time.Now().Before(deadline); time.Sleep(h.Poll) {
		if h.M.State() == StateStopped {
			return
		}
		if !asked {
			asked = h.askAgent(ctx)
		}
		if !asked && !requested {
			if requested, _ = h.M.RequestStop(); !requested {
				break
			}
		}
	}
	_ = h.M.ForceStop()
}

// agentWait bounds one attempt of askAgent, so that an agent that hangs does
// not keep StopWithin from RequestStop.
const agentWait = 5 * time.Second

// askAgent has the guest's agent run Shutdown. It reports whether the guest may
// have got the command. macOS ends the agent before it can answer, so once the
// agent has answered a ping, a connection that breaks counts as asked: asking
// in another way, or cutting the power, would disturb the shutdown under way.
func (h *Host) askAgent(ctx context.Context) bool {
	if len(h.Shutdown) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, agentWait)
	defer cancel()
	c := agent.Client{Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
		return h.M.Dial(ctx, vzctl.AgentPort)
	}}
	if c.Ping(ctx) != nil {
		return false
	}
	resp, err := c.Exec(ctx, h.Shutdown, nil, "", "")
	if resp.Error != "" { // the agent could not run it
		return false
	}
	return err != nil || resp.ExitCode == 0
}
