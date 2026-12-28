package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// lossCommand writes one line to stdout and one to stderr, each in one write
// and so in one frame, and exits 3.
var lossCommand = []string{"sh", "-c", `printf 'out-1\nout-2\nout-3\n'; printf 'err-1\n' >&2; exit 3`}

const (
	lossStdout = "out-1\nout-2\nout-3\n"
	lossStderr = "err-1\n"
	lossCode   = 3
)

// The rule, from the ask that an exec on a Linux guest on Hyper-V deliver the
// command's whole output or fail, never exit 0 with part of it missing:
// whatever single run of bytes the channel loses from one of an exec's
// answers, or single byte it changes, the exec gives back the command's whole
// output and its exit code, or fails with an error that says what was lost
// (decision 0071). A Linux guest's COM1 under Hyper-V loses such runs (decision
// 0070), and a frame that loses one can still parse, or go missing whole.
//
// The check is bounded: every run of 1 to 16 bytes, a 16550 FIFO's worth, and
// every single byte with its lowest bit flipped, at every offset of the stdout
// frame, the stderr frame and the final frame of lossCommand. Each case runs
// the real client in a synctest bubble, so the watch of decision 0060 pings on
// its real clock when a loss leaves the client waiting.
//
// The agent runs the same command whatever the line loses, so at every offset
// the client gets the answers the real agent gave to one real exec
// (replayedAgent). A replay cannot show that the agent lets go of an exec whose
// answer was lost, so the first, the middle and the last offset also run against
// the real agent and a real command.
func TestEveryRunLostOrByteChangedInAnExecAnswerIsCaught(t *testing.T) {
	skipWindows(t)
	targets := []struct {
		name  string
		which func(answer []byte) bool
	}{
		{"the stdout frame", func(a []byte) bool { return bytes.Contains(a, []byte(`"stream":"stdout"`)) }},
		{"the stderr frame", func(a []byte) bool { return bytes.Contains(a, []byte(`"stream":"stderr"`)) }},
		{"the final frame", func(a []byte) bool { return bytes.Contains(a, []byte(`"done":true`)) }},
	}
	// A run of 0 bytes stands for a byte the line changes: its lowest bit
	// flipped.
	for _, tg := range targets {
		for run := 0; run <= 16; run++ {
			name := fmt.Sprintf("%s, %d bytes lost", tg.name, run)
			if run == 0 {
				name = tg.name + ", a byte changed"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					var armed atomic.Bool
					var at, size int
					lossy := func(int) *lossyAnswers {
						if !armed.CompareAndSwap(true, false) {
							return nil
						}
						if run == 0 {
							return &lossyAnswers{which: tg.which, lose: flipBit(at, &size)}
						}
						return &lossyAnswers{which: tg.which, lose: loseRun(at, run, &size)}
					}
					whole, failed := 0, 0
					// try runs one exec whose answer is damaged at offset at.
					try := func(c Client) {
						armed.Store(true)
						ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
						var stdout, stderr syncBuf
						code, err := c.ExecStream(ctx, lossCommand, nil, "", "", &stdout, &stderr)
						cancel()
						lost := fmt.Sprintf("losing %d bytes at offset %d of a %d byte answer", run, at, size)
						if run == 0 {
							lost = fmt.Sprintf("changing the byte at offset %d of a %d byte answer", at, size)
						}
						switch {
						case err != nil && !errors.Is(err, ErrOutputLost) && !errors.Is(err, ErrAnswerLost):
							t.Fatalf("%s: the exec failed with %v, want an error that says what was lost", lost, err)
						case err != nil:
							failed++
						case code != lossCode || stdout.String() != lossStdout || stderr.String() != lossStderr:
							t.Fatalf("%s: exit %d with stdout %q and stderr %q, want exit %d with %q and %q, or an error",
								lost, code, stdout.String(), stderr.String(), lossCode, lossStdout, lossStderr)
						default:
							whole++
						}
					}
					// The answer's length varies with its id's digits, up to 20, so
					// the offsets run 20 past the last answer's end; damage that
					// would end past its own answer changes nothing.
					replay := replayedAgent(t, lossy, Request{Op: OpExecStream, Command: lossCommand})
					for at = 0; at == 0 || at+max(run, 1) <= size+20; at++ {
						try(replay)
					}
					agent := lossyAgent(t, lossy)
					for _, at = range []int{0, size / 2, size - max(run, 1)} {
						try(agent)
					}
					t.Logf("%d losses failed the exec, %d left it whole", failed, whole)
				})
			})
		}
	}
}

// flipBit returns a lose that flips the lowest bit of the answer's byte at
// offset at, and records the answer's length before the change.
func flipBit(at int, length *int) func([]byte) []byte {
	return func(answer []byte) []byte {
		*length = len(answer)
		if at >= len(answer) {
			return answer
		}
		changed := append([]byte(nil), answer...)
		changed[at] ^= 1
		return changed
	}
}

// An agent built before decision 0071 sends no sums and no totals, and its
// output passes unchecked.
func TestOutputCheckPassesTheOutputOfAnAgentThatSendsNoSums(t *testing.T) {
	check := newOutputCheck()
	for _, frame := range []Response{
		{ID: 1, Stream: StreamStdout, Data: []byte(lossStdout)},
		{ID: 1, Stream: StreamStderr, Data: []byte(lossStderr)},
	} {
		if !check.take(frame) {
			t.Errorf("the %s frame of an agent that sends no sums was refused", frame.Stream)
		}
	}
	if err := check.end(Response{ID: 1, Done: true, ExitCode: lossCode}); err != nil {
		t.Errorf("the final frame of an agent that sends no sums: %v", err)
	}
}
