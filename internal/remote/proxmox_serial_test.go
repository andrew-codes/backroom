package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// naiveDial opens the serial relay the way the relay used to: login, then
// write straight after OK and read the first answer as guest output.
func naiveDial(t *testing.T, f *fakePVE, c *Proxmox, name string) (*websocket.Conn, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	r, err := c.find(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	data, err := c.raw(ctx, "POST", c.vmPath(r.VMID, "/termproxy"), url.Values{"serial": {"serial0"}})
	if err != nil {
		t.Fatal(err)
	}
	var tp struct {
		Port   json.Number
		Ticket string
		User   string
	}
	if err := json.Unmarshal(data, &tp); err != nil {
		t.Fatal(err)
	}
	ws, _, err := websocket.Dial(ctx, c.wsBase+c.vmPath(r.VMID, "/vncwebsocket")+"?"+url.Values{"port": {tp.Port.String()}, "vncticket": {tp.Ticket}}.Encode(),
		&websocket.DialOptions{HTTPClient: c.hc, HTTPHeader: map[string][]string{"Authorization": {c.auth}}, Subprotocols: []string{"binary"}})
	if err != nil {
		t.Fatal(err)
	}
	return ws, func() { _ = ws.CloseNow(); cancel(); _ = f }
}

// A relay that writes right after OK and takes the first bytes back for the
// guest's answer must fail against the fake, as it failed on a real node: the
// pty still echoes and the banner comes first. This is why the fake can no
// longer pass a wrong relay.
func TestFakeTermproxyRejectsTheNaiveRelay(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	mustCreate(t, c, "naive")
	ws, done := naiveDial(t, f, c, "naive")
	defer done()
	ctx := context.Background()
	_ = ws.Write(ctx, websocket.MessageBinary, []byte(testTokID+":PVEVNC:ticket+/=\n"))
	_, ok, err := ws.Read(ctx)
	if err != nil || string(ok) != "OK" {
		t.Fatalf("login answer %q, %v", ok, err)
	}
	want := "backroom-echo-0\n"
	_ = ws.Write(ctx, websocket.MessageBinary, frameInput([]byte(want)))
	var got []byte
	rctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	for len(got) < len(want) {
		_, m, err := ws.Read(rctx)
		if err != nil {
			break
		}
		got = append(got, m...)
	}
	if bytes.HasPrefix(got, []byte(want)) {
		t.Fatalf("the naive relay got its echo (%q): the fake no longer models the pty", got)
	}
}

// The login line must be the first thing on the socket: a keepalive ahead of
// it makes termproxy read "2root@pam!bk" as the user and drop the connection.
func TestFakeTermproxyRejectsAPingBeforeTheLogin(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	mustCreate(t, c, "early")
	ws, done := naiveDial(t, f, c, "early")
	defer done()
	ctx := context.Background()
	_ = ws.Write(ctx, websocket.MessageBinary, []byte("2"))
	_ = ws.Write(ctx, websocket.MessageBinary, []byte(testTokID+":PVEVNC:ticket+/=\n"))
	rctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, m, err := ws.Read(rctx); err == nil {
		t.Fatalf("answered %q to a login that a ping preceded", m)
	}
}

func TestProxmoxDialAgentEchoesOnFreshConnections(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	mustCreate(t, c, "echo")
	// A keepalive far faster than any real one must still never beat the login.
	c.keepalive = time.Millisecond
	for round := range 3 {
		conn, err := c.DialAgent(context.Background(), "echo")
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		want := "backroom-echo-" + string(rune('0'+round)) + "\n"
		if _, err := conn.Write([]byte(want)); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(want))
		if _, err := io.ReadFull(conn, got); err != nil || string(got) != want {
			t.Fatalf("round %d: echo %q, %v", round, got, err)
		}
		_ = conn.Close()
	}
}

func TestProxmoxDialAgentBannerVariants(t *testing.T) {
	cases := []struct {
		name  string
		parts []string
		first string // what the first Read returns
	}{
		{"split banner", []string{"starting serial ", "terminal on interface serial0", " (press Ctrl+O to exit)", "\r\n", "kern"}, "kern"},
		{"banner and guest output in one message", []string{"starting serial terminal on interface serial0\r\nlogin: "}, "login: "},
		{"no banner", []string{"login: "}, "login: "},
		{"banner prefix only", []string{"star", "x guest"}, "star"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakePVE(t)
			c := newTestHost(t, f, nil)
			mustCreate(t, c, "ban")
			f.mu.Lock()
			f.bannerParts = tc.parts
			f.mu.Unlock()
			conn, err := c.DialAgent(context.Background(), "ban")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			buf := make([]byte, len(tc.first))
			if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != tc.first {
				t.Fatalf("first output %q, %v; want %q", buf, err, tc.first)
			}
		})
	}
}

func TestProxmoxDialAgentSilentConsole(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	c.consoleWait = 150 * time.Millisecond
	mustCreate(t, c, "mute")
	f.mu.Lock()
	f.silent = true
	f.mu.Unlock()
	_, err := c.DialAgent(context.Background(), "mute")
	if err == nil || !strings.Contains(err.Error(), "printed nothing") {
		t.Fatalf("silent console: %v", err)
	}
}

func TestProxmoxDialAgentDebugOutput(t *testing.T) {
	f := newFakePVE(t)
	var out bytes.Buffer
	c := newTestHost(t, f, nil)
	withDebug(&out)(c)
	mustCreate(t, c, "dbg")
	conn, err := c.DialAgent(context.Background(), "dbg")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte("ping-pong\n")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 10)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		`user="` + testTokID + `"`, "port=5900", "HTTP 101", `subprotocol "binary"`, "sending login line",
		`relay answered the login with 2 bytes "OK"`, "dropped the console banner", `sending 15 bytes "0:10:ping-pong\n"`, `received 10 bytes "ping-pong\n"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("debug output lacks %q:\n%s", want, got)
		}
	}
	for _, secret := range []string{testSecret, "PVEVNC", "ticket+/="} {
		if strings.Contains(got, secret) {
			t.Errorf("debug output leaks %q:\n%s", secret, got)
		}
	}
	// Only the first frames of a session are printed.
	for range 10 {
		_, _ = conn.Write([]byte("x"))
	}
	if n := strings.Count(out.String(), "sending "); n > debugFrames+1 {
		t.Errorf("%d frames printed", n)
	}
}

func TestDebugFromEnv(t *testing.T) {
	for v, want := range map[string]bool{"": false, "0": false, "false": false, "OFF": false, "1": true, "true": true, "yes": true} {
		t.Setenv(DebugEnv, v)
		if got := debugFromEnv().on(); got != want {
			t.Errorf("%s=%q: on = %v, want %v", DebugEnv, v, got, want)
		}
	}
	var nilLog *debugLog
	nilLog.printf("never %d", 1) // must not panic
}

func TestPreview(t *testing.T) {
	if got := preview([]byte("ab\n")); got != `3 bytes "ab\n"` {
		t.Errorf("preview = %s", got)
	}
	if got := preview(bytes.Repeat([]byte("x"), 100)); !strings.HasSuffix(got, `"...`) || !strings.HasPrefix(got, "100 bytes") {
		t.Errorf("long preview = %s", got)
	}
}

func TestProxmoxTaskLog(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	if got := c.taskLog(context.Background(), "x"); got != "" {
		t.Errorf("non-UPID: %q", got)
	}
	f.mu.Lock()
	f.termLog = []string{"a", "", "b", "c", "d", "e", "f", "g", "h"}
	f.mu.Unlock()
	if got := c.taskLog(context.Background(), "UPID:pve1:1:1:1:vncproxy:100:u:"); got != "c; d; e; f; g; h" {
		t.Errorf("log = %q", got)
	}
}
