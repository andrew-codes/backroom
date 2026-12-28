package agent

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// memPipe is a pipe of a set size in memory, for copyOutput to read in a
// synctest bubble. Write blocks while it is full, as a command blocks on a full
// pipe or terminal. release ends a Read in flight, as closing a pipe's read end
// does, and a Write fails from then on. A Read in flight that data reached
// returns it, even when release came at the same moment.
type memPipe struct {
	mu       sync.Mutex
	cond     sync.Cond
	buf      bytes.Buffer
	size     int
	ended    bool // every writer is gone, so the output ended
	released int  // how many times release was called
	left     int  // bytes unread when it was released
}

func newMemPipe(size int) *memPipe {
	p := &memPipe{size: size}
	p.cond.L = &p.mu
	return p
}

func (p *memPipe) Read(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.buf.Len() == 0 && !p.ended && p.released == 0 {
		p.cond.Wait()
	}
	switch {
	case p.buf.Len() > 0:
		p.cond.Broadcast()
		return p.buf.Read(b)
	case p.released > 0:
		return 0, os.ErrClosed
	}
	return 0, io.EOF
}

func (p *memPipe) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for len(b) > 0 {
		for p.buf.Len() >= p.size && p.released == 0 {
			p.cond.Wait()
		}
		if p.released > 0 {
			return n, io.ErrClosedPipe
		}
		k := min(len(b), p.size-p.buf.Len())
		p.buf.Write(b[:k])
		b, n = b[k:], n+k
		p.cond.Broadcast()
	}
	return n, nil
}

// end is the last writer closing its end.
func (p *memPipe) end() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ended = true
	p.cond.Broadcast()
}

func (p *memPipe) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.released == 0 {
		p.left = p.buf.Len()
	}
	p.released++
	p.cond.Broadcast()
}

// pacedHost takes each write after a pause, as a host behind a slow console
// does, and notes when each write began and ended.
type pacedHost struct {
	mu     sync.Mutex
	pause  time.Duration
	got    []byte
	writes [][2]time.Time
}

func (h *pacedHost) Write(p []byte) (int, error) {
	start := time.Now()
	time.Sleep(h.pause)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.got = append(h.got, p...)
	h.writes = append(h.writes, [2]time.Time{start, time.Now()})
	return len(p), nil
}

// sendingSince is how long the host spent taking writes from at on.
func (h *pacedHost) sendingSince(at time.Time) time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	var d time.Duration
	for _, w := range h.writes {
		if w[1].After(at) {
			d += w[1].Sub(maxTime(w[0], at))
		}
	}
	return d
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// pattern is n bytes that differ from their neighbours, so a byte lost or
// moved shows.
func pattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b[:min(n, 256)] {
		b[i] = byte(i*7) + seed
	}
	for i := 256; i < n; i *= 2 {
		copy(b[i:], b[:i]) // the bytes repeat every 256
	}
	return b
}

// What a process the command left behind does with the output from the exit
// on.
const (
	heldByNone          = "nothing holds it"
	heldQuiet           = "a process holds it without writing"
	heldLateThenExits   = "a process writes 100 bytes 2.5 s after the exit, then exits"
	heldLateThenQuiet   = "a process writes 100 bytes 2.5 s after the exit, then holds it"
	heldWritingNonstop  = "a process writes 4 MiB after the exit"
	lateWrite           = 2500 * time.Millisecond
	lateBytes           = 100
	nonstopWrite        = 64 << 10
	nonstopWrites       = 64 // 4 MiB, four times outputAfterExit
	outputCheckDeadline = 24 * time.Hour
)

// The rule, from the ask that a command's whole output reach the host before
// its exit code however slowly the host takes it, and that an output the agent
// had to cut never end as exit 0: every byte the command wrote before it
// exited reaches the host, in order. Once it has exited, the copy stops only
// when the output ends, when it has waited outputGrace in all for more, or
// when more than outputAfterExit bytes came, and only the last is a cut. The
// time the host takes never counts toward the grace: a limit that counts it
// cuts the output on a slow console (decision 0071).
//
// The check is bounded: every combination of 5 output sizes before the exit,
// 3 pipe sizes, 3 paces of the host and 5 things a process the command left
// behind does after the exit, on the real copyOutput in a synctest bubble, so
// the paces and the grace pass on its clock. What the host must get is worked
// out from what the test wrote.
func TestCopyOutputDeliversTheWholeOutputAtAnyPace(t *testing.T) {
	sizes := []int{0, 1, 5000, 3*chunkSize + 7, 200_000}
	pipes := []int{512, 64 << 10, 1 << 20}
	paces := []time.Duration{0, time.Second, 10 * time.Second}
	holders := []string{heldByNone, heldQuiet, heldLateThenExits, heldLateThenQuiet, heldWritingNonstop}
	for _, size := range sizes {
		for _, pipe := range pipes {
			for _, pace := range paces {
				for _, held := range holders {
					name := fmt.Sprintf("%d bytes, %d byte pipe, %s a write, %s", size, pipe, pace, held)
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						synctest.Test(t, func(t *testing.T) {
							checkCopyOutput(t, size, pipe, pace, held)
						})
					})
				}
			}
		}
	}
}

func checkCopyOutput(t *testing.T, size, pipe int, pace time.Duration, held string) {
	p := newMemPipe(pipe)
	host := &pacedHost{pause: pace}
	var wrote bytes.Buffer // what the process the command left behind wrote
	if held == heldWritingNonstop {
		// Buffers that grow to a megabyte in steps take most of the time under
		// the race detector.
		host.got = make([]byte, 0, size+outputAfterExit+2*chunkSize)
		wrote.Grow(outputAfterExit + pipe + 2*nonstopWrite)
	}
	exited := make(chan struct{})
	type result struct {
		cut bool
		err error
		at  time.Time
	}
	done := make(chan result, 1)
	go func() {
		cut, err := copyOutput(host, p, p.release, exited)
		done <- result{cut, err, time.Now()}
	}()

	before := pattern(size, 1)
	if _, err := p.Write(before); err != nil {
		t.Fatalf("the command's write: %v", err)
	}
	exitAt := time.Now()
	if held == heldByNone {
		p.end() // the command's exit closed its end
	}
	// The process the command left behind writes once the copy can know of
	// the exit, so what the copy reads after it is what came after the exit.
	close(exited)
	var holder sync.WaitGroup
	switch held {
	case heldLateThenExits, heldLateThenQuiet:
		holder.Go(func() {
			time.Sleep(lateWrite)
			late := pattern(lateBytes, 2)
			n, _ := p.Write(late)
			wrote.Write(late[:n])
			if held == heldLateThenExits {
				p.end()
			}
		})
	case heldWritingNonstop:
		holder.Go(func() {
			for i := range nonstopWrites {
				more := pattern(nonstopWrite, byte(3+i))
				n, err := p.Write(more)
				wrote.Write(more[:n])
				if err != nil {
					return
				}
			}
			p.end()
		})
	}
	var res result
	select {
	case res = <-done:
	case <-time.After(outputCheckDeadline):
		t.Errorf("the copy did not end in %s", outputCheckDeadline)
		p.release()
		res = <-done
	}
	p.release() // what is left of a process holding the output then fails
	holder.Wait()

	all := append(append([]byte(nil), before...), wrote.Bytes()...)
	got := host.got
	if res.err != nil {
		t.Errorf("copyOutput: %v", res.err)
	}
	if !bytes.HasPrefix(all, got) {
		t.Fatalf("the host got %d bytes that are not what was written, in order", len(got))
	}
	if len(got) < size {
		t.Errorf("the host got %d of the %d bytes written before the exit", len(got), size)
	}
	if p.released != 2 {
		t.Errorf("copyOutput released the output %d times, want once", p.released-1)
	}
	if !res.cut && p.left > 0 {
		t.Errorf("the copy stopped with %d bytes unread and did not call it a cut", p.left)
	}
	sending := host.sendingSince(exitAt)
	switch held {
	case heldByNone, heldLateThenExits, heldLateThenQuiet:
		if res.cut || len(got) != len(all) {
			t.Errorf("cut = %v, the host got %d of %d bytes, want all and no cut", res.cut, len(got), len(all))
		}
	case heldWritingNonstop:
		// A Read that ended as the exit came may count as one before it, and
		// the Read that went past the limit is delivered too.
		if !res.cut || len(got) <= outputAfterExit || len(got) > size+outputAfterExit+2*chunkSize {
			t.Errorf("cut = %v, the host got %d bytes, want a cut after more than %d bytes since the exit", res.cut, len(got), outputAfterExit)
		}
	}
	switch held {
	case heldByNone:
		if took := res.at.Sub(exitAt); took != sending {
			t.Errorf("the copy ended %s after the exit, want the %s the host spent taking the output", took, sending)
		}
	case heldQuiet, heldLateThenQuiet:
		if took := res.at.Sub(exitAt); took != outputGrace+sending {
			t.Errorf("the copy ended %s after the exit, want the grace %s and the %s the host spent taking the output", took, outputGrace, sending)
		}
	}
}

// stalledRead is an output whose next Read returns only when it is released,
// with data: what came as the copy gave up waiting.
type stalledRead struct {
	released chan struct{}
	data     []byte
}

func (r *stalledRead) Read(b []byte) (int, error) {
	<-r.released
	if len(r.data) == 0 {
		return 0, os.ErrClosed
	}
	n := copy(b, r.data)
	r.data = r.data[n:]
	return n, nil
}

// Output that a Read returned just as the grace ran out reaches the host, and
// the copy calls it a cut: something was still writing when it stopped.
func TestCopyOutputCountsOutputThatCameAsItStoppedAsACut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &stalledRead{released: make(chan struct{}), data: []byte("late line\n")}
		var host syncBuf
		exited := make(chan struct{})
		close(exited)
		start := time.Now()
		cut, err := copyOutput(&host, r, func() { close(r.released) }, exited)
		if err != nil || !cut || host.String() != "late line\n" {
			t.Errorf("cut = %v, err = %v, host got %q", cut, err, host.String())
		}
		if took := time.Since(start); took != outputGrace {
			t.Errorf("the copy gave up after %s, want %s", took, outputGrace)
		}
	})
}

// pausedCommand writes a line, then another, then 400 more, each part a
// moment after the last. A host that takes the first line and then pauses
// leaves the agent waiting to send the second while the 400 lines wait in the
// pipe or terminal as the command exits.
var pausedCommand = []string{"sh", "-c", `echo first; sleep 0.2; echo second; sleep 0.2; i=1; while [ $i -le 400 ]; do echo "line $i of 400"; i=$((i+1)); done`}

// pausedOutput is what pausedCommand writes, each line ending with nl.
func pausedOutput(nl string) string {
	var b strings.Builder
	b.WriteString("first" + nl + "second" + nl)
	for i := 1; i <= 400; i++ {
		fmt.Fprintf(&b, "line %d of 400%s", i, nl)
	}
	return b.String()
}

// pausingHost stops taking output for pause at its first write, as a caller
// does that pipes exec into a program that reads only later.
type pausingHost struct {
	syncBuf
	pause  time.Duration
	paused sync.Once
}

func (h *pausingHost) Write(p []byte) (int, error) {
	h.paused.Do(func() { time.Sleep(h.pause) })
	return h.syncBuf.Write(p)
}

// hostPause outlasts outputGrace from the command's exit, so a copy that counted
// the pause toward the grace would cut the output. The tests that pause for it
// run in a synctest bubble, whose clock stands still while the command runs, so
// the whole pause comes after the exit.
const hostPause = outputGrace + 2*time.Second

// lineAgent serves the real agent on connections that hold no bytes, as a
// serial line holds next to none: a host that stops reading holds the agent's
// next send back at once.
func lineAgent(t *testing.T) Client {
	return lossyAgent(t, func(int) *lossyAnswers { return nil })
}

// A host that pauses for longer than outputGrace still gets every line before
// the exit code (decision 0071).
func TestExecStreamDeliversTheWholeOutputToAHostThatPauses(t *testing.T) {
	skipWindows(t)
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := lineAgent(t)
		host := &pausingHost{pause: hostPause}
		code, err := c.ExecStream(context.Background(), pausedCommand, nil, "", "", host, io.Discard)
		if err != nil || code != 0 {
			t.Fatalf("code = %d, err = %v", code, err)
		}
		if got := host.String(); got != pausedOutput("\n") {
			t.Errorf("the host got %d of 402 lines", strings.Count(got, "\n"))
		}
	})
}

// A command that leaves a process behind that keeps writing to its output
// gets no exit 0: the agent stops reading once 1 MiB came after the exit, and
// the exec fails with the error that says the output is incomplete.
func TestExecStreamFailsWhenTheAgentCutsTheOutput(t *testing.T) {
	skipWindows(t)
	t.Parallel()
	c := serveOn(t)
	var out syncBuf
	code, err := c.ExecStream(context.Background(), []string{"sh", "-c", "yes & echo started"}, nil, "", "", &out, io.Discard)
	if err == nil || !strings.Contains(err.Error(), outputCut) {
		t.Fatalf("code = %d, err = %v, want the error %q", code, err, outputCut)
	}
	if got := out.String(); !strings.Contains(got, "started\n") || len(got) <= outputAfterExit {
		t.Errorf("the host got %d bytes, want the command's line and more than %d bytes of the process it left", len(got), outputAfterExit)
	}
}

// execLeavingProcess prints LINES numbers to each output, leaves a process
// behind that does LEFT with the outputs, and exits with CODE.
const execLeavingProcess = `seq 1 "$LINES"; seq 1 "$LINES" >&2
(eval "$LEFT") &
exit "$CODE"`

// What the process does. It holds only the outputs it has not sent to
// /dev/null.
const (
	// quietWhileAlive writes nothing and lives until the test has ended.
	quietWhileAlive = `while [ -e "$ALIVE" ]; do sleep 0.2; done`
	// afterExit waits until the agent has reaped the command, so what the
	// process writes next came after the exit. The pause is for the agent to
	// act on the exit it has just seen.
	afterExit = `while kill -0 $$ 2>/dev/null; do sleep 0.01; done; sleep 0.2; `
	// writeOn is 8 MiB, eight times outputAfterExit. It has an end so that an
	// agent without that limit fails the test and does not fill the memory.
	writeOn = `yes | head -c 8388608`
)

// The rule, from the ask that a buffered exec end once its command has exited
// and its output is quiet: whichever output a process the command left behind
// holds, the exec ends while that process lives. Its answer has every byte
// written before the exit and the command's exit code. When the process keeps
// writing instead, the exec fails with the error that says the output is
// incomplete, as a streaming exec does.
//
// The check is bounded: every combination of the 3 ways to hold the outputs, 2
// things the process does, 2 exit codes and 2 output sizes, one of them larger
// than a pipe, with real processes. When the copy of one output stops is
// TestCopyOutputDeliversTheWholeOutputAtAnyPace's.
func TestExecEndsWhileAProcessItLeftHoldsTheOutput(t *testing.T) {
	skipWindows(t)
	t.Parallel()
	c := serveOn(t)
	alive := filepath.Join(t.TempDir(), "alive")
	if err := os.WriteFile(alive, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	left := []struct {
		name           string
		script         string
		stdout, stderr bool // the outputs it keeps writing to
	}{
		{"holds stdout", `exec 2>/dev/null; ` + quietWhileAlive, false, false},
		{"holds stderr", `exec >/dev/null; ` + quietWhileAlive, false, false},
		{"holds both", quietWhileAlive, false, false},
		{"writes to stdout", `exec 2>/dev/null; ` + afterExit + writeOn, true, false},
		{"writes to stderr", `exec >/dev/null; ` + afterExit + writeOn + ` >&2`, false, true},
		{"writes to both", afterExit + writeOn + ` & ` + afterExit + writeOn + ` >&2`, true, true},
	}
	var all sync.WaitGroup
	for _, l := range left {
		for _, code := range []int{0, 3} {
			for _, lines := range []int{1, 30_000} {
				all.Go(func() {
					name := fmt.Sprintf("a process %s, exit %d, %d lines", l.name, code, lines)
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					r, err := c.Exec(ctx, []string{"sh", "-c", execLeavingProcess}, map[string]string{
						"LINES": strconv.Itoa(lines), "CODE": strconv.Itoa(code), "LEFT": l.script, "ALIVE": alive,
					}, "", "")
					cut := l.stdout || l.stderr
					switch {
					case !cut && err != nil:
						t.Errorf("%s: %v", name, err)
						return
					case cut && (err == nil || !strings.Contains(err.Error(), outputCut)):
						t.Errorf("%s: err = %v, want the error %q", name, err, outputCut)
						return
					}
					if r.ExitCode != code {
						t.Errorf("%s: exit code %d", name, r.ExitCode)
					}
					want := numbers(lines)
					for _, o := range []struct {
						name   string
						got    []byte
						writes bool
					}{{"stdout", r.Stdout, l.stdout}, {"stderr", r.Stderr, l.stderr}} {
						if o.writes && !bytes.HasPrefix(o.got, want) || !o.writes && !bytes.Equal(o.got, want) {
							t.Errorf("%s: %s has %d bytes and not the %d the command wrote before it exited", name, o.name, len(o.got), len(want))
						}
					}
				})
			}
		}
	}
	all.Wait()
}

// numbers is what seq 1 n prints.
func numbers(n int) []byte {
	var b []byte
	for i := 1; i <= n; i++ {
		b = append(strconv.AppendInt(b, int64(i), 10), '\n')
	}
	return b
}

// On a terminal too, a host that pauses for longer than outputGrace still gets
// every line before the exit code (decision 0071). Only Linux: a macOS
// terminal can drop output still buffered when the command exits.
func TestExecStreamTTYDeliversTheWholeOutputToAHostThatPauses(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a macOS terminal can drop output still buffered when the command exits")
	}
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := lineAgent(t)
		host := &pausingHost{pause: hostPause}
		code, err := c.ExecStreamIO(context.Background(), pausedCommand, nil, "", "", StreamIO{TTY: true, Stdout: host})
		if err != nil || code != 0 {
			t.Fatalf("code = %d, err = %v", code, err)
		}
		// A terminal ends each line with CR LF.
		if got := host.String(); got != pausedOutput("\r\n") {
			t.Errorf("the host got %d of 402 lines", strings.Count(got, "\n"))
		}
	})
}
