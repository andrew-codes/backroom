package vzhost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/vzctl"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// How long a stand-in guest takes to shut down and to boot its agent, from
// timing a macOS 27.3.1 guest, and to flush its disks first when much is
// unwritten, which is longer than the host waits for an answer.
const (
	shutdownTime = 5 * time.Second
	bootTime     = 8 * time.Second
	flushTime    = agentWait + 2*time.Second
)

// stopGuest is a guest for the stop sequence. Its agent and its power button
// each behave in one of the ways below.
type stopGuest struct {
	*fakeMachine
	agent, button string
	started       time.Time
	shutdownTime  time.Duration
	shutdownBegan bool
	presses       int
	cutAt         time.Time
}

// The ways a guest's agent can meet the command that shuts the guest down. The
// first is what macOS does: it ends the agent before the agent can answer.
var agentWays = []string{
	"shuts down, hangs up", "shuts down, answers", "shuts down, once booted",
	"shuts down, once flushed",
	"refuses", "dial hangs", "silent", "hangs up", "hangs up on the command",
	"answers, stays up", "command fails", "cannot run it", "not asked",
}

var buttonWays = []string{"cannot be pressed", "is ignored", "shuts down"}

func (g *stopGuest) shutDown() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.shutdownBegan {
		return
	}
	g.shutdownBegan = true
	time.AfterFunc(g.shutdownTime, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.markStopped()
	})
}

func (g *stopGuest) RequestStop() (bool, error) {
	g.mu.Lock()
	g.presses++
	g.mu.Unlock()
	if g.button == "shuts down" {
		g.shutDown()
	}
	return g.button != "cannot be pressed", nil
}

func (g *stopGuest) ForceStop() error {
	if g.State() != StateStopped {
		g.cutAt = time.Now()
	}
	return g.fakeMachine.ForceStop()
}

func (g *stopGuest) Dial(ctx context.Context, port uint32) (net.Conn, error) {
	switch {
	case port != vzctl.AgentPort:
		return nil, fmt.Errorf("dialed port %d", port)
	case g.agent == "dial hangs":
		<-ctx.Done()
		return nil, ctx.Err()
	case g.agent == "refuses", g.State() != StateRunning,
		g.agent == "shuts down, once booted" && time.Since(g.started) < bootTime:
		return nil, errors.New("connection refused")
	}
	host, guest := net.Pipe()
	go g.serve(guest)
	return host, nil
}

// serve answers the requests of one connection.
func (g *stopGuest) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	for in := bufio.NewScanner(c); in.Scan(); {
		if g.agent == "hangs up" {
			return
		}
		var req agent.Request
		if json.Unmarshal(in.Bytes(), &req) != nil {
			continue // the client starts every request on a new line
		}
		resp := agent.Response{ID: req.ID}
		switch {
		case g.agent == "silent":
			continue
		case req.Op == agent.OpPing:
		case req.Op != agent.OpExec || !slices.Equal(req.Command, []string{"/sbin/halt"}):
			resp.Error = fmt.Sprintf("unexpected request %s %q", req.Op, req.Command)
		case g.agent == "hangs up on the command":
			return
		case g.agent == "shuts down, hangs up":
			g.shutDown()
			return
		case g.agent == "shuts down, once flushed":
			time.AfterFunc(flushTime, g.shutDown)
			continue
		case g.agent == "command fails":
			resp.ExitCode = 1
		case g.agent == "cannot run it":
			resp.Error = "no such file"
		case g.agent != "answers, stays up":
			g.shutDown()
		}
		line, err := json.Marshal(resp)
		if err != nil {
			return
		}
		if _, err := c.Write(append(line, '\n')); err != nil {
			return
		}
	}
}

// The ask: a stop shuts a macOS guest down cleanly in a few seconds instead of
// cutting its power after a minute. The rule checked for every way the agent
// and the power button can behave, from running and from paused, with a short
// and with the default grace period: a stop always ends within its grace
// period with the guest off, and it cuts the power only when that period ran
// out or when nothing could ask the guest.
func TestStopCutsThePowerOnlyWhenTheGuestCannotShutDown(t *testing.T) {
	const poll = 500 * time.Millisecond
	for _, way := range agentWays {
		for _, button := range buttonWays {
			for _, state := range []string{StateRunning, StatePaused} {
				for _, grace := range []time.Duration{3 * time.Second, time.Minute} {
					name := fmt.Sprintf("agent %s, button %s, %s, %s", way, button, state, grace)
					t.Run(name, func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							start := time.Now()
							g := &stopGuest{fakeMachine: &fakeMachine{state: state}, agent: way, button: button, started: start, shutdownTime: shutdownTime}
							h := &Host{M: g, Poll: poll, Shutdown: []string{"/sbin/halt"}}
							if way == "not asked" {
								h.Shutdown = nil
							}
							h.StopWithin(grace)
							took := time.Since(start)

							if g.State() != StateStopped {
								t.Errorf("the guest is %s", g.State())
							}
							select {
							case <-h.Done():
							default:
								t.Error("the host did not finish")
							}
							if took > grace+poll {
								t.Errorf("took %s of a grace period of %s", took, grace)
							}
							// How the guest itself goes down, and by when, worked out
							// from the two ways it was given.
							byAgent := way == "shuts down, hangs up" || way == "shuts down, answers" ||
								way == "shuts down, once booted" || way == "shuts down, once flushed"
							needs := shutdownTime
							switch {
							case way == "shuts down, once booted" && button != "shuts down":
								needs += bootTime
							case way == "shuts down, once flushed":
								needs += flushTime
							case (way == "dial hangs" || way == "silent") && button == "shuts down":
								needs += agentWait
							}
							clean := byAgent && (button != "cannot be pressed" || way != "shuts down, once booted") ||
								button == "shuts down" && way != "hangs up on the command" && way != "answers, stays up"
							if clean && grace > needs+2*poll {
								if !g.cutAt.IsZero() {
									t.Errorf("the power was cut after %s", g.cutAt.Sub(start))
								}
								if took > needs+2*poll {
									t.Errorf("took %s, want about %s", took, needs)
								}
							} else if g.cutAt.IsZero() {
								t.Error("the guest went off, but nothing shut it down or cut its power")
							} else if g.cutAt.Sub(start) < grace && (button != "cannot be pressed" || g.shutdownBegan) {
								t.Errorf("the power was cut %s into a grace period of %s", g.cutAt.Sub(start), grace)
							}
							// The button brings up a dialog on a macOS guest's desktop.
							if g.presses > 0 && byAgent && way != "shuts down, once booted" {
								t.Error("the button was pressed although the agent took the command")
							}
							if g.presses > 1 {
								t.Errorf("the button was pressed %d times", g.presses)
							}
						})
					})
				}
			}
		}
	}
}

// stopFW is a Framework whose one guest is a stopGuest.
type stopFW struct {
	*fakeFW
	g *stopGuest
}

func (f stopFW) Boot(string, vzstore.Spec, string, func() error) (Machine, error) { return f.g, nil }
func (f stopFW) Loop(Machine, vzstore.Spec, bool) error                           { <-f.g.stoppedCh; return nil }

// The same ask, for the whole host process: `backroom down` and `--stop` of a
// macOS guest go through its agent. A Linux guest is asked with the power
// button alone (decision 0010).
func TestRunStopsAMacOSGuestThroughItsAgent(t *testing.T) {
	for _, tc := range []struct {
		name, os, button string
		presses          int
	}{
		{"macOS", "", "is ignored", 0},
		{"Linux", vzstore.GuestLinux, "shuts down", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _, stderr, _, _ := testEnv()
			env.Grace = 10 * time.Second
			dir := vmDir(t)
			if err := vzstore.WriteJSON(filepath.Join(dir, vzstore.SpecFile), vzstore.Spec{ID: "v", Name: "v", GuestOS: tc.os}); err != nil {
				t.Fatal(err)
			}
			g := &stopGuest{
				fakeMachine: &fakeMachine{state: StateRunning, stoppedCh: make(chan struct{})},
				agent:       "shuts down, hangs up", button: tc.button, shutdownTime: 10 * time.Millisecond,
			}
			done := make(chan int)
			go func() { done <- Main(stopFW{&fakeFW{}, g}, env, []string{"run", "--dir", dir}) }()
			sock := filepath.Join(dir, vzstore.SockFile)
			resp, err := vzctl.Call(sock, vzctl.Request{Op: vzctl.OpStop})
			for i := 0; err != nil && i < 400; i++ { // until the process listens
				time.Sleep(5 * time.Millisecond)
				resp, err = vzctl.Call(sock, vzctl.Request{Op: vzctl.OpStop})
			}
			if err != nil || !resp.OK {
				t.Fatalf("stop: %v %+v", err, resp)
			}
			if code := <-done; code != 0 {
				t.Errorf("exit code %d: %s", code, stderr)
			}
			if !g.cutAt.IsZero() {
				t.Error("the power was cut")
			}
			if g.presses != tc.presses {
				t.Errorf("the power button was pressed %d times, want %d", g.presses, tc.presses)
			}
		})
	}
}
