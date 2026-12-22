package agent

import (
	"io"
	"time"
)

// outputGrace is how long, in all, a command's output may keep the agent
// waiting for more once the command has exited. A process the command left
// behind can hold the output open without writing, and the grace is what ends
// such an exec. Only time spent waiting on the output counts. The time the
// agent spends sending what it read never does: a slow console or a host that
// stops reading can make that minutes, and a limit that counted it would cut
// the output while it is still on its way (decision 0071).
const outputGrace = 3 * time.Second

// outputAfterExit is the most the agent reads from one output once the command
// has exited. A pipe or a terminal holds less (a Linux pipe grows to 1 MiB for
// a process without privileges), so the output beyond it was written after the
// exit, by a process the command left behind that keeps writing. Stopping
// there cuts the output, and the final answer says so.
const outputAfterExit = 1 << 20

// outputCut is the error of the final answer of a command whose output the
// agent stopped reading while more was coming.
const outputCut = "the command exited, but a process it started kept writing to its output, so the agent stopped reading it: the output is incomplete"

// readResult is what one Read of a command's output returned.
type readResult struct {
	n   int
	err error
}

// copyOutput copies a command's output r to dst until r ends, and reports
// whether it stopped while more was coming. release unblocks a Read of r in
// flight and ends r; copyOutput calls it once before it returns. exited closes
// when the command exits.
//
// While the command runs it copies at the pace dst takes, which holds the
// command back when the host reads slowly. Once the command has exited it goes
// on until r ends, and stops early in two cases only. r kept it waiting
// outputGrace in all since the exit: a process the command left behind holds
// the output open. Or more than outputAfterExit bytes came since the exit: such
// a process keeps writing, and the output is cut. A Read that returns when r is
// released also cuts the output, since something was still writing. err is
// dst's, which fails once the host has gone.
//
// A read error ends the copy as the end of r does: a terminal's master answers
// EIO once nothing holds the terminal any more.
func copyOutput(dst io.Writer, r io.Reader, release func(), exited <-chan struct{}) (cut bool, err error) {
	buf := make([]byte, chunkSize)
	ask := make(chan struct{})
	got := make(chan readResult, 1)
	go func() {
		for range ask {
			n, err := r.Read(buf)
			got <- readResult{n, err}
		}
	}()
	reading := false // a Read is in flight, so buf is the reader's
	// stop releases r and waits for the Read in flight, which returns what it
	// took meanwhile.
	stopped := false
	stop := func() (late int) {
		if stopped {
			return 0
		}
		stopped = true
		release()
		if !reading {
			return 0
		}
		reading = false
		return (<-got).n
	}
	defer func() {
		stop()
		close(ask)
	}()

	var waited time.Duration // time r kept the copy waiting since the exit
	var after int            // bytes read since the exit
	for {
		if !reading {
			ask <- struct{}{}
			reading = true
		}
		var res readResult
		start := time.Now()
		if exited != nil {
			select {
			case res = <-got:
			case <-exited:
				exited = nil
				continue
			}
		} else {
			// Data that is ready wins over a grace that has just run out.
			select {
			case res = <-got:
			default:
				timer := time.NewTimer(outputGrace - waited)
				select {
				case res = <-got:
					timer.Stop()
				case <-timer.C:
					if late := stop(); late > 0 {
						_, err := dst.Write(buf[:late])
						return true, err
					}
					return false, nil
				}
			}
			waited += time.Since(start)
			after += res.n
		}
		reading = false
		if res.n > 0 {
			if _, err := dst.Write(buf[:res.n]); err != nil {
				return false, err
			}
		}
		if res.err != nil {
			return false, nil
		}
		if after > outputAfterExit {
			return true, nil
		}
	}
}
