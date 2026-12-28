package agentmux

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/comtest"
)

// comBroker is a broker of a guest on COM1. serve runs the guest's end, and
// can open the port again to restart the agent.
func comBroker(serve func(p *comtest.Port, guest io.ReadWriter)) (*Broker, *comtest.Port) {
	p := comtest.New()
	b := New(func(context.Context) (io.ReadWriteCloser, error) {
		// The guest has COM1 open before the host dials. Opened after the dial
		// returned, it would lose what the broker wrote first, as a restart does.
		guest := p.Open()
		go serve(p, guest)
		return p, nil
	}, -1)
	b.Unread = agent.COMLineMax
	return b, p
}

// Intent: what goes through the one console of a Windows guest at once does not
// add up to more than COM1 holds (decision 0069), whether it is copies, whose
// lines are answered one by one, connections that send, or connections that
// receive, whose acknowledgements nothing answers.
func TestBrokerNeverOverrunsACOMPort(t *testing.T) {
	b, port := comBroker(func(_ *comtest.Port, guest io.ReadWriter) { _ = agent.Serve(context.Background(), guest) })
	defer b.Close()
	client := agent.Client{Dial: b.Dial, Chunk: agent.COMChunk}
	echo := echoServer(t)
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	random := rand.NewChaCha8([32]byte{62})
	blob := func(n int) []byte {
		data := make([]byte, n)
		_, _ = random.Read(data)
		return data
	}
	var all sync.WaitGroup
	for i := range 8 {
		data := blob(30_000)
		all.Go(func() {
			tn, err := client.Tunnel(ctx, echo, "tcp")
			if err != nil {
				t.Errorf("connection %d: %v", i, err)
				return
			}
			defer func() { _ = tn.Close() }()
			sent := make(chan error, 1)
			go func() {
				_, err := tn.Write(data)
				if err == nil {
					err = tn.CloseWrite()
				}
				sent <- err
			}()
			got, err := io.ReadAll(tn)
			if werr := <-sent; werr != nil || err != nil || !bytes.Equal(got, data) {
				t.Errorf("connection %d: got %d of %d bytes back, write %v, read %v", i, len(got), len(data), werr, err)
			}
		})
	}
	for i := range 4 {
		data := blob(20_000)
		src, dst := filepath.Join(dir, fmt.Sprintf("in%d", i)), filepath.Join(dir, fmt.Sprintf("out%d", i))
		if err := os.WriteFile(src, data, 0o600); err != nil {
			t.Fatal(err)
		}
		all.Go(func() {
			if err := client.Put(ctx, src, dst); err != nil {
				t.Errorf("copy %d: %v", i, err)
			} else if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, data) {
				t.Errorf("copy %d arrived as %d of %d bytes (%v)", i, len(got), len(data), err)
			}
		})
	}
	all.Wait()
	if n := port.Dropped(); n != 0 {
		t.Errorf("COM1 dropped %d bytes", n)
	}
}

// bigPing is a request of about 3 KB: two do not fit COM1 together.
func bigPing(id uint64) []byte {
	data, _ := json.Marshal(agent.Request{ID: id, Op: agent.OpPing, Dir: strings.Repeat("d", 3000)})
	return append(data, '\n')
}

// Intent: a request that waits for room in COM1 does not wait for ever when the
// guest restarts and loses what was to make that room (decision 0069).
func TestPacedRequestGoesOutAfterTheGuestRestarted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := comBroker(func(p *comtest.Port, _ io.ReadWriter) {
			time.Sleep(40 * time.Second) // no agent runs; then one does, with an empty port
			_ = agent.Serve(context.Background(), p.Open())
		})
		defer b.Close()
		for id := range uint64(2) {
			c, err := b.Dial(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Write(bigPing(id + 1)); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if id == 0 {
				continue
			}
			start := time.Now()
			var resp agent.Response
			line, err := bufio.NewReader(c).ReadBytes('\n')
			if err != nil || json.Unmarshal(line, &resp) != nil || resp.ID != 2 || resp.Error != "" {
				t.Fatalf("answer = %q, %v", line, err)
			}
			if took := time.Since(start); took > time.Minute {
				t.Errorf("the request went out %s later, want within one more ping of the restart", took)
			}
		}
	})
}

// Intent: Broker.AskAgain, which the slow tests shorten, sets how long a waiting
// request takes to ask again. The guest here is back after 5 seconds, so a
// broker that asks every second sends the request well before the default 15.
func TestPacedRequestAsksAgainAtTheIntervalItIsGiven(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := comBroker(func(p *comtest.Port, _ io.ReadWriter) {
			time.Sleep(5 * time.Second)
			_ = agent.Serve(context.Background(), p.Open())
		})
		b.AskAgain = time.Second
		defer b.Close()
		var second io.ReadWriteCloser
		start := time.Now()
		for id := range uint64(2) {
			c, err := b.Dial(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Write(bigPing(id + 1)); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			second = c
		}
		var resp agent.Response
		line, err := bufio.NewReader(second).ReadBytes('\n')
		if err != nil || json.Unmarshal(line, &resp) != nil || resp.ID != 2 || resp.Error != "" {
			t.Fatalf("answer = %q, %v", line, err)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("the request went out after %s, want within a ping or two of the guest's return", took)
		}
	})
}

// Intent: a request that waits for room in COM1 ends with an error when the
// console goes, like one that was already sent (decision 0037), and does not
// hold up the broker's end: "backroom stop" kills a helper that takes over 3
// seconds.
func TestPacedRequestEndsWithItsConsole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, port := comBroker(func(*comtest.Port, io.ReadWriter) {})
		var second io.ReadWriteCloser
		for id := range uint64(2) {
			c, err := b.Dial(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Write(bigPing(id + 1)); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			second = c
		}
		_ = port.Close()
		var resp agent.Response
		line, err := bufio.NewReader(second).ReadBytes('\n')
		if err != nil || json.Unmarshal(line, &resp) != nil || resp.ID != 2 || resp.Error == "" {
			t.Errorf("answer = %q, %v; want an error", line, err)
		}
		start := time.Now()
		b.Close()
		if took := time.Since(start); took > time.Second {
			t.Errorf("the broker took %s to close, waiting for a request that cannot go out", took)
		}
	})
}
