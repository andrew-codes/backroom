package rfb

import (
	"bytes"
	"context"
	"image/png"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/rfb/rfbtest"
)

func fast(c *Client) *Client {
	c.Hold, c.TypePause = time.Millisecond, 0
	return c
}

func open(t *testing.T, s *rfbtest.Server, password string) *Client {
	t.Helper()
	c, err := Open(context.Background(), s.Pipe(), password)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return fast(c)
}

func TestScreenshotPixels(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    *rfbtest.Server
	}{
		{"one rectangle", &rfbtest.Server{Width: 8, Height: 6}},
		{"one rectangle per row", &rfbtest.Server{Width: 8, Height: 6, Split: true}},
		{"server chatter", &rfbtest.Server{Width: 8, Height: 6, Chatter: true}},
		{"rfb 3.7", &rfbtest.Server{Width: 8, Height: 6, Minor: 7}},
		{"rfb 3.3", &rfbtest.Server{Width: 8, Height: 6, Minor: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := open(t, tc.s, "")
			b, err := c.Screenshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			img, err := png.Decode(bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			if got := img.Bounds().Size(); got.X != 8 || got.Y != 6 {
				t.Fatalf("size %v", got)
			}
			for y := 0; y < 6; y++ {
				for x := 0; x < 8; x++ {
					r, g, bl, a := img.At(x, y).RGBA()
					if byte(r>>8) != byte(x*7) || byte(g>>8) != byte(y*11) || byte(bl>>8) != byte(x+y) || a != 0xffff {
						t.Fatalf("pixel %d,%d = %d %d %d %d", x, y, r>>8, g>>8, bl>>8, a>>8)
					}
				}
			}
			if w, h := c.Size(); w != 8 || h != 6 {
				t.Errorf("size %dx%d", w, h)
			}
			if c.Name() != "fake" {
				t.Errorf("name %q", c.Name())
			}
		})
	}
}

func TestClientAsksForOurFormat(t *testing.T) {
	s := &rfbtest.Server{Width: 4, Height: 4}
	c := open(t, s, "")
	if _, err := c.Screenshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []byte{32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0}
	if got := s.PixelFormat(); !bytes.Equal(got, want) {
		t.Errorf("pixel format %v, want %v", got, want)
	}
	if got := s.Encodings(); len(got) != 2 || got[0] != 0 || got[1] != -223 {
		t.Errorf("encodings %v", got)
	}
}

func TestScreenshotFollowsResize(t *testing.T) {
	s := &rfbtest.Server{Width: 4, Height: 4, ResizeTo: [2]int{10, 5}}
	c := open(t, s, "")
	b, err := c.Screenshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if got := img.Bounds().Size(); got.X != 10 || got.Y != 5 {
		t.Fatalf("size %v", got)
	}
}

func TestPasswordAuth(t *testing.T) {
	for _, minor := range []int{3, 7, 8} {
		s := &rfbtest.Server{Width: 4, Height: 4, Password: "s3cretpw-extra", Minor: minor}
		c := open(t, s, "s3cretpw-extra")
		if _, err := c.Screenshot(context.Background()); err != nil {
			t.Fatalf("3.%d: %v", minor, err)
		}
	}
}

func TestPasswordOnlyFirstEightBytesCount(t *testing.T) {
	s := &rfbtest.Server{Width: 4, Height: 4, Password: "12345678"}
	open(t, s, "12345678-and-more")
}

func TestOpenFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    *rfbtest.Server
		pw   string
		want string
	}{
		{"wrong password 3.8", &rfbtest.Server{Width: 4, Height: 4, Password: "right"}, "wrong", "rejected the password: Authentication failure"},
		{"wrong password 3.7", &rfbtest.Server{Width: 4, Height: 4, Password: "right", Minor: 7}, "wrong", "rejected the password"},
		{"refused 3.8", &rfbtest.Server{Refuse: "too many viewers"}, "", "refused the connection: too many viewers"},
		{"refused 3.3", &rfbtest.Server{Refuse: "go away", Minor: 3}, "", "refused the connection: go away"},
		{"zero size", &rfbtest.Server{}, "", "not usable"},
		{"huge size", &rfbtest.Server{Width: 65535, Height: 65535}, "", "not usable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Open(context.Background(), tc.s.Pipe(), tc.pw)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// scripted serves fixed bytes, then hangs up.
func scripted(server string) io.ReadWriteCloser {
	cli, srv := net.Pipe()
	go func() {
		defer func() { _ = srv.Close() }()
		_, _ = io.WriteString(srv, server)
		// Take what the client answers, then hang up so a short script reads as EOF.
		_ = srv.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		_, _ = io.Copy(io.Discard, srv)
	}()
	return cli
}

func TestOpenRejectsOtherProtocols(t *testing.T) {
	for _, tc := range []struct{ name, said, want string }{
		{"http", "HTTP/1.1 400 Bad Request\r\n", "not an RFB server"},
		{"garbled version", "RFB 003.0x8\n", "unreadable RFB version"},
		{"unknown security", "RFB 003.008\n\x01\x13", "security types"},
		{"unknown 3.3 security", "RFB 003.003\n\x00\x00\x00\x12", "security type 18"},
		{"truncated", "RFB 003", "read the RFB version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Open(context.Background(), scripted(tc.said), "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestServerMisbehaviour(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fault rfbtest.Fault
		want  string
	}{
		{"unrequested encoding", rfbtest.FaultEncoding, "encoding 7"},
		{"rectangle outside the display", rfbtest.FaultRect, "outside"},
		{"unknown message", rfbtest.FaultMessage, "message type 99"},
		{"hang up", rfbtest.FaultHangUp, "read the guest display"},
		{"huge clipboard", rfbtest.FaultHugeCutText, "clipboard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := open(t, &rfbtest.Server{Width: 4, Height: 4, Fault: tc.fault}, "")
			_, err := c.Screenshot(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestContextCancelStopsABlockedRead(t *testing.T) {
	c := open(t, &rfbtest.Server{Width: 4, Height: 4, Fault: rfbtest.FaultSilent}, "")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Screenshot(ctx)
	if err == nil || !strings.Contains(err.Error(), context.DeadlineExceeded.Error()) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Error("the read was not interrupted")
	}
	// Input after the session was cut reports an error rather than hanging.
	if err := c.Key(context.Background(), "a"); err == nil {
		t.Error("key after cancel succeeded")
	}
}

func TestOpenHonoursContext(t *testing.T) {
	cli, srv := net.Pipe()
	defer func() { _ = srv.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := Open(ctx, cli, "")
	if err == nil || !strings.Contains(err.Error(), context.DeadlineExceeded.Error()) {
		t.Fatalf("got %v", err)
	}
}

func TestKeyAndModifiers(t *testing.T) {
	s := &rfbtest.Server{Width: 4, Height: 4}
	c := open(t, s, "")
	if err := c.Key(context.Background(), "ctrl+alt+delete"); err != nil {
		t.Fatal(err)
	}
	want := []rfbtest.KeyEvent{
		ke(true, 0xffe3), ke(true, 0xffe9), ke(true, 0xffff),
		ke(false, 0xffff), ke(false, 0xffe9), ke(false, 0xffe3),
	}
	got := s.Keys()
	if len(got) != len(want) {
		t.Fatalf("keys %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d: %v, want %v", i, got[i], want[i])
		}
	}
	if s.Requests() != 1 {
		t.Errorf("requests %d: the input must be flushed once", s.Requests())
	}
}

func TestKeyErrors(t *testing.T) {
	c := open(t, &rfbtest.Server{Width: 4, Height: 4}, "")
	if err := c.Key(context.Background(), "ctrl+nope"); err == nil {
		t.Error("bad spec accepted")
	}
	if err := c.Key(context.Background(), ""); err == nil {
		t.Error("empty spec accepted")
	}
}

func TestType(t *testing.T) {
	s := &rfbtest.Server{Width: 4, Height: 4}
	c := open(t, s, "")
	if err := c.Type(context.Background(), "aB!\n"); err != nil {
		t.Fatal(err)
	}
	var seq []uint32
	for _, k := range s.Keys() {
		if k.Down {
			seq = append(seq, k.Keysym)
		}
	}
	// a, shift+b, shift+1, enter
	want := []uint32{'a', 0xffe1, 'b', 0xffe1, '1', 0xff0d}
	if len(seq) != len(want) {
		t.Fatalf("down %x", seq)
	}
	for i := range want {
		if seq[i] != want[i] {
			t.Errorf("down %d: %x, want %x", i, seq[i], want[i])
		}
	}
	if err := c.Type(context.Background(), "é"); err == nil {
		t.Error("a character off the US keyboard was accepted")
	}
}

func TestMoveAndClick(t *testing.T) {
	s := &rfbtest.Server{Width: 100, Height: 80}
	c := open(t, s, "")
	ctx := context.Background()
	if err := c.Move(ctx, 40, 30); err != nil {
		t.Fatal(err)
	}
	if err := c.Click(ctx, 10, 20, "right"); err != nil {
		t.Fatal(err)
	}
	if err := c.Click(ctx, 11, 21, ""); err != nil {
		t.Fatal(err)
	}
	if err := c.Click(ctx, 12, 22, "middle"); err != nil {
		t.Fatal(err)
	}
	want := []rfbtest.PointerEvent{
		pe(0, 40, 30),
		pe(0, 10, 20), pe(ButtonRight, 10, 20), pe(0, 10, 20),
		pe(0, 11, 21), pe(ButtonLeft, 11, 21), pe(0, 11, 21),
		pe(0, 12, 22), pe(ButtonMiddle, 12, 22), pe(0, 12, 22),
	}
	got := s.Pointers()
	if len(got) != len(want) {
		t.Fatalf("pointer events %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d: %v, want %v", i, got[i], want[i])
		}
	}
}

func TestPointerErrors(t *testing.T) {
	s := &rfbtest.Server{Width: 100, Height: 80}
	c := open(t, s, "")
	ctx := context.Background()
	for _, p := range [][2]int{{-1, 0}, {0, -1}, {100, 0}, {0, 80}} {
		if err := c.Move(ctx, p[0], p[1]); err == nil || !strings.Contains(err.Error(), "outside the 100x80") {
			t.Errorf("move %v: %v", p, err)
		}
		if err := c.Click(ctx, p[0], p[1], ""); err == nil {
			t.Errorf("click %v accepted", p)
		}
	}
	if err := c.Click(ctx, 1, 1, "side"); err == nil {
		t.Error("unknown button accepted")
	}
	if n := len(s.Pointers()); n != 0 {
		t.Errorf("%d events leaked from rejected calls", n)
	}
}

func TestSyncAndClose(t *testing.T) {
	s := &rfbtest.Server{Width: 4, Height: 4}
	c := open(t, s, "")
	if err := c.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if err := c.Sync(context.Background()); err == nil {
		t.Error("sync on a closed client succeeded")
	}
}

func TestKeysym(t *testing.T) {
	for key, want := range map[string]uint32{
		"a": 'a', "1": '1', "-": '-', "`": '`', "enter": 0xff0d, "space": 0x20,
		"f1": 0xffbe, "f12": 0xffc9, "pagedown": 0xff56, "left": 0xff51,
	} {
		got, err := Keysym(key)
		if err != nil || got != want {
			t.Errorf("%q: %x, %v; want %x", key, got, err, want)
		}
	}
	for _, key := range []string{"", "f13", "f0", "é", "nope", "\x7f"} {
		if _, err := Keysym(key); err == nil {
			t.Errorf("%q has a keysym", key)
		}
	}
}

// Every key and character internal/input can produce must have a keysym, or a
// valid spec would fail on this backend only.
func TestEveryInputKeyHasAKeysym(t *testing.T) {
	for _, k := range []string{"enter", "tab", "space", "backspace", "delete", "escape", "insert", "home", "end", "pageup", "pagedown", "up", "down", "left", "right"} {
		if _, err := Keysym(k); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	c := open(t, &rfbtest.Server{Width: 4, Height: 4}, "")
	all := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 \t\n-=[]\\;',./`!@#$%^&*()_+{}|:\"<>?~"
	if err := c.Type(context.Background(), all); err != nil {
		t.Fatal(err)
	}
	if err := c.Key(context.Background(), "ctrl+shift+super+f5"); err != nil {
		t.Fatal(err)
	}
}

func TestVNCResponseKnownVector(t *testing.T) {
	// Expected bytes come from OpenSSL, not this package: DES-ECB, no padding,
	// with each password byte bit-reversed (key 0e86ceceeef64e26), over the
	// challenge "0123456789abcdef". A missing bit reversal or a wrong
	// challenge-half split changes these bytes.
	want := []byte{
		0x56, 0x45, 0xab, 0xeb, 0x5f, 0x1e, 0x64, 0x75,
		0xe8, 0xfe, 0xb1, 0x1b, 0xeb, 0x66, 0xea, 0x19,
	}
	got, err := vncResponse([]byte("0123456789abcdef"), "password")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("response = %x, want %x", got, want)
	}
}

func ke(down bool, sym uint32) rfbtest.KeyEvent { return rfbtest.KeyEvent{Down: down, Keysym: sym} }

func pe(mask byte, x, y int) rfbtest.PointerEvent {
	return rfbtest.PointerEvent{Mask: mask, X: x, Y: y}
}
