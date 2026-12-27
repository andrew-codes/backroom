package vzhost

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/vzctl"
)

type fakeMachine struct {
	mu          sync.Mutex
	state       string
	canRequest  bool
	stopsOnReq  bool
	forced      bool
	keys        []vzctl.Key
	flags       []uint64
	pointer     [3]int
	clicked     bool
	shot        []byte
	framesIn    int // Screenshot returns ErrNoFrame this many times first
	err         error
	dial        func() (net.Conn, error)
	requestedAt int
	pauses      int
	resumes     int
	stoppedCh   chan struct{}
	closeOnce   sync.Once
	saveErr     error
	saved       []string
}

func (f *fakeMachine) State() string { f.mu.Lock(); defer f.mu.Unlock(); return f.state }
func (f *fakeMachine) RequestStop() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requestedAt++
	if f.stopsOnReq {
		f.markStopped()
	}
	return f.canRequest, nil
}
func (f *fakeMachine) ForceStop() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forced = true
	f.markStopped()
	return f.err
}

// markStopped must be called with f.mu held.
func (f *fakeMachine) markStopped() {
	f.state = StateStopped
	if f.stoppedCh != nil {
		f.closeOnce.Do(func() { close(f.stoppedCh) })
	}
}
func (f *fakeMachine) Stopped() <-chan struct{} { return f.stoppedCh }
func (f *fakeMachine) Dial(context.Context, uint32) (net.Conn, error) {
	f.mu.Lock()
	d := f.dial
	f.mu.Unlock()
	if d == nil {
		return nil, errors.New("no agent")
	}
	return d()
}
func (f *fakeMachine) setDial(d func() (net.Conn, error)) {
	f.mu.Lock()
	f.dial = d
	f.mu.Unlock()
}
func (f *fakeMachine) Pause() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.pauses++
	f.state = StatePaused
	return nil
}
func (f *fakeMachine) Resume() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.resumes++
	f.state = StateRunning
	return nil
}
func (f *fakeMachine) SaveState(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	f.saved = append(f.saved, path)
	return os.WriteFile(path, []byte("memory"), 0o600)
}
func (f *fakeMachine) Screenshot() ([]byte, error) {
	if f.framesIn > 0 {
		f.framesIn--
		return nil, ErrNoFrame
	}
	return f.shot, f.err
}
func (f *fakeMachine) Key(k vzctl.Key, fl uint64) error {
	f.keys = append(f.keys, k)
	f.flags = append(f.flags, fl)
	return f.err
}
func (f *fakeMachine) Pointer(click bool, x, y int) error {
	f.clicked, f.pointer = click, [3]int{x, y, 1}
	return f.err
}

func newHost(m *fakeMachine) *Host {
	return &Host{M: m, Grace: 200 * time.Millisecond, Poll: 5 * time.Millisecond}
}

func TestStatusAndUnknownOp(t *testing.T) {
	h := newHost(&fakeMachine{state: StateRunning})
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpStatus}); !r.OK || r.State != StateRunning {
		t.Errorf("status: %+v", r)
	}
	if r := h.Dispatch(vzctl.Request{Op: "bogus"}); r.OK {
		t.Error("unknown op should fail")
	}
}

func TestScreenshot(t *testing.T) {
	m := &fakeMachine{shot: []byte("png")}
	h := newHost(m)
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpScreenshot}); !r.OK || string(r.PNG) != "png" {
		t.Errorf("%+v", r)
	}
	m.err = errors.New("boom")
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpScreenshot}); r.OK || !strings.Contains(r.Error, "boom") {
		t.Errorf("%+v", r)
	}
}

// A screenshot must never pass off a missing picture as a black one (the ask
// behind decision 0078): it waits for the guest's first frame, then says that
// there is none.
func TestScreenshotWaitsForTheFirstFrame(t *testing.T) {
	m := &fakeMachine{shot: []byte("png"), framesIn: 3}
	h := newHost(m)
	h.FrameWait = time.Minute
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpScreenshot}); !r.OK || string(r.PNG) != "png" {
		t.Errorf("a frame that arrives during the wait: %+v", r)
	}
	m.framesIn = 1 << 30
	h.FrameWait = 20 * time.Millisecond
	r := h.Dispatch(vzctl.Request{Op: vzctl.OpScreenshot})
	if r.OK || len(r.PNG) != 0 || r.Error != "screenshot: the guest has not drawn a frame yet" {
		t.Errorf("no frame in time: %+v", r)
	}
}

func TestInput(t *testing.T) {
	m := &fakeMachine{}
	h := newHost(m)
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpInput, Kind: "type", Keys: "Hi!"}); !r.OK || len(m.keys) != 3 || !m.keys[0].Shift {
		t.Errorf("type: %+v keys=%v", r, m.keys)
	}
	m.keys = nil
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpInput, Kind: "key", Keys: "cmd+q"}); !r.OK || len(m.keys) != 1 || m.flags[len(m.flags)-1] != vzctl.ModCommand {
		t.Errorf("key: %+v", r)
	}
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpInput, Kind: "click", X: 10, Y: 20}); !r.OK || !m.clicked || m.pointer != [3]int{10, 20, 1} {
		t.Errorf("click: %+v %v", r, m.pointer)
	}
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpInput, Kind: "move", X: 1, Y: 2}); !r.OK || m.clicked {
		t.Errorf("move: %+v", r)
	}
	for _, req := range []vzctl.Request{
		{Op: vzctl.OpInput, Kind: "wiggle"},
		{Op: vzctl.OpInput, Kind: "key", Keys: "nonsense"},
		{Op: vzctl.OpInput, Kind: "type", Keys: "é"},
	} {
		if r := h.Dispatch(req); r.OK {
			t.Errorf("%+v should fail", req)
		}
	}
	m.err = errors.New("dead")
	for _, req := range []vzctl.Request{
		{Op: vzctl.OpInput, Kind: "key", Keys: "a"},
		{Op: vzctl.OpInput, Kind: "type", Keys: "a"},
		{Op: vzctl.OpInput, Kind: "click"},
	} {
		if r := h.Dispatch(req); r.OK || r.Error != "dead" {
			t.Errorf("%+v: %+v", req, r)
		}
	}
}

func TestAgentProxy(t *testing.T) {
	m := &fakeMachine{}
	m.setDial(func() (net.Conn, error) {
		c, s := net.Pipe()
		go func() { _ = agent.Serve(context.Background(), s); _ = s.Close() }()
		return c, nil
	})
	h := newHost(m)
	sock := filepath.Join(t.TempDir(), "agent.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	defer func() { _ = l.Close() }()
	go h.ServeAgent(l)

	cl := agent.Client{Socket: sock}
	if err := cl.Ping(context.Background()); err != nil {
		t.Fatalf("ping through proxy: %v", err)
	}
	resp, err := cl.Exec(context.Background(), []string{"sh", "-c", "echo hi; exit 4"}, nil, "", "")
	if err != nil || resp.ExitCode != 4 || strings.TrimSpace(string(resp.Stdout)) != "hi" {
		t.Errorf("exec through proxy: %+v %v", resp, err)
	}

	// Guest not listening yet: the proxied connection closes and the client errors.
	m.setDial(func() (net.Conn, error) { return nil, errors.New("no agent") })
	if err := cl.Ping(context.Background()); err == nil {
		t.Error("ping must fail while the guest agent is down")
	}
}

func TestStopSequences(t *testing.T) {
	// Clean shutdown within the grace period.
	m := &fakeMachine{state: StateRunning, canRequest: true, stopsOnReq: true}
	h := newHost(m)
	h.Stop()
	select {
	case <-h.Done():
	default:
		t.Fatal("Done not closed")
	}
	if m.forced {
		t.Error("clean stop must not force")
	}
	// Guest ignores the request: forced after Grace.
	m = &fakeMachine{state: StateRunning, canRequest: true}
	h = newHost(m)
	h.Stop()
	if !m.forced {
		t.Error("want ForceStop after grace")
	}
	// Request not possible: forced immediately. Finish twice is harmless.
	m = &fakeMachine{state: StateRunning}
	h = newHost(m)
	h.Stop()
	h.Finish()
	if !m.forced {
		t.Error("want ForceStop")
	}
	m = &fakeMachine{state: StateRunning, err: errors.New("x")}
	newHost(m).Stop()
}

func TestStopOpAndServeOverSocket(t *testing.T) {
	m := &fakeMachine{state: StateRunning, canRequest: true, stopsOnReq: true}
	h := newHost(m)
	sock := filepath.Join(t.TempDir(), "c.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	go h.Serve(l)
	resp, err := vzctl.Call(sock, vzctl.Request{Op: vzctl.OpStatus})
	if err != nil || resp.State != StateRunning {
		t.Fatalf("status over socket: %v %+v", err, resp)
	}
	if resp, err = vzctl.Call(sock, vzctl.Request{Op: vzctl.OpStop}); err != nil || !resp.OK {
		t.Fatalf("stop: %v %+v", err, resp)
	}
	select {
	case <-h.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("host did not finish after stop")
	}
	_ = l.Close()
}

func TestDispatchStopHonoursGrace(t *testing.T) {
	m := &fakeMachine{state: StateRunning, canRequest: true} // ignores the request
	h := newHost(m)
	h.Grace = time.Hour // would hang the test if the request's grace were ignored
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpStop, GraceMS: 20}); !r.OK {
		t.Fatalf("stop: %+v", r)
	}
	select {
	case <-h.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("stop ignored the requested grace")
	}
	if !m.forced {
		t.Error("want ForceStop after the requested grace")
	}
}

func TestCheckPoint(t *testing.T) {
	for _, c := range []struct {
		x, y int
		ok   bool
	}{{0, 0, true}, {1279, 799, true}, {1280, 0, false}, {0, 800, false}, {-1, 5, false}, {5, -1, false}} {
		err := CheckPoint(c.x, c.y, 1280, 800)
		if (err == nil) != c.ok {
			t.Errorf("CheckPoint(%d,%d) = %v, ok want %v", c.x, c.y, err, c.ok)
		}
	}
}

func TestPauseAndResume(t *testing.T) {
	m := &fakeMachine{state: StateRunning}
	h := newHost(m)
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpPause}); !r.OK || r.State != StatePaused || m.pauses != 1 {
		t.Fatalf("pause: %+v pauses=%d", r, m.pauses)
	}
	// Repeating either verb changes nothing.
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpPause}); !r.OK || m.pauses != 1 {
		t.Errorf("second pause: %+v pauses=%d", r, m.pauses)
	}
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpResume}); !r.OK || r.State != StateRunning || m.resumes != 1 {
		t.Fatalf("resume: %+v resumes=%d", r, m.resumes)
	}
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpResume}); !r.OK || m.resumes != 1 {
		t.Errorf("second resume: %+v resumes=%d", r, m.resumes)
	}
}

func TestPauseResumeNeedTheRightState(t *testing.T) {
	for _, tc := range []struct {
		op, state, want string
	}{
		{vzctl.OpPause, StateStopped, "cannot pause a guest that is stopped"},
		{vzctl.OpResume, StateStopped, "cannot resume a guest that is stopped"},
		{vzctl.OpPause, "starting", "cannot pause a guest that is starting"},
	} {
		h := newHost(&fakeMachine{state: tc.state})
		if r := h.Dispatch(vzctl.Request{Op: tc.op}); r.OK || r.Error != tc.want {
			t.Errorf("%s while %s: %+v, want error %q", tc.op, tc.state, r, tc.want)
		}
	}
}

func TestPauseResumeReportFrameworkErrors(t *testing.T) {
	h := newHost(&fakeMachine{state: StateRunning, err: errors.New("boom")})
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpPause}); r.OK || r.Error != "pause: boom" {
		t.Errorf("pause: %+v", r)
	}
	h = newHost(&fakeMachine{state: StatePaused, err: errors.New("boom")})
	if r := h.Dispatch(vzctl.Request{Op: vzctl.OpResume}); r.OK || r.Error != "resume: boom" {
		t.Errorf("resume: %+v", r)
	}
}

// A stop request must work on a paused guest, which cannot act on a shutdown
// request until it runs again.
func TestStopResumesAPausedGuest(t *testing.T) {
	m := &fakeMachine{state: StatePaused, canRequest: true, stopsOnReq: true}
	h := newHost(m)
	h.Stop()
	if m.resumes != 1 {
		t.Errorf("resumes = %d, want 1 before the shutdown request", m.resumes)
	}
	if m.forced {
		t.Error("a clean stop must not force")
	}
}

func TestSavePausesWritesAndEndsTheHost(t *testing.T) {
	m := &fakeMachine{state: StateRunning}
	h := newHost(m)
	path := filepath.Join(t.TempDir(), "state")
	r := h.Dispatch(vzctl.Request{Op: vzctl.OpSave, Path: path})
	if !r.OK || m.pauses != 1 || len(m.saved) != 1 || m.saved[0] != path+".tmp" {
		t.Fatalf("save: %+v pauses=%d saved=%v", r, m.pauses, m.saved)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "memory" {
		t.Errorf("state file: %q %v", b, err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("temporary file remains: %v", err)
	}
	if m.resumes != 0 {
		t.Error("a saved guest must stay paused")
	}
	select {
	case <-h.Done():
		t.Error("Dispatch must not end the host; the connection handler does after replying")
	default:
	}
}

func TestSaveOverTheSocketEndsTheHostAfterReplying(t *testing.T) {
	m := &fakeMachine{state: StateRunning}
	h := newHost(m)
	dir, err := os.MkdirTemp("/tmp", "bk")
	if err != nil {
		t.Skip("no /tmp")
	}
	defer func() { _ = os.RemoveAll(dir) }()
	sock := filepath.Join(dir, "c.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go h.Serve(l)
	resp, err := vzctl.Call(sock, vzctl.Request{Op: vzctl.OpSave, Path: filepath.Join(dir, "state")})
	if err != nil || !resp.OK {
		t.Fatalf("save: %v %+v", err, resp)
	}
	select {
	case <-h.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("host did not end after a successful save")
	}
	if m.forced || m.requestedAt != 0 {
		t.Error("a saved guest is not shut down; the process just ends")
	}
}

func TestSaveOfAPausedGuestKeepsItPaused(t *testing.T) {
	m := &fakeMachine{state: StatePaused}
	r := newHost(m).Dispatch(vzctl.Request{Op: vzctl.OpSave, Path: filepath.Join(t.TempDir(), "state")})
	if !r.OK || m.pauses != 0 || m.resumes != 0 {
		t.Errorf("%+v pauses=%d resumes=%d", r, m.pauses, m.resumes)
	}
}

func TestSaveFailureResumesTheGuest(t *testing.T) {
	m := &fakeMachine{state: StateRunning, saveErr: errors.New("configuration not savable")}
	dir := t.TempDir()
	r := newHost(m).Dispatch(vzctl.Request{Op: vzctl.OpSave, Path: filepath.Join(dir, "state")})
	if r.OK || r.Error != "save: configuration not savable" {
		t.Errorf("got %+v", r)
	}
	if m.State() != StateRunning || m.resumes != 1 {
		t.Errorf("a failed save must leave the guest running: state %s resumes %d", m.State(), m.resumes)
	}
	// An already paused guest stays paused after a failed save.
	m = &fakeMachine{state: StatePaused, saveErr: errors.New("x")}
	if r := newHost(m).Dispatch(vzctl.Request{Op: vzctl.OpSave, Path: filepath.Join(dir, "state")}); r.OK || m.State() != StatePaused {
		t.Errorf("paused guest: %+v %s", r, m.State())
	}
}

func TestSaveRefusals(t *testing.T) {
	if r := newHost(&fakeMachine{state: StateRunning}).Dispatch(vzctl.Request{Op: vzctl.OpSave}); r.OK || !strings.Contains(r.Error, "no state file") {
		t.Errorf("no path: %+v", r)
	}
	for _, st := range []string{StateStopped, "starting", StateError} {
		m := &fakeMachine{state: st}
		if r := newHost(m).Dispatch(vzctl.Request{Op: vzctl.OpSave, Path: filepath.Join(t.TempDir(), "s")}); r.OK || r.Error != "cannot save a guest that is "+st {
			t.Errorf("%s: %+v", st, r)
		}
	}
	m := &fakeMachine{state: StateRunning, err: errors.New("boom")}
	if r := newHost(m).Dispatch(vzctl.Request{Op: vzctl.OpSave, Path: filepath.Join(t.TempDir(), "s")}); r.OK || r.Error != "pause: boom" {
		t.Errorf("pause failure: %+v", r)
	}
}

func TestSaveFailsWhenTheStateCannotBeSyncedOrMoved(t *testing.T) {
	dir := t.TempDir()
	// The destination is a non-empty directory, so the rename fails after the write succeeded.
	dst := filepath.Join(dir, "state")
	if err := os.MkdirAll(filepath.Join(dst, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	m := &fakeMachine{state: StateRunning}
	if r := newHost(m).Dispatch(vzctl.Request{Op: vzctl.OpSave, Path: dst}); r.OK || !strings.HasPrefix(r.Error, "save: ") {
		t.Errorf("rename failure: %+v", r)
	}
	if m.State() != StateRunning {
		t.Error("the guest must be resumed after a failed save")
	}
	if err := syncFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("syncFile of a missing file must fail")
	}
}
