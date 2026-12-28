package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func exists(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Stat(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// The steps of a transfer's life as the agent sees it, for the order check.
const (
	stepChunk   = 'H' // the agent handles the host's next chunk; its answer is still being written
	stepAnswer  = 'W' // the oldest answer still being written is on the wire
	stepDamaged = 'D' // the oldest answer still being written is on the wire and reaches the host damaged
	stepAbort   = 'A' // the host's abort arrives
	stepShort   = 'S' // half the idle time passes and a sweep runs
	stepLong    = 'L' // the idle time passes and a sweep runs
	stepRestart = 'R' // the agent restarts: answers being written are lost, and it adopts what the temp folder holds
)

const orderSteps = "HWDASLR"

// orderBound is the longest run of steps the order check tries.
const orderBound = 5

// orderFixture is one transfer of three chunks, a put or a get of the same small
// file, as cp sends it.
type orderFixture struct {
	kind   string // "put" or "get"
	src    string // the file a get packs
	stream []byte // the tar stream a put sends
	size   int    // chunk size: the stream is three chunks, the last one short
}

func (fx orderFixture) request(xfer string, k int, dst string) Request {
	off := k * fx.size
	if fx.kind == "get" {
		return Request{Op: OpGet, Path: fx.src, Xfer: xfer, Offset: int64(off), Length: fx.size, Keep: true}
	}
	end := min(off+fx.size, len(fx.stream))
	return Request{Op: OpPut, Path: dst, Xfer: xfer, Data: fx.stream[min(off, end):end], Offset: int64(off), Last: end == len(fx.stream)}
}

func (fx orderFixture) handle(tab *transferTable, req Request) error {
	if fx.kind == "get" {
		if resp := tab.get(req); resp.Error != "" {
			return errors.New(resp.Error)
		}
		return nil
	}
	return tab.put(req)
}

// errUnreachable marks a run of steps no host can cause, which the order check
// skips along with every run that starts with it.
var errUnreachable = errors.New("no host causes this order")

// answer is a chunk's answer still being written, and what it tells the host.
type answer struct {
	done   func()
	failed bool // the agent failed the chunk and ended the transfer
	last   bool // the chunk ends the stream
}

// checkOrder runs steps against a fresh table in dir and returns the first
// break of the rule, or errUnreachable at a step the host cannot cause.
//
// The host is Client.Put or Get: it sends chunk 0, then each next chunk once
// the previous answer arrives, until the answer to its last chunk or to a
// failed one. It may give up at any time before that and send an abort, after
// which it sends no chunk, though the one it had in flight may still be
// handled. A restart while an answer is being written breaks the host's
// connection.
//
// A put stops on a damaged answer or a broken connection, and aborts. A get
// asks for the chunk again, getTries times in all (getChunk), and aborts once
// it has the last chunk, which the agent keeps for it (Keep), or once it gives
// up, as after a failed chunk it had asked for again. A get asks for its first
// chunk again under a new transfer, so for this one it aborts.
//
// The rule: a staging file exists exactly while its transfer is live, that is
// started and not yet ended by a put's last chunk, a failed chunk, an abort or
// the idle time, which counts only while no answer is being written; a chunk
// fails exactly when its transfer ended; and once every answer is written and
// the idle time has passed, nothing is left.
func checkOrder(dir string, fx orderFixture, steps string, dst string) error {
	const idle = time.Minute
	const xfer = "00112233445566778899aabb"
	staging := filepath.Join(dir, stagingPrefix+xfer)
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	tab := newTransferTable(dir, idle, 0, now)

	// The host. tries counts the asks for chunk next.
	next, tries, inFlight, finished, stopped, aborted := 0, 1, true, false, false, false
	// askAgain is the host losing the answer to chunk next, to damage or a
	// broken connection.
	askAgain := func() {
		switch {
		case stopped:
		case fx.kind == "put" || next == 0 || tries == getTries:
			stopped = true
		default:
			tries++
			inFlight = true
		}
	}
	var answering []answer
	// read is the hold of the chunk in flight once the agent has read it.
	// Requests reach the agent in the order the host sent them, so a chunk in
	// flight when the abort is read was read before it.
	var read func()
	// The rule's own account of the transfer.
	started, ended := false, false
	last := clock

	for i, st := range steps {
		switch st {
		case stepChunk:
			if !inFlight {
				return errUnreachable
			}
			inFlight = false
			req := fx.request(xfer, next, dst)
			done := read
			if done == nil {
				done = tab.hold(req)
			}
			read = nil
			err := fx.handle(tab, req)
			if err != nil && !ended {
				return fmt.Errorf("step %d: chunk %d of a live transfer failed: %w", i, next, err)
			}
			if err == nil && ended {
				return fmt.Errorf("step %d: chunk %d of an ended transfer succeeded", i, next)
			}
			if !ended {
				started = true
				ended = req.Last
			}
			answering = append(answering, answer{done: done, failed: err != nil, last: req.Last || (fx.kind == "get" && next == 2)})
			last = clock
		case stepAnswer:
			if len(answering) == 0 {
				return errUnreachable
			}
			a := answering[0]
			answering = answering[1:]
			a.done()
			last = clock
			switch {
			case stopped:
			case a.failed && tries > 1:
				stopped = true // a get that asked again reports the failure and aborts
			case a.failed || (a.last && fx.kind == "put"):
				finished = true
			case a.last:
				stopped = true
			default:
				next++
				tries = 1
				inFlight = true
			}
		case stepDamaged:
			if len(answering) == 0 {
				return errUnreachable
			}
			a := answering[0]
			answering = answering[1:]
			a.done()
			last = clock
			askAgain()
		case stepAbort:
			if aborted || finished {
				return errUnreachable
			}
			if inFlight {
				read = tab.hold(fx.request(xfer, next, dst))
			}
			if err := tab.abort(xfer); err != nil {
				return fmt.Errorf("step %d: abort: %w", i, err)
			}
			aborted, stopped = true, true
			ended = true
			last = clock
		case stepShort, stepLong:
			wait := idle
			if st == stepShort {
				wait = idle / 2
			}
			clock = clock.Add(wait)
			tab.sweep(clock)
			if len(answering) == 0 && read == nil && clock.Sub(last) >= idle {
				ended = ended || started
			}
		case stepRestart:
			// The old agent took what it had read with it, and the host's
			// connection breaks.
			if len(answering) > 0 || read != nil {
				answering, read = nil, nil
				inFlight = false
				askAgain()
			}
			tab = newTransferTable(dir, idle, 0, now)
			tab.adopt()
			last = clock
		}
		_, err := os.Stat(staging)
		if staged, live := err == nil, started && !ended; staged != live {
			return fmt.Errorf("step %d: staging file exists=%v, transfer live=%v", i, staged, live)
		}
	}
	for _, a := range answering {
		a.done()
	}
	if read != nil {
		read()
	}
	clock = clock.Add(idle)
	tab.sweep(clock)
	if _, err := os.Stat(staging); err == nil {
		return errors.New("staging file left once every answer was written and the idle time passed")
	}
	if n := len(tab.m); n != 0 {
		return fmt.Errorf("%d transfers left in the table once the idle time passed", n)
	}
	return nil
}

func orderFixtures(t *testing.T) []orderFixture {
	t.Helper()
	src := filepath.Join(t.TempDir(), "build.sh")
	writeFile(t, src, []byte("#!/bin/sh\nset -eu\ngo build -o bin/backroom ./cmd/backroom\n"), 0o755)
	var stream bytes.Buffer
	if err := packTar(&stream, src, ""); err != nil {
		t.Fatal(err)
	}
	// Three chunks, so a chunk that is neither the first nor the last can
	// arrive after its transfer was dropped. The last one is short of a whole
	// chunk, so a get sees the end of the stream on it.
	size := stream.Len()/3 + 1
	return []orderFixture{
		{kind: "put", stream: stream.Bytes(), size: size},
		{kind: "get", src: src, size: size},
	}
}

// For every order of up to orderBound steps of one put or get - its chunks,
// their answers whole or damaged, the host's abort, waits and an agent
// restart - a staging file exists exactly while the transfer is live, and none
// is left once the idle time passes. This is the guest side of "a cp that
// stops before its last chunk, in either direction, leaves no staging file".
func TestEveryOrderOfStepsLeavesNoStaging(t *testing.T) {
	for _, fx := range orderFixtures(t) {
		for _, first := range orderSteps {
			t.Run(fmt.Sprintf("%s, starting with %c", fx.kind, first), func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				dst := filepath.Join(t.TempDir(), "copied.sh")
				tried, failed := 0, 0
				var walk func(steps string)
				walk = func(steps string) {
					if failed >= 10 {
						return
					}
					err := checkOrder(dir, fx, steps, dst)
					for _, p := range []string{filepath.Join(dir, stagingPrefix+"00112233445566778899aabb"), dst} {
						if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
							t.Fatal(err)
						}
					}
					if errors.Is(err, errUnreachable) {
						return
					}
					tried++
					if err != nil {
						failed++
						t.Errorf("%s: %v", steps, err)
					}
					if len(steps) < orderBound {
						for _, st := range orderSteps {
							walk(steps + string(st))
						}
					}
				}
				walk(string(first))
				t.Logf("%d orders of up to %d steps", tried, orderBound)
			})
		}
	}
}

// slowAnswerConn hands Serve one request line, then holds its answer until
// release is closed, as a COM port holds a get's answer for minutes.
type slowAnswerConn struct {
	io.Reader
	writing, release chan struct{}
	once             sync.Once
}

func (c *slowAnswerConn) Write(p []byte) (int, error) {
	c.once.Do(func() { close(c.writing) })
	<-c.release
	return len(p), nil
}

// The idle time that drops an abandoned transfer must not count the time its
// answer takes to reach the host: over a COM port a get's answer takes minutes.
func TestServeKeepsATransferWhileItsAnswerIsWritten(t *testing.T) {
	agentTemp(t)
	src := filepath.Join(t.TempDir(), "notes.txt")
	writeFile(t, src, []byte("copied out of the guest over a slow port\n"), 0o644)
	const xfer = "fedcba9876543210"
	line, err := json.Marshal(Request{ID: 1, Op: OpGet, Path: src, Xfer: xfer, Length: 512})
	if err != nil {
		t.Fatal(err)
	}
	conn := &slowAnswerConn{Reader: bytes.NewReader(append(line, '\n')), writing: make(chan struct{}), release: make(chan struct{})}
	served := make(chan error, 1)
	go func() { served <- Serve(context.Background(), conn) }()
	select {
	case <-conn.writing:
	case <-time.After(10 * time.Second):
		t.Fatal("the agent never wrote the get's answer")
	}
	staging := filepath.Join(os.TempDir(), stagingPrefix+xfer)
	transfers.sweep(time.Now().Add(2 * transferIdle))
	if !exists(t, staging) {
		t.Fatal("the agent dropped a transfer while the answer to its chunk was being written")
	}
	close(conn.release)
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	transfers.sweep(time.Now().Add(2 * transferIdle))
	if exists(t, staging) {
		t.Error("the agent kept a transfer that sat idle once its answer was written")
	}
}

// The agent's own clock drops an idle transfer: nothing else does when the
// host was killed.
func TestSweeperDropsAnIdleTransfer(t *testing.T) {
	fx := orderFixtures(t)[0]
	dir := t.TempDir()
	tab := newTransferTable(dir, 20*time.Millisecond, 5*time.Millisecond, time.Now)
	const xfer = "0a1b2c3d4e5f6a7b"
	if err := tab.put(fx.request(xfer, 0, filepath.Join(t.TempDir(), "copied.sh"))); err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(dir, stagingPrefix+xfer)
	if !exists(t, staging) {
		t.Fatal("the first chunk staged nothing")
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		tab.mu.Lock()
		sweeping := tab.sweeping
		tab.mu.Unlock()
		if !sweeping && !exists(t, staging) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("5 s after a 20 ms idle limit: staging file exists=%v, sweeper running=%v", exists(t, staging), sweeping)
		}
	}
}

// Adopting at start takes only the agent's own staging files: other files in
// the temp folder, and names that are not a transfer id, stay.
func TestAdoptTakesOnlyStagingFiles(t *testing.T) {
	dir := t.TempDir()
	staged := filepath.Join(dir, stagingPrefix+"0123456789abcdef01234567")
	others := []string{
		filepath.Join(dir, stagingPrefix+"not-a-transfer"),
		filepath.Join(dir, "backroom-agent.log"),
	}
	for _, p := range append(others, staged) {
		writeFile(t, p, []byte("left by an earlier agent"), 0o600)
	}
	if err := os.Mkdir(filepath.Join(dir, stagingPrefix+"89abcdef01234567"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tab := newTransferTable(dir, time.Minute, 0, func() time.Time { return start })
	tab.adopt()
	tab.sweep(start.Add(time.Minute))
	if exists(t, staged) {
		t.Error("an adopted staging file outlived the idle time")
	}
	for _, p := range append(others, filepath.Join(dir, stagingPrefix+"89abcdef01234567")) {
		if !exists(t, p) {
			t.Errorf("adopt removed %s", filepath.Base(p))
		}
	}
}

// A cp cut off from the guest cannot send its abort; the agent then drops the
// transfer once it has been idle.
func TestPutCutOffFromTheGuestIsDroppedWhenIdle(t *testing.T) {
	c, wait := serveSessions(t)
	agentTemp(t)
	work := t.TempDir()
	src := filepath.Join(work, "big.bin")
	randomFile(t, src, 3*ChunkSize)
	sock, dials := c.Socket, 0
	c.Dial = func(ctx context.Context) (io.ReadWriteCloser, error) {
		if dials++; dials > 1 {
			return nil, errors.New("the guest's channel is gone")
		}
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}
	if err := c.Put(context.Background(), src, filepath.Join(work, "guest.bin")); err == nil || !strings.Contains(err.Error(), "channel is gone") {
		t.Fatalf("put cut off after its first chunk: %v", err)
	}
	wait() // the first chunk's answer is written and its session has ended
	left, err := filepath.Glob(filepath.Join(os.TempDir(), stagingPrefix+"*"))
	if err != nil || len(left) != 1 {
		t.Fatalf("staging files before the idle time passed: %v, %v", left, err)
	}
	transfers.sweep(time.Now().Add(transferIdle))
	if exists(t, left[0]) {
		t.Error("the staging file outlived the idle time")
	}
}
