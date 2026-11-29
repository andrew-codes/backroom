package agent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// cancelGrace is how long ExecStream keeps reading after its context ends, for
// the output the guest produced and the stopped command's exit code. It is a
// variable so tests can shorten it.
var cancelGrace = 5 * time.Second

// Client is the host side of the channel. Socket is the unix socket QEMU
// exposes for the guest's serial port. Dial, when set, replaces the unix
// socket dial; the Hyper-V driver uses it to reach the guest's COM1 named pipe.
type Client struct {
	Socket string
	Dial   func(ctx context.Context) (io.ReadWriteCloser, error)
}

// Ping succeeds once the guest agent answers.
func (c Client) Ping(ctx context.Context) error {
	_, err := c.do(ctx, Request{Op: OpPing})
	return err
}

// WaitReady pings until the agent answers, the context ends or timeout passes.
func (c Client) WaitReady(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	for {
		pctx, pcancel := context.WithTimeout(ctx, 2*time.Second)
		last = c.Ping(pctx)
		pcancel()
		if last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("guest agent not ready after %s: %w", timeout, last)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// Exec runs a command in the guest and waits for it to finish.
//
// env may carry secrets: it travels only on the channel and is never logged or
// stored. user, when set, is the guest account the command runs as.
func (c Client) Exec(ctx context.Context, command []string, env map[string]string, dir, user string) (Response, error) {
	resp, err := c.do(ctx, Request{Op: OpExec, Command: command, Env: env, Dir: dir, User: user})
	if err != nil {
		return Response{}, err
	}
	if resp.Error != "" {
		return resp, fmt.Errorf("guest exec: %s", resp.Error)
	}
	return resp, nil
}

// ExecStream runs a command in the guest and copies its output to stdout and
// stderr as the guest produces it, then returns the command's exit code. A nil
// writer discards that stream.
//
// When ctx ends, the guest is asked to stop the command, the output produced up
// to then is still delivered and the error is ctx.Err(). Guests whose agent
// predates streaming run the command buffered instead: the output arrives when
// it finishes and a cancelled command's output is lost.
//
// env may carry secrets: it travels only on the channel and is never logged or
// stored. user, when set, is the guest account the command runs as.
func (c Client) ExecStream(ctx context.Context, command []string, env map[string]string, dir, user string, stdout, stderr io.Writer) (int, error) {
	code, err := c.execStream(ctx, Request{Op: OpExecStream, Command: command, Env: env, Dir: dir, User: user}, stdout, stderr)
	if !errors.Is(err, errStreamUnsupported) {
		return code, err
	}
	resp, err := c.Exec(ctx, command, env, dir, user)
	if err != nil {
		return 0, err
	}
	if err := writeAll(stdout, resp.Stdout); err != nil {
		return resp.ExitCode, err
	}
	return resp.ExitCode, writeAll(stderr, resp.Stderr)
}

var errStreamUnsupported = errors.New("guest agent does not support streaming exec")

func writeAll(w io.Writer, p []byte) error {
	if w == nil || len(p) == 0 {
		return nil
	}
	_, err := w.Write(p)
	return err
}

func (c Client) execStream(ctx context.Context, req Request, stdout, stderr io.Writer) (int, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return 0, fmt.Errorf("connect to guest agent: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var idb [8]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return 0, err
	}
	req.ID = binary.BigEndian.Uint64(idb[:])
	data, err := json.Marshal(req)
	if err != nil {
		return 0, err
	}
	// The leading newline ends any partial line left in the guest's buffer.
	if _, err := conn.Write(append(append([]byte{'\n'}, data...), '\n')); err != nil {
		return 0, ctxOr(ctx, err)
	}

	var wmu sync.Mutex
	cancelGuest := func() {
		cancel, err := json.Marshal(Request{ID: req.ID, Op: OpCancel})
		if err != nil {
			return
		}
		wmu.Lock()
		defer wmu.Unlock()
		_, _ = conn.Write(append(append([]byte{'\n'}, cancel...), '\n'))
	}
	// When ctx ends, ask the guest to stop the command and keep reading for its
	// last output. Closing the connection after a grace period is what bounds
	// a guest that never answers.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			t := time.AfterFunc(cancelGrace, func() { _ = conn.Close() })
			defer t.Stop()
			cancelGuest()
			<-done
		case <-done:
		}
	}()

	br := bufio.NewReader(conn)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return 0, ctxOr(ctx, err)
		}
		var resp Response
		if json.Unmarshal(line, &resp) != nil || resp.ID != req.ID {
			continue // noise or the answer to an abandoned request
		}
		switch {
		case resp.Done:
			if resp.Error != "" {
				return resp.ExitCode, fmt.Errorf("guest exec: %s", resp.Error)
			}
			return resp.ExitCode, ctx.Err()
		case resp.Stream != "":
			w := stdout
			if resp.Stream == StreamStderr {
				w = stderr
			}
			if err := writeAll(w, resp.Data); err != nil {
				cancelGuest()
				return 0, err
			}
		case isUnknownOp(resp.Error):
			return 0, errStreamUnsupported
		case resp.Error != "":
			return 0, fmt.Errorf("guest exec: %s", resp.Error)
		}
	}
}

func (c Client) do(ctx context.Context, req Request) (Response, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return Response{}, fmt.Errorf("connect to guest agent: %w", err)
	}
	defer func() { _ = conn.Close() }()
	// Closing the connection is how a cancelled context unblocks the read.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	var idb [8]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return Response{}, err
	}
	req.ID = binary.BigEndian.Uint64(idb[:])
	data, err := json.Marshal(req)
	if err != nil {
		return Response{}, err
	}
	// The leading newline ends any partial line left in the guest's buffer.
	if _, err := conn.Write(append(append([]byte{'\n'}, data...), '\n')); err != nil {
		return Response{}, ctxOr(ctx, err)
	}

	br := bufio.NewReader(conn)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return Response{}, ctxOr(ctx, err)
		}
		var resp Response
		if json.Unmarshal(line, &resp) == nil && resp.ID == req.ID {
			return resp, nil
		}
		// Anything else is noise or the answer to an abandoned request.
	}
}

func (c Client) dial(ctx context.Context) (io.ReadWriteCloser, error) {
	if c.Dial != nil {
		return c.Dial(ctx)
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", c.Socket)
}

func ctxOr(ctx context.Context, err error) error {
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	if errors.Is(err, net.ErrClosed) {
		return errors.New("guest agent connection closed")
	}
	return fmt.Errorf("guest agent: %w", err)
}
