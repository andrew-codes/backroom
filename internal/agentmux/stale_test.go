package agentmux

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
)

// readGuestRequest is the next request on a console's guest end.
func readGuestRequest(t *testing.T, br *bufio.Reader) agent.Request {
	t.Helper()
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Error(err)
			return agent.Request{}
		}
		var req agent.Request
		if json.Unmarshal(line, &req) == nil && req.Op != "" {
			return req
		}
	}
}

// A guest with `ports` is reached through the broker, which must do for its
// clients what decision 0060 has the client do on the console itself: find the
// agent's answer behind what an earlier connection left there, and pass on
// that a restarted agent does not hold the request.
func TestBrokerBringsTheAnswerBehindAStalePieceAndEndsALostExec(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := New(func(context.Context) (io.ReadWriteCloser, error) {
			host, guest := net.Pipe()
			go func() {
				defer func() { _ = guest.Close() }()
				br := bufio.NewReader(guest)
				ping := readGuestRequest(t, br)
				data, _ := json.Marshal(agent.Response{ID: ping.ID})
				_, _ = guest.Write(append([]byte(`{"id":7,"exit_code":0,"featu`), append(data, '\n')...))
				readGuestRequest(t, br) // the exec, with whose agent it is lost
				_ = agent.Serve(context.Background(), struct {
					io.Reader
					io.Writer
				}{br, guest})
			}()
			return host, nil
		}, -1)
		defer b.Close()

		start := time.Now()
		_, err := agent.Client{Dial: b.Dial}.ExecStream(t.Context(), []string{"make"}, nil, "", "", &bytes.Buffer{}, nil)
		if !errors.Is(err, agent.ErrAnswerLost) {
			t.Fatalf("err = %v, want ErrAnswerLost", err)
		}
		if took := time.Since(start); took > 30*time.Second {
			t.Errorf("took %s, want at most 30s: the first ping's answer or the one that ends the wait was lost", took)
		}
	})
}
