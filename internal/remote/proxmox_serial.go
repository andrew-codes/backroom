package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// The serial relay is Proxmox's termproxy, read from pve-manager and
// pve-xtermjs (`termproxy/src/main.rs`) and pve-http-server (`websocket_proxy`):
//
//  1. POST .../qemu/{vmid}/termproxy?serial=serial0 starts `termproxy <port>
//     --path /vms/{vmid} --perm VM.Console -- qm terminal {vmid} -escape 0
//     -iface serial0` and answers {user, ticket, port, upid}. user is the
//     authenticated id, a token's full id `user@realm!name` included.
//  2. GET .../qemu/{vmid}/vncwebsocket?port=&vncticket= upgrades to a websocket
//     (101). pveproxy strips the websocket framing and copies each message's
//     payload to termproxy's TCP port unchanged, and wraps what termproxy writes
//     in binary frames. It answers 101 before termproxy has accepted anything,
//     so a 101 in the access log proves nothing about the relay.
//  3. The first payload is the line "<user>:<ticket>\n", user being the answer's
//     user. termproxy checks it (ticket equals the one it was started with,
//     and the API accepts it for VM.Console on the path) and answers "OK".
//     Anything else ends termproxy, which closes the socket. Nothing may
//     precede the line, so the keepalive must not start before it.
//  4. After OK termproxy starts `qm terminal` on a pty. qm prints
//     "starting serial terminal on interface serial0\n" (the pty makes it end in
//     \r\n) on that pty, then runs `socat UNIX-CONNECT:/var/run/qemu-server/
//     {vmid}.serial0 STDIO,raw,echo=0`, which puts the pty in raw mode. Until
//     socat has done that the pty is a cooked terminal with echo on, so a byte
//     written then is echoed back by the line discipline instead of reaching
//     the guest. The banner is therefore not guest output, and the connection
//     is only usable a moment after it.
//  5. Client to termproxy messages are "0:<len>:<data>" (data), "1:<cols>:
//     <rows>:" (resize) and "2" (ping); a byte of any other type is skipped.
//     termproxy to client is the raw pty output.
//
// termproxy's serial socket (QEMU's chardev) takes one client at a time, so a
// connection that is still open holds the next one back.

// consoleBanner is the start of the line `qm terminal` prints before it
// connects to the serial socket.
const consoleBanner = "starting serial terminal on interface "

// consoleBannerMax is the most the relay buffers while it looks for the end of
// the banner line; more than that is guest output, not a banner.
const consoleBannerMax = 512

// DialAgent implements Host. It asks termproxy for a relay of serial0, then
// opens the websocket the relay serves.
func (c *Proxmox) DialAgent(ctx context.Context, name string) (io.ReadWriteCloser, error) {
	r, err := c.find(ctx, name)
	if err != nil {
		return nil, err
	}
	data, err := c.raw(ctx, http.MethodPost, c.vmPath(r.VMID, "/termproxy"), url.Values{"serial": {"serial0"}})
	if err != nil {
		return nil, fmt.Errorf("termproxy for %q: %w", name, vmErr(err, name))
	}
	var tp struct {
		Port   json.Number `json:"port"`
		Ticket string      `json:"ticket"`
		User   string      `json:"user"`
		UPID   string      `json:"upid"`
	}
	if err := json.Unmarshal(data, &tp); err != nil || tp.Ticket == "" || tp.Port == "" || tp.User == "" {
		return nil, fmt.Errorf("termproxy for %q: unexpected answer", name)
	}
	c.termMu.Lock()
	c.lastTerm = tp.UPID
	c.termMu.Unlock()
	c.dbg.printf("termproxy of %q (vmid %d): user=%q port=%s ticket=<hidden, %d bytes> upid=%s", name, r.VMID, tp.User, tp.Port, len(tp.Ticket), tp.UPID)
	wsURL := c.wsBase + c.vmPath(r.VMID, "/vncwebsocket") + "?" + url.Values{"port": {tp.Port.String()}, "vncticket": {tp.Ticket}}.Encode()
	ws, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient:   c.hc,
		HTTPHeader:   http.Header{"Authorization": {c.auth}},
		Subprotocols: []string{"binary"},
	})
	if err != nil {
		c.dbg.printf("websocket upgrade of %s failed: %v", c.vmPath(r.VMID, "/vncwebsocket"), err)
		return nil, fmt.Errorf("open serial console of %q: %w", name, c.tlsHint(err))
	}
	c.dbg.printf("websocket upgrade of %s?port=%s&vncticket=<hidden>: HTTP %d, subprotocol %q", c.vmPath(r.VMID, "/vncwebsocket"), tp.Port, resp.StatusCode, ws.Subprotocol())
	ws.SetReadLimit(1 << 20)
	conn := newTermConn(ws, c.dbg)
	hctx, cancel := context.WithTimeout(ctx, c.consoleWait)
	defer cancel()
	if err := conn.open(hctx, tp.User, tp.Ticket, c.settle); err != nil {
		_ = conn.Close()
		err = fmt.Errorf("open serial console of %q: %w", name, err)
		c.waitTaskEnd(ctx, tp.UPID, 10*time.Second)
		if why := c.taskLog(ctx, tp.UPID); why != "" {
			err = fmt.Errorf("%w (termproxy task log: %s)", err, why)
			if strings.Contains(why, "authentication request failed") {
				err = fmt.Errorf("%w\n%s", err, tokenConsoleReason)
			}
		}
		return nil, err
	}
	conn.startKeepalive(c.keepalive)
	return conn, nil
}

// waitTaskEnd waits up to max for task upid to stop, so its log is complete.
// It is best effort.
func (c *Proxmox) waitTaskEnd(ctx context.Context, upid string, max time.Duration) {
	if !strings.HasPrefix(upid, "UPID:") {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), max)
	defer cancel()
	for {
		var st struct {
			Status string `json:"status"`
		}
		if err := c.get(ctx, c.nodePath("/tasks/"+esc(upid)+"/status"), nil, &st); err != nil || st.Status == "stopped" {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.poll):
		}
	}
}

// tokenConsoleReason is what to tell a user whose node's termproxy turns the
// API token away. pve-xtermjs's termproxy checks the login line it is sent
// with a POST to /access/ticket, whose username must be a user, never a token
// id ("authentication request failed" in the task log); only a termproxy built
// with the /access/vncticket endpoint (pve-xtermjs, November 2025) accepts a
// token. There is no other documented way to reach a guest's serial port
// through the API, and backroom never takes a password.
const tokenConsoleReason = "this Proxmox VE node's termproxy rejected the API token: it checks the console login through /access/ticket, which accepts a user but not a token id. " +
	"Only a node whose pve-xtermjs has the /access/vncticket endpoint (pve-xtermjs of November 2025 or later) lets an API token open a guest's serial console, and the serial console is the only way backroom reaches the guest agent. " +
	"Update the node's pve-xtermjs and pve-manager packages; there is no setting in backroom that works around it, and backroom never takes a password or ticket login"

// errTokenConsole is returned before a guest is made on a node whose termproxy
// cannot serve an API token.
var errTokenConsole = errors.New(tokenConsoleReason)

// checkTokenConsole asks whether the node knows the /access/vncticket endpoint
// that termproxy needs to accept an API token. It sends an empty form, which a
// node that has the endpoint refuses with a parameter error and one that lacks
// it answers "not implemented". Any other outcome (no network, no privilege)
// proves nothing, so it is not an error.
func (c *Proxmox) checkTokenConsole(ctx context.Context) error {
	_, err := c.raw(ctx, http.MethodPost, "/access/vncticket", url.Values{"probe": {"1"}})
	var ae *apiError
	if errors.As(err, &ae) && (ae.Status == http.StatusNotImplemented || strings.Contains(ae.Msg, "not implemented")) {
		return fmt.Errorf("node %q: %w", c.node, errTokenConsole)
	}
	return nil
}

// taskLog is the last lines of the node's log of task upid, which for a
// failed termproxy holds the reason ("failed reading ticket", "authentication
// request failed"). It is best effort and short.
func (c *Proxmox) taskLog(ctx context.Context, upid string) string {
	return c.taskLogTail(ctx, upid, 6)
}

// taskLogTail is the last n non-empty lines of the log of task upid.
func (c *Proxmox) taskLogTail(ctx context.Context, upid string, n int) string {
	if !strings.HasPrefix(upid, "UPID:") {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var lines []struct {
		Text string `json:"t"`
	}
	if err := c.get(ctx, c.nodePath("/tasks/"+esc(upid)+"/log"), nil, &lines); err != nil {
		return ""
	}
	var keep []string
	for _, l := range lines {
		if t := strings.TrimSpace(l.Text); t != "" {
			keep = append(keep, t)
		}
	}
	if len(keep) > n {
		keep = keep[len(keep)-n:]
	}
	return strings.Join(keep, "; ")
}

// termChunk is the most payload bytes one termproxy input frame carries.
const termChunk = 4096

// frameInput wraps data as the termproxy input message "0:<len>:<data>".
func frameInput(data []byte) []byte {
	head := "0:" + strconv.Itoa(len(data)) + ":"
	return append([]byte(head), data...)
}

// termConn is the serial console of a guest as a byte stream. Writes are
// framed for termproxy; reads are the console's raw output.
type termConn struct {
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	dbg    *debugLog

	rmu  sync.Mutex
	rbuf []byte
	// seenIn and seenOut count the frames the diagnostics already printed.
	seenIn, seenOut atomic.Int32

	once sync.Once
}

func newTermConn(ws *websocket.Conn, dbg *debugLog) *termConn {
	ctx, cancel := context.WithCancel(context.Background())
	return &termConn{ws: ws, ctx: ctx, cancel: cancel, dbg: dbg}
}

// startKeepalive pings the relay every d. It starts after the login line,
// because termproxy reads that line first and a ping before it would be part of
// the user name.
func (t *termConn) startKeepalive(d time.Duration) {
	if d <= 0 {
		return
	}
	go t.ping(d)
}

func (t *termConn) ping(every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-tick.C:
			if t.ws.Write(t.ctx, websocket.MessageBinary, []byte("2")) != nil {
				return
			}
		}
	}
}

// open logs in and waits until the console is usable: termproxy's OK, then the
// banner of `qm terminal`, then settle for socat to take the pty out of
// cooked mode.
func (t *termConn) open(ctx context.Context, user, ticket string, settle time.Duration) error {
	if err := t.handshake(ctx, user, ticket); err != nil {
		return err
	}
	if err := t.skipBanner(ctx); err != nil {
		return err
	}
	if settle > 0 {
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for the console to settle: %w", ctx.Err())
		case <-time.After(settle):
		}
	}
	return nil
}

// handshake authenticates the relay with "<user>:<ticket>\n" and waits for OK.
func (t *termConn) handshake(ctx context.Context, user, ticket string) error {
	t.dbg.printf("sending login line <user>:<ticket>\\n with user=%q ticket=<hidden, %d bytes> (%d bytes in all)", user, len(ticket), len(user)+len(ticket)+2)
	if err := t.ws.Write(ctx, websocket.MessageBinary, []byte(user+":"+ticket+"\n")); err != nil {
		return err
	}
	msg, err := t.read(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("the console relay did not answer the login within the time allowed: %w", ctx.Err())
		}
		return fmt.Errorf("the console relay closed the connection after the login line, which is how termproxy rejects a ticket or fails to start `qm terminal` (is the VM running?): %w", err)
	}
	t.dbg.printf("relay answered the login with %s", preview(msg))
	if !bytes.HasPrefix(msg, []byte("OK")) {
		return errors.New("the console relay refused the ticket")
	}
	// Console output may ride in the same message as the OK.
	t.rbuf = append(t.rbuf, msg[2:]...)
	return nil
}

// skipBanner drops the line `qm terminal` prints before it connects to the
// serial socket. Output that does not start like that line is guest output and
// is kept; so is everything after the line.
func (t *termConn) skipBanner(ctx context.Context) error {
	for {
		n := min(len(t.rbuf), len(consoleBanner))
		if !bytes.Equal(t.rbuf[:n], []byte(consoleBanner)[:n]) || len(t.rbuf) > consoleBannerMax {
			t.dbg.printf("no console banner: the first output is %s", preview(t.rbuf))
			return nil
		}
		if i := bytes.IndexByte(t.rbuf, '\n'); i >= 0 && len(t.rbuf) >= len(consoleBanner) {
			t.dbg.printf("dropped the console banner %q", strings.TrimRight(string(t.rbuf[:i+1]), "\r\n"))
			t.rbuf = t.rbuf[i+1:]
			return nil
		}
		msg, err := t.read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("the console relay said OK but `qm terminal` printed nothing within the time allowed (is serial0 a socket and the VM running?): %w", ctx.Err())
			}
			return fmt.Errorf("the console relay closed the connection before the console came up: %w", err)
		}
		t.rbuf = append(t.rbuf, msg...)
	}
}

// read returns the next websocket message and logs the first few.
func (t *termConn) read(ctx context.Context) ([]byte, error) {
	_, msg, err := t.ws.Read(ctx)
	if err != nil {
		t.dbg.printf("read ended: %v", err)
		return nil, err
	}
	return msg, nil
}

// Read implements io.Reader.
func (t *termConn) Read(p []byte) (int, error) {
	t.rmu.Lock()
	defer t.rmu.Unlock()
	for len(t.rbuf) == 0 {
		msg, err := t.read(t.ctx)
		if err != nil {
			if t.ctx.Err() != nil || websocket.CloseStatus(err) != -1 {
				return 0, io.EOF
			}
			return 0, err
		}
		if t.dbg.on() && t.seenIn.Add(1) <= debugFrames {
			t.dbg.printf("received %s", preview(msg))
		}
		t.rbuf = msg
	}
	n := copy(p, t.rbuf)
	t.rbuf = t.rbuf[n:]
	return n, nil
}

// Write implements io.Writer, framing at most termChunk bytes per message.
func (t *termConn) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := min(len(p), termChunk)
		frame := frameInput(p[:n])
		if t.dbg.on() && t.seenOut.Add(1) <= debugFrames {
			t.dbg.printf("sending %s", preview(frame))
		}
		if err := t.ws.Write(t.ctx, websocket.MessageBinary, frame); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

// Close implements io.Closer.
func (t *termConn) Close() error {
	t.once.Do(func() {
		t.cancel()
		// The peer may already be gone; there is nothing to report then.
		_ = t.ws.Close(websocket.StatusNormalClosure, "")
	})
	return nil
}
