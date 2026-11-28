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
	"time"
)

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
