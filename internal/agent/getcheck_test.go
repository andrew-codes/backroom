package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// lossyAnswers is the host end of a channel to the agent that loses a run of
// the agent's bytes on the way to the host, as Hyper-V's COM1 does from a
// Linux guest (decision 0070). Each connection carries the ping's answer, then
// the answers to one request; lose, when set, changes the first of those, or
// the first which picks when which is set. seen, when set, is told each
// request but the ping on its way to the agent.
type lossyAnswers struct {
	net.Conn
	br      *bufio.Reader
	lines   int
	picked  bool
	pending []byte
	lose    func(answer []byte) []byte
	which   func(answer []byte) bool
	seen    func(req Request)
}

func (c *lossyAnswers) Read(p []byte) (int, error) {
	if len(c.pending) == 0 {
		line, err := c.br.ReadBytes('\n')
		if len(line) == 0 {
			return 0, err
		}
		if c.lines++; c.lose != nil && c.picks(line) {
			line = c.lose(line)
		}
		c.pending = line
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

// picks reports whether lose changes line, the lines-th on the connection.
func (c *lossyAnswers) picks(line []byte) bool {
	if c.lines < 2 || c.picked || (c.which != nil && !c.which(line)) {
		return false
	}
	c.picked = true
	return true
}

// Write passes p on; the client writes each request in one call.
func (c *lossyAnswers) Write(p []byte) (int, error) {
	var req Request
	if c.seen != nil && json.Unmarshal(bytes.TrimSpace(p), &req) == nil && req.Op != OpPing {
		c.seen(req)
	}
	return c.Conn.Write(p)
}

// loseRun returns a lose that takes out run bytes of the answer from offset
// at, and records the answer's length before the loss.
func loseRun(at, run int, length *int) func([]byte) []byte {
	return func(answer []byte) []byte {
		*length = len(answer)
		if at+run > len(answer) {
			return answer
		}
		return append(append([]byte(nil), answer[:at]...), answer[at+run:]...)
	}
}

// ownTransfers gives the agent a transfer table of its own for the test, with
// no sweeper. A sweeper started in a synctest bubble belongs to that bubble,
// and one started outside reads the real clock, years past a bubble's, so it
// would drop a bubble's transfers between two chunks. Call it from a test that
// is not parallel, before it starts the agent.
func ownTransfers(t *testing.T) {
	t.Helper()
	old := transfers
	transfers = newTransferTable("", transferIdle, 0, time.Now)
	t.Cleanup(func() { transfers = old })
}

// lossyAgent serves the real agent on in-memory connections, one per request
// as Client makes them, and returns a client with Chunk set, as the Hyper-V
// driver makes it. Each new connection asks pick how to change it; pick gets
// the number of the connection, from 1, and returns nil to change nothing.
// Cleanup waits for every session to end.
func lossyAgent(t *testing.T, pick func(n int) *lossyAnswers) Client {
	return lossyGuest(t, func(guest net.Conn) { _ = Serve(context.Background(), guest) }, pick)
}

// lossyGuest is lossyAgent with serve as the guest's end of each connection.
func lossyGuest(t *testing.T, serve func(guest net.Conn), pick func(n int) *lossyAnswers) Client {
	t.Helper()
	var sessions sync.WaitGroup
	var dials atomic.Int32
	t.Cleanup(sessions.Wait)
	return Client{Chunk: COMChunk, Dial: func(context.Context) (io.ReadWriteCloser, error) {
		host, guest := net.Pipe()
		sessions.Go(func() {
			defer func() { _ = guest.Close() }()
			serve(guest)
		})
		lc := pick(int(dials.Add(1)))
		if lc == nil {
			return host, nil
		}
		lc.Conn, lc.br = host, bufio.NewReader(host)
		return lc, nil
	}}
}

// replayedAgent is lossyAgent with the answers the real agent gave to a ping
// and to asked, recorded once and sent under each request's own ID. Any other
// request goes to the real agent, as does everything after it on that
// connection. A check that asks thousands of times for the same bytes spends
// most of its time in the agent, which starts a command for each exec.
func replayedAgent(t *testing.T, pick func(n int) *lossyAnswers, asked Request) Client {
	t.Helper()
	answers := map[string][][]byte{OpPing: agentAnswers(t, Request{Op: OpPing}), asked.Op: agentAnswers(t, asked)}
	return lossyGuest(t, func(guest net.Conn) {
		br := bufio.NewReader(guest)
		for {
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			// A request is {"id":<id>,"op":"<op>", then the rest. A ping about
			// another request names it in "of".
			req, ok := bytes.CutPrefix(line, []byte(`{"id":`))
			if !ok {
				continue // the newline that ends what an earlier client left on the line
			}
			id, rest, _ := bytes.Cut(req, []byte(`,"op":"`))
			op, rest, _ := bytes.Cut(rest, []byte(`"`))
			recorded, ok := answers[string(op)]
			if !ok || bytes.Contains(rest, []byte(`"of":`)) {
				_ = Serve(context.Background(), struct {
					io.Reader
					io.Writer
				}{io.MultiReader(bytes.NewReader(line), br), guest})
				return
			}
			for _, answer := range recorded {
				_, _ = guest.Write(slices.Concat([]byte(`{"id":`), id, answer)) // the host may have hung up
			}
		}
	}, pick)
}

// agentAnswers returns the lines the real agent answers req with, each without
// its opening {"id":1.
func agentAnswers(t *testing.T, req Request) [][]byte {
	t.Helper()
	host, guest := net.Pipe()
	defer func() { _ = host.Close() }()
	go func() { _ = Serve(context.Background(), guest) }()
	req.ID = 1
	send(t, host, req)
	br := bufio.NewReader(host)
	var lines [][]byte
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("the agent hung up after %d answers to %s: %v", len(lines), req.Op, err)
		}
		answer, ok := bytes.CutPrefix(line, []byte(`{"id":1`))
		if !ok {
			t.Fatalf("the agent answered %s with %q", req.Op, line)
		}
		lines = append(lines, answer)
		if req.Op != OpExecStream || bytes.Contains(answer, []byte(`"done":true`)) {
			return lines
		}
	}
}

// A cp out of a Linux guest on Hyper-V once exited 0 with a file of the right
// size and the wrong bytes: COM1 lost 4, then 12 base64 characters of a get's
// answer, which still parsed. The plain build lost such a run in two copies of
// three. Whatever single run an answer loses, Get must copy the guest's file
// byte for byte, and leave no staging file in the guest.
//
// The copies run in a synctest bubble, so the watch of decision 0060 pings on
// its real clock.
func TestGetCopiesWholeWhenAnAnswerLosesARun(t *testing.T) {
	noStaging := agentTemp(t)
	ownTransfers(t)
	work := t.TempDir()
	src := filepath.Join(work, "x.bin")
	// 40000 bytes make a 41,984 byte tar stream: two whole chunks of
	// COMGetChunk and a last one of 9,216 bytes.
	randomFile(t, src, 40000)
	want, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dataAt := func(answer []byte) int { return bytes.Index(answer, []byte(`"data":"`)) + len(`"data":"`) }
	sumField := regexp.MustCompile(`,"sum":"[0-9a-f]{8}"`)
	// stops marks a loss that leaves no line the client can tell as its
	// answer: only the watch's ping ends the wait, by the agent's answer to it
	// ending the line or saying it sent the answer. The other cases must be
	// caught as soon as the answer arrives.
	cases := []struct {
		name  string
		conn  int // which connection loses the run: 1 carries the first chunk, 3 the last
		stops bool
		lose  func(answer []byte) []byte
	}{
		{"12 base64 characters, as the third copy lost", 1, false, func(a []byte) []byte { return cut(a, dataAt(a)+10000, 12) }},
		{"4 base64 characters, as the first copy lost", 2, false, func(a []byte) []byte { return cut(a, dataAt(a)+17089, 4) }},
		{"5 base64 characters, which leave the answer unreadable", 1, false, func(a []byte) []byte { return cut(a, dataAt(a)+300, 5) }},
		{"4 base64 characters of the last chunk", 3, false, func(a []byte) []byte { return cut(a, dataAt(a)+400, 4) }},
		{"the answer's newline", 2, true, func(a []byte) []byte { return a[:len(a)-1] }},
		{"the answer's opening", 1, true, func(a []byte) []byte { return a[3:] }},
		{"the end of the stream", 3, false, func(a []byte) []byte {
			return cut(a, bytes.Index(a, []byte(`,"done":true`)), len(`,"done":true`))
		}},
		{"4 base64 characters, from an agent that sends no sum", 2, false, func(a []byte) []byte {
			return cut(sumField.ReplaceAll(a, nil), dataAt(a)+400, 4)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := lossyAgent(t, func(n int) *lossyAnswers {
					if n == tc.conn {
						return &lossyAnswers{lose: tc.lose}
					}
					return nil
				})
				ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
				defer cancel()
				dst := filepath.Join(t.TempDir(), "x.bin")
				start := time.Now()
				if err := c.Get(ctx, src, dst); err != nil {
					t.Fatalf("Get: %v", err)
				}
				took := time.Since(start)
				if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, want) {
					t.Fatalf("the copy differs from the guest's file: %d bytes, want %d (%v)", len(got), len(want), err)
				}
				switch {
				case !tc.stops && took >= watchPing:
					t.Errorf("took %s, want the damage caught before the watch pings, %s", took, watchPing)
				case tc.stops && took > 2*watchPing:
					t.Errorf("took %s, want the damage caught by the watch's first ping, within %s", took, 2*watchPing)
				}
				noStaging("a get that lost " + tc.name)
			})
		})
	}
}

// The agent packs the stream on any first chunk, even of a transfer it has
// dropped for idleness, so a get that asked for its first chunk again under
// the same transfer could stage a transfer that had ended (decision 0052). A
// first chunk that arrives damaged is asked for again under a new transfer,
// and the old one is aborted.
func TestGetAsksForAFirstChunkAgainUnderANewTransfer(t *testing.T) {
	noStaging := agentTemp(t)
	src := filepath.Join(t.TempDir(), "x.bin")
	randomFile(t, src, 40000)
	var mu sync.Mutex
	var sent []Request
	c := lossyAgent(t, func(n int) *lossyAnswers {
		lc := &lossyAnswers{seen: func(req Request) {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, req)
		}}
		if n == 1 {
			lc.lose = func(a []byte) []byte { return cut(a, bytes.Index(a, []byte(`"data":"`))+300, 12) }
		}
		return lc
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Get(ctx, src, filepath.Join(t.TempDir(), "x.bin")); err != nil {
		t.Fatalf("Get: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	names := map[string]string{}
	var got []string
	for _, req := range sent {
		if _, ok := names[req.Xfer]; !ok {
			names[req.Xfer] = fmt.Sprintf("transfer %d", len(names)+1)
		}
		got = append(got, fmt.Sprintf("%s %s at %d", req.Op, names[req.Xfer], req.Offset))
	}
	// 40000 bytes make a 41,984 byte tar stream: chunks at 0, 16384 and 32768.
	want := []string{
		"get transfer 1 at 0",
		"abort transfer 1 at 0",
		"get transfer 2 at 0",
		"get transfer 2 at 16384",
		"get transfer 2 at 32768",
		"abort transfer 2 at 0",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the agent was asked\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
	noStaging("a get whose first chunk was asked for again")
}

// cut takes run bytes out of b from offset at.
func cut(b []byte, at, run int) []byte {
	return append(append([]byte(nil), b[:at]...), b[at+run:]...)
}

// A chunk that loses a run every time it is asked for ends the copy with an
// error that says so, and the transfer is still ended in the guest.
func TestGetFailsWhenAChunkArrivesDamagedEveryTime(t *testing.T) {
	noStaging := agentTemp(t)
	work := t.TempDir()
	src := filepath.Join(work, "x.bin")
	randomFile(t, src, 40000)
	c := lossyAgent(t, func(n int) *lossyAnswers {
		if n >= 2 && n < 2+getTries { // every ask for the second chunk
			return &lossyAnswers{lose: func(a []byte) []byte {
				i := bytes.Index(a, []byte(`"data":"`)) + 1000
				return cut(a, i, 12)
			}}
		}
		return nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := c.Get(ctx, src, filepath.Join(work, "copy.bin"))
	if err == nil || !strings.Contains(err.Error(), "did not arrive whole in 4 tries") {
		t.Fatalf("Get = %v, want the chunk named as damaged 4 times", err)
	}
	noStaging("a get that gave up on a damaged chunk")
}

// The sum is CRC-32C, which hosts and agents of different builds must agree
// on; e3069283 is its published check value, the sum of "123456789".
func TestChunkSumIsCRC32C(t *testing.T) {
	if got := chunkSum([]byte("123456789")); got != "e3069283" {
		t.Fatalf("chunkSum(123456789) = %s, want e3069283", got)
	}
}

// The rule, from the ask that a cp out of a Linux guest on Hyper-V come back
// byte for byte: whatever single run of bytes the channel loses from the
// agent's answer to a get, the chunk the client takes is the agent's chunk,
// byte for byte, and the client gets it by asking again.
//
// The check is bounded: every run of 1 to 16 bytes, a 16550 FIFO's worth, at
// every offset of the answer line, for the first chunk, one in the middle and
// the last one, from this agent, and for the one in the middle from an agent
// that sends no sum. Each case runs the real client in a synctest bubble, so
// the watch of decision 0060 pings on its real clock; what it must get is read
// from the agent's staging file. A chunk whose answer lost a run is asked for
// again, and that answer loses the run at the next offset, up to the last ask,
// which nothing changes.
//
// The agent answers every ask for a chunk with the same bytes, so at every
// offset the client gets the answer the real agent gave once (replayedAgent).
// The first, the middle and the last offsets also run against the real agent.
func TestEveryRunLostFromAGetAnswerIsCaught(t *testing.T) {
	noStaging := agentTemp(t)
	ownTransfers(t)
	t.Cleanup(func() { noStaging("the asks again and their aborts") })
	src := filepath.Join(t.TempDir(), "notes.bin")
	// 600 bytes make a 2,560 byte tar stream: a header block, the data padded
	// to two blocks and two empty blocks.
	randomFile(t, src, 600)
	// The first chunk is the shortest: asking for it again aborts a transfer,
	// the slowest part of a case.
	targets := []struct {
		name          string
		offset        int64
		length, chunk int // what the client asks for, and what the agent has there
		noSum         bool
	}{
		{"the first chunk", 0, 100, 100, false},
		{"a chunk that is not the last", 300, 300, 300, false},
		{"the last chunk", 2400, 300, 160, false},
		{"a chunk that is not the last, from an agent that sends no sum", 300, 300, 300, true},
	}
	for _, tg := range targets {
		for run := 1; run <= 16; run++ {
			t.Run(fmt.Sprintf("%s, %d bytes", tg.name, run), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					// spoil is how many more answers with a chunk lose a run, the
					// next one at offset at.
					var spoil, at, size, lost int
					lossy := func(int) *lossyAnswers {
						return &lossyAnswers{
							which: func(a []byte) bool { return spoil > 0 && bytes.Contains(a, []byte(`"data":"`)) },
							lose: func(a []byte) []byte {
								if tg.noSum {
									a = cut(a, bytes.Index(a, []byte(`,"sum":"`)), len(`,"sum":"01234567"`))
								}
								a = loseRun(at, run, &size)(a)
								if len(a) < size {
									lost++
								}
								spoil--
								at++
								return a
							},
						}
					}
					agent := lossyAgent(t, lossy)
					// chunkOf is the ask for the chunk at offset of transfer xfer, or
					// of a new one for the first chunk.
					chunkOf := func(xfer string, offset int64) Request {
						return Request{Op: OpGet, Path: src, Xfer: xfer, Offset: offset, Length: tg.length, Keep: true}
					}
					first := chunkOf("", 0)
					if _, err := agent.getChunk(context.Background(), &first); err != nil {
						t.Fatalf("staging the stream: %v", err)
					}
					xfer := first.Xfer
					defer agent.abort(context.Background(), xfer)
					stream, err := os.ReadFile(filepath.Join(os.TempDir(), stagingPrefix+xfer))
					if err != nil {
						t.Fatal(err)
					}
					want := stream[tg.offset:min(tg.offset+int64(tg.length), int64(len(stream)))]
					if len(want) != tg.chunk {
						t.Fatalf("the agent staged %d bytes at offset %d, want %d", len(want), tg.offset, tg.chunk)
					}
					// try asks for the chunk until it arrives whole.
					try := func(c Client) {
						from := at
						spoil = getTries - 1
						ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
						defer cancel()
						req := chunkOf(xfer, tg.offset)
						resp, err := c.getChunk(ctx, &req)
						if req.Xfer != xfer {
							c.abort(context.Background(), req.Xfer)
						}
						if err != nil {
							t.Fatalf("losing %d bytes at offsets %d to %d of a %d byte answer, one after the other: %v", run, from, at-1, size, err)
						}
						if !bytes.Equal(resp.Data, want) {
							t.Fatalf("losing %d bytes at offset %d of a %d byte answer: took %d bytes that differ from the agent's %d", run, at-1, size, len(resp.Data), len(want))
						}
					}
					// The answer's length varies with its id's digits, up to 20, so
					// the offsets run 20 past the last answer's end; a run that
					// would end past its own answer loses nothing.
					replay := replayedAgent(t, lossy, chunkOf(xfer, tg.offset))
					for at == 0 || at+run <= size+20 {
						try(replay)
					}
					for _, at = range []int{0, size / 2, size - run} {
						try(agent)
					}
					t.Logf("lost a run at %d offsets", lost)
				})
			})
		}
	}
}
