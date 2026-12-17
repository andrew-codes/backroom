package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// A put or get stages its tar stream in a file in the agent's temp folder while
// the chunks cross the channel (stagingPrefix plus the transfer id). The agent
// removes that file when the transfer ends: after its last chunk, after a
// failed chunk, when the host aborts it (OpAbort), and when the host stops
// asking without a word, which only the agent's clock can tell.

const (
	stagingPrefix = "backroom-xfer-"

	// transferIdle is how long a transfer may have no chunk in progress before
	// the agent drops it and removes its staging file. It counts from when the
	// answer to the last chunk was written, since a get's answer takes minutes
	// to cross a COM port (decision 0049). What is left between two chunks is
	// one request crossing to the guest, seconds even there, so ten minutes
	// leaves wide room.
	transferIdle = 10 * time.Minute

	// sweepEvery is how often the agent looks for idle transfers while it has
	// any, so an abandoned staging file goes within transferIdle plus this.
	sweepEvery = time.Minute
)

var xferPattern = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// transfers is the agent's table of the transfers it is staging.
var transfers = newTransferTable("", transferIdle, sweepEvery, time.Now)

// AdoptStaging puts every staging file the agent's temp folder already holds
// under the idle rule, as if its transfer had just answered a chunk. Those are
// left by an agent that stopped mid-transfer, such as when the guest
// restarted. The agent's main calls it once, before it serves.
func AdoptStaging() { transfers.adopt() }

// transfer is what the agent keeps of one put or get between its chunks.
type transfer struct {
	// mu is held while a chunk or an abort works on the staging file, so an
	// abort never removes a file a chunk is writing or reading.
	mu sync.Mutex
	// ended is set, under mu, once the staging file is gone for good: after
	// the last chunk, a failed chunk or an abort. A chunk of an ended transfer
	// fails, so a chunk the host sent before its abort, but which the agent
	// handles after it, cannot stage the file again.
	ended bool

	// uses and last are guarded by the table's mu.
	uses int       // chunks and aborts being handled or answered
	last time.Time // when the last use ended
}

type transferTable struct {
	dir   string        // where staging files go; empty means os.TempDir()
	idle  time.Duration // transferIdle
	every time.Duration // sweepEvery; zero starts no sweeper, for tests that call sweep
	now   func() time.Time

	mu       sync.Mutex
	m        map[string]*transfer
	sweeping bool
}

func newTransferTable(dir string, idle, every time.Duration, now func() time.Time) *transferTable {
	return &transferTable{dir: dir, idle: idle, every: every, now: now, m: map[string]*transfer{}}
}

// staging is the path of transfer xfer's staging file.
func (t *transferTable) staging(xfer string) (string, error) {
	if !xferPattern.MatchString(xfer) {
		return "", fmt.Errorf("invalid transfer id %q", xfer)
	}
	dir := t.dir
	if dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, stagingPrefix+xfer), nil
}

// use opens a use of transfer xfer and returns its end. The transfer is not
// dropped while a use is open, and its idle time starts again when the last
// open use ends.
func (t *transferTable) use(xfer string) (*transfer, func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.m[xfer]
	if tr == nil {
		tr = &transfer{}
		t.m[xfer] = tr
		t.startSweeper()
	}
	tr.uses++
	return tr, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		tr.uses--
		tr.last = t.now()
	}
}

// hold keeps the transfer of a put or get request in use until the returned
// func is called; Serve calls it once the request's answer is written. For any
// other request it does nothing.
func (t *transferTable) hold(req Request) func() {
	if (req.Op != OpPut && req.Op != OpGet) || !xferPattern.MatchString(req.Xfer) {
		return func() {}
	}
	_, done := t.use(req.Xfer)
	return done
}

// sweep drops every transfer that has no use open and whose last use ended at
// least the idle time before now, removing its staging file, and reports how
// many transfers remain. A transfer whose file cannot be removed stays, so the next sweep
// tries again.
func (t *transferTable) sweep(now time.Time) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	for xfer, tr := range t.m {
		// No use is open, so nothing holds tr.mu or has the file open.
		if tr.uses > 0 || now.Sub(tr.last) < t.idle {
			continue
		}
		if p, err := t.staging(xfer); err == nil {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				tracef("transfer %s: removing its idle staging file: %v", xfer, err)
				continue
			}
		}
		// An ended transfer only leaves its entry behind; the removal above
		// still runs for it in case its own removal failed.
		if !tr.ended {
			tracef("transfer %s: dropped after %s idle", xfer, now.Sub(tr.last).Round(time.Second))
		}
		delete(t.m, xfer)
	}
	return len(t.m)
}

// startSweeper starts the goroutine that sweeps while the table has
// transfers. The caller holds t.mu.
func (t *transferTable) startSweeper() {
	if t.every <= 0 || t.sweeping {
		return
	}
	t.sweeping = true
	go func() {
		tick := time.NewTicker(t.every)
		defer tick.Stop()
		for range tick.C {
			if t.sweep(t.now()) > 0 {
				continue
			}
			t.mu.Lock()
			if len(t.m) == 0 { // a use may have added one since the sweep
				t.sweeping = false
				t.mu.Unlock()
				return
			}
			t.mu.Unlock()
		}
	}()
}

// abort ends transfer xfer at the host's request and removes its staging file.
// An abort of a transfer the agent does not know, or that already ended, does
// nothing more than mark it ended.
func (t *transferTable) abort(xfer string) error {
	staging, err := t.staging(xfer)
	if err != nil {
		return err
	}
	tr, done := t.use(xfer)
	defer done()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.ended = true
	if err := os.Remove(staging); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// adopt puts the staging files already in the temp folder under the idle rule.
func (t *transferTable) adopt() {
	dir := t.dir
	if dir == "" {
		dir = os.TempDir()
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		tracef("staging: cannot list %s: %v", dir, err)
		return
	}
	for _, e := range entries {
		xfer, ok := strings.CutPrefix(e.Name(), stagingPrefix)
		if !ok || !xferPattern.MatchString(xfer) || !e.Type().IsRegular() {
			continue
		}
		tracef("transfer %s: adopted a staging file an earlier agent left", xfer)
		_, done := t.use(xfer)
		done()
	}
}

// errEnded is the error of a chunk that arrives after its transfer ended.
func errEnded(xfer string) error {
	return fmt.Errorf("transfer %s already ended (aborted, failed or finished)", xfer)
}

// errNotStaged is the error of a later chunk whose staging file is gone, which
// happens when the agent dropped the transfer as idle.
func errNotStaged(xfer string) error {
	return fmt.Errorf("transfer %s is not staged: the agent drops a transfer after %s with no chunk", xfer, transferIdle)
}
