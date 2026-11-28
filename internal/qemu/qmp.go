// Package qemu holds the platform-neutral pieces of the QEMU driver: the QMP
// client, command line construction and screenshot conversion.
package qemu

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"time"
)

// QMP is a connected QEMU Machine Protocol session.
type QMP struct {
	conn net.Conn
	r    *bufio.Reader
}

const qmpTimeout = 15 * time.Second

// DialQMP connects to the QMP unix socket at path and negotiates capabilities.
func DialQMP(ctx context.Context, path string) (*QMP, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("connect to qmp: %w", err)
	}
	q := &QMP{conn: conn, r: bufio.NewReader(conn)}
	_ = conn.SetDeadline(time.Now().Add(qmpTimeout))
	if _, err := q.r.ReadBytes('\n'); err != nil { // greeting
		_ = conn.Close()
		return nil, fmt.Errorf("read qmp greeting: %w", err)
	}
	if _, err := q.Execute("qmp_capabilities", nil); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return q, nil
}

// Close ends the session.
func (q *QMP) Close() error { return q.conn.Close() }

// Execute runs one command and returns its "return" payload. Asynchronous
// events that arrive in between are skipped.
func (q *QMP) Execute(command string, args any) (json.RawMessage, error) {
	_ = q.conn.SetDeadline(time.Now().Add(qmpTimeout))
	msg := map[string]any{"execute": command}
	if args != nil {
		msg["arguments"] = args
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	if _, err := q.conn.Write(append(data, '\n')); err != nil {
		return nil, fmt.Errorf("qmp %s: %w", command, err)
	}
	for {
		line, err := q.r.ReadBytes('\n')
		if err != nil {
			return nil, fmt.Errorf("qmp %s: %w", command, err)
		}
		var resp struct {
			Return json.RawMessage `json:"return"`
			Error  *struct {
				Class string `json:"class"`
				Desc  string `json:"desc"`
			} `json:"error"`
			Event string `json:"event"`
		}
		if err := json.Unmarshal(line, &resp); err != nil || resp.Event != "" {
			continue
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("qmp %s: %s: %s", command, resp.Error.Class, resp.Error.Desc)
		}
		if resp.Return != nil {
			return resp.Return, nil
		}
	}
}
