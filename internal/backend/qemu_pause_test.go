//go:build linux || darwin

package backend

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
)

func TestQEMUPauseAndResume(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	dir := runningQEMU(t, b, "vm1")
	f := &inputQMP{}
	serveQMP(t, dir, f)

	if err := b.Pause(ctx, "vm1"); err != nil {
		t.Fatal(err)
	}
	if st, err := b.Status(ctx, "vm1"); err != nil || st.State != StatePaused {
		t.Fatalf("status after pause = %v, %v; want paused", st.State, err)
	}
	// A paused VM refuses what needs the guest, with the typed error.
	if _, err := b.Exec(ctx, "vm1", ExecRequest{Command: []string{"true"}}); !errors.Is(err, ErrPaused) {
		t.Errorf("exec while paused: %v, want ErrPaused", err)
	}
	if _, err := b.ExecStream(ctx, "vm1", ExecRequest{Command: []string{"true"}}, nil, nil); !errors.Is(err, ErrPaused) {
		t.Errorf("exec stream while paused: %v, want ErrPaused", err)
	}
	if err := b.Copy(ctx, "vm1", CopyRequest{}); !errors.Is(err, ErrPaused) {
		t.Errorf("cp while paused: %v, want ErrPaused", err)
	}
	if err := b.Input(ctx, "vm1", InputEvent{Kind: "key", Keys: "a"}); !errors.Is(err, ErrPaused) {
		t.Errorf("input while paused: %v, want ErrPaused", err)
	}
	if err := b.Start(ctx, "vm1"); !errors.Is(err, ErrPaused) || !strings.Contains(err.Error(), "backroom resume vm1") {
		t.Errorf("start while paused: %v, want ErrPaused naming resume", err)
	}
	// Snapshots need a stopped VM, and a paused one is still running.
	if _, err := b.Snapshot(ctx, "vm1", "s"); !errors.Is(err, ErrRunning) {
		t.Errorf("snapshot while paused: %v, want ErrRunning", err)
	}

	if err := b.Resume(ctx, "vm1"); err != nil {
		t.Fatal(err)
	}
	if st, err := b.Status(ctx, "vm1"); err != nil || st.State != StateRunning {
		t.Fatalf("status after resume = %v, %v; want running", st.State, err)
	}
	var stops, conts int
	for _, c := range f.commands() {
		switch c {
		case "stop":
			stops++
		case "cont":
			conts++
		}
	}
	if stops != 1 || conts != 1 {
		t.Errorf("qmp commands %v: want one stop and one cont", f.commands())
	}
}

func TestQEMUPauseIsRepeatable(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	dir := runningQEMU(t, b, "vm1")
	serveQMP(t, dir, &inputQMP{})
	for range 2 {
		if err := b.Pause(ctx, "vm1"); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := b.Resume(ctx, "vm1"); err != nil {
			t.Fatal(err)
		}
	}
	if st, _ := b.Status(ctx, "vm1"); st.State != StateRunning {
		t.Errorf("state = %v, want running", st.State)
	}
}

// pausableGuest is a running VM whose guest agent socket is ln.
func pausableGuest(t *testing.T, b *qemuBackend, id, imagePath string) (ln net.Listener) {
	t.Helper()
	dir := runningQEMU(t, b, id)
	rec, _, err := b.load(id)
	if err != nil {
		t.Fatal(err)
	}
	rec.ImagePath = imagePath
	if err := b.save(dir, rec); err != nil {
		t.Fatal(err)
	}
	serveQMP(t, dir, &inputQMP{})
	ln, err = net.Listen("unix", filepath.Join(dir, "agent.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

// A guest's clock stands still while it is paused. A Windows 11 guest that was
// paused for 20 seconds stayed about 20 seconds behind after `resume`.
func TestQEMUResumeSetsTheClockOfAPausedWindowsGuest(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	warns := clockWarnings(t)
	guest := &fakeAgentGuest{answer: func(agent.Request) agent.Response { return agent.Response{Done: true} }}
	go guest.serve(pausableGuest(t, b, "win", windowsAMD64Bundle(t)))

	if err := b.Pause(ctx, "win"); err != nil {
		t.Fatal(err)
	}
	for _, resume := range []string{"paused", "already running"} {
		if err := b.Resume(ctx, "win"); err != nil {
			t.Fatal(err)
		}
		if n := len(guest.requests(agent.OpExecStream)); n != 1 {
			t.Errorf("after the resume of a guest that was %s: the clock was set %d times, want once", resume, n)
		}
	}
	if len(*warns) != 0 {
		t.Errorf("unexpected warnings %v", *warns)
	}
}

// A Linux guest on qemu with KVM that was paused for 20 seconds was 20.8 seconds
// behind after `resume`, and 30 seconds later still was.
func TestQEMUResumeSetsTheClockOfAPausedLinuxGuest(t *testing.T) {
	ctx := context.Background()
	realClockCommand(t)
	fixedHostTime(t, 1700000999)
	b := newTestBackend(t)
	warns := clockWarnings(t)
	guest := &fakeAgentGuest{answer: func(agent.Request) agent.Response { return agent.Response{Done: true} }}
	go guest.serve(pausableGuest(t, b, "lin", testBundle(t)))

	if err := b.Pause(ctx, "lin"); err != nil {
		t.Fatal(err)
	}
	for _, resume := range []string{"paused", "already running"} {
		if err := b.Resume(ctx, "lin"); err != nil {
			t.Fatal(err)
		}
		execs := guest.requests(agent.OpExec)
		if len(execs) != 1 || strings.Join(execs[0].Command, " ") != "date -s @1700000999" {
			t.Errorf("after the resume of a guest that was %s: exec requests %+v, want date -s @1700000999 once", resume, execs)
		}
	}
	if len(*warns) != 0 {
		t.Errorf("unexpected warnings %v", *warns)
	}
}

// QEMU's agent socket serves one client at a time, so while a command that was
// running at the pause goes on, a new connection opens and gets no answer.
func TestQEMUResumeWarnsWhenACommandKeepsTheAgentBusy(t *testing.T) {
	old := pausedAgentWait
	pausedAgentWait = 50 * time.Millisecond
	t.Cleanup(func() { pausedAgentWait = old })
	ctx := context.Background()
	b := newTestBackend(t)
	warns := clockWarnings(t)
	pausableGuest(t, b, "win", windowsAMD64Bundle(t))

	if err := b.Pause(ctx, "win"); err != nil {
		t.Fatal(err)
	}
	if err := b.Resume(ctx, "win"); err != nil {
		t.Fatalf("a clock that cannot be set must not fail the resume: %v", err)
	}
	if st, err := b.Status(ctx, "win"); err != nil || st.State != StateRunning {
		t.Errorf("status = %v, %v; want running", st.State, err)
	}
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "win: could not set the guest clock after the pause") {
		t.Errorf("warnings = %v, want one about the clock", *warns)
	}
}

func TestQEMUPauseErrors(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	if err := b.Pause(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm: %v, want ErrNotFound", err)
	}
	seed(t, b, "off", StateStopped)
	for name, fn := range map[string]func(context.Context, string) error{"pause": b.Pause, "resume": b.Resume} {
		if err := fn(ctx, "off"); err == nil || !strings.Contains(err.Error(), "not running") {
			t.Errorf("%s of a stopped vm: %v, want not running", name, err)
		}
	}
	runningQEMU(t, b, "noqmp") // alive, but no QMP socket
	if err := b.Pause(ctx, "noqmp"); err == nil || !strings.Contains(err.Error(), "qmp") {
		t.Errorf("pause without qmp: %v", err)
	}
	dir := runningQEMU(t, b, "refused")
	serveQMP(t, dir, &inputQMP{fail: map[string]bool{"stop": true}})
	if err := b.Pause(ctx, "refused"); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("qemu refusing stop: %v", err)
	}
	if st, _ := b.Status(ctx, "refused"); st.State != StateRunning {
		t.Errorf("a refused pause left the state %v", st.State)
	}
}

// A graceful stop must let a paused guest run, or the power-down is never seen.
func TestQEMUStopGracefulContinuesPausedGuest(t *testing.T) {
	old := qemuStopGrace
	qemuStopGrace = 0
	t.Cleanup(func() { qemuStopGrace = old })
	ctx := context.Background()
	b := newTestBackend(t)
	dir := runningQEMU(t, b, "vm1")
	f := &inputQMP{}
	serveQMP(t, dir, f)
	if err := b.Pause(ctx, "vm1"); err != nil {
		t.Fatal(err)
	}
	_ = b.StopGraceful(ctx, "vm1", 0)
	cmds := f.commands()
	ci, pi := slices.Index(cmds, "cont"), slices.Index(cmds, "system_powerdown")
	if ci < 0 || pi < 0 || ci > pi {
		t.Errorf("qmp commands %v: want cont before system_powerdown", cmds)
	}
}

func TestQEMUStatusOfDeadPausedVMIsStopped(t *testing.T) {
	b := newTestBackend(t)
	seed(t, b, "gone", StatePaused)
	st, err := b.Status(context.Background(), "gone")
	if err != nil || st.State != StateStopped {
		t.Errorf("status = %v, %v; want stopped", st.State, err)
	}
}

func TestQEMUCreateDisplay(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	cfg := func(name string, d config.Display) CreateSpec {
		return CreateSpec{
			Config:    config.Config{Name: name, Display: d, Resources: config.Resources{CPUs: 1, Memory: 4 * config.GiB, Disk: 1 << 30}},
			ImagePath: testBundle(t),
		}
	}
	if _, err := b.Create(ctx, cfg("sized", config.Display{Width: 1024, Height: 600, Scale: 1})); err != nil {
		t.Fatal(err)
	}
	rec, _, err := b.load("sized")
	if err != nil || rec.Display.Width != 1024 || rec.Display.Height != 600 {
		t.Errorf("record display = %+v, %v", rec.Display, err)
	}
	// Scale 2 has no way in.
	_, err = b.Create(ctx, cfg("dense", config.Display{Scale: 2}))
	if !errors.Is(err, ErrNotSupported) {
		t.Errorf("scale 2: %v, want ErrNotSupported", err)
	}
	if _, _, serr := b.load("dense"); !errors.Is(serr, ErrNotFound) {
		t.Error("a rejected VM must not be left behind")
	}
	// A Windows arm64 guest has a fixed framebuffer.
	win := cfg("win", config.Display{Width: 1024, Height: 768})
	win.ImagePath = windowsBundle(t, true)
	win.Config.Resources.Disk = 64 * config.GiB
	if _, err := b.Create(ctx, win); !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "ramfb") {
		t.Errorf("windows guest: %v, want ErrNotSupported naming ramfb", err)
	}
}
