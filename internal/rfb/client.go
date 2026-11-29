// Package rfb is a small RFB (VNC) client: enough to read the guest display as
// one PNG and to send keyboard and pointer events. It speaks only Raw and
// DesktopSize encodings, the one 32-bit true-colour pixel format it asks for,
// and the None and VNC password security types, which is everything the VNC
// server built into QEMU (so Proxmox's vncproxy) offers without TLS.
//
// The client works over any byte stream, so a driver supplies the transport
// (a websocket for Proxmox) and tests supply a fake server. Nothing here
// touches the host's own keyboard, pointer or focus.
package rfb

import (
	"bufio"
	"bytes"
	"context"
	"crypto/des" //nolint:gosec // RFB's VNC authentication is defined as single DES; it is the protocol, not our choice
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Wire constants from RFC 6143 and the DesktopSize extension.
const (
	secNone    = 1
	secVNCAuth = 2

	msgSetPixelFormat   = 0
	msgSetEncodings     = 2
	msgUpdateRequest    = 3
	msgKeyEvent         = 4
	msgPointerEvent     = 5
	srvFramebufferUpd   = 0
	srvSetColourMap     = 1
	srvBell             = 2
	srvServerCutText    = 3
	encRaw              = 0
	encDesktopSize      = -223
	maxPixels           = 1 << 25 // 8K UHD fits; a hostile size does not exhaust memory
	maxReason           = 4096
	maxCutText          = 1 << 20
	defaultHold         = 40 * time.Millisecond
	defaultTypePause    = 30 * time.Millisecond
	versionLen          = 12
	securityChallengeSz = 16
)

// Pointer button masks.
const (
	ButtonLeft   = 1
	ButtonMiddle = 2
	ButtonRight  = 4
)

// Client is one RFB session. It is not safe for concurrent use.
type Client struct {
	rw io.ReadWriteCloser
	br *bufio.Reader

	width, height int
	name          string
	fb            *image.RGBA
	painted       int

	// Hold is how long a key or button stays down, long enough for a guest
	// that polls its keyboard (USB HID) to see it. TypePause separates typed
	// characters. Tests shorten both.
	Hold      time.Duration
	TypePause time.Duration

	closeOnce sync.Once
}

// Open performs the RFB handshake on rw and prepares the framebuffer. password
// may be empty when the server offers no authentication. The client owns rw
// from here on and closes it on Close or on failure.
func Open(ctx context.Context, rw io.ReadWriteCloser, password string) (*Client, error) {
	c := &Client{rw: rw, br: bufio.NewReader(rw), Hold: defaultHold, TypePause: defaultTypePause}
	stop := c.watch(ctx)
	err := c.handshake(password)
	if err == nil {
		err = c.setup()
	}
	if cerr := stop(); err != nil || cerr != nil {
		_ = c.Close()
		// A cancelled context explains the transport error it caused.
		if cerr != nil {
			err = cerr
		}
		return nil, err
	}
	return c, nil
}

// Close closes the transport. It is safe to call more than once.
func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() { err = c.rw.Close() })
	return err
}

// Size returns the framebuffer size the server last announced.
func (c *Client) Size() (w, h int) { return c.width, c.height }

// Name returns the desktop name the server reported.
func (c *Client) Name() string { return c.name }

// watch closes the transport when ctx ends, so a blocked read returns. The
// returned function stops the watch and reports the context error if it fired.
func (c *Client) watch(ctx context.Context) func() error {
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	return func() error {
		if !stop() {
			return ctx.Err()
		}
		return nil
	}
}

// guard runs op with ctx cancellation closing the transport, and maps a
// transport error caused by the cancellation back to the context's error.
func (c *Client) guard(ctx context.Context, op func() error) error {
	stop := c.watch(ctx)
	err := op()
	if cerr := stop(); cerr != nil {
		return cerr
	}
	return err
}

func (c *Client) handshake(password string) error {
	var ver [versionLen]byte
	if _, err := io.ReadFull(c.br, ver[:]); err != nil {
		return fmt.Errorf("read the RFB version: %w", err)
	}
	minor, err := parseVersion(ver[:])
	if err != nil {
		return err
	}
	// Answer with the newest version we implement that the server speaks.
	use := 8
	if minor < 8 {
		use = 7
		if minor < 7 {
			use = 3
		}
	}
	if _, err := fmt.Fprintf(c.rw, "RFB 003.%03d\n", use); err != nil {
		return err
	}
	sec, err := c.chooseSecurity(use)
	if err != nil {
		return err
	}
	switch sec {
	case secNone:
	case secVNCAuth:
		if err := c.vncAuth(password); err != nil {
			return err
		}
	}
	// 3.8 answers None too; older versions answer only real authentication.
	if use >= 8 || sec != secNone {
		if err := c.securityResult(use); err != nil {
			return err
		}
	}
	return nil
}

func parseVersion(b []byte) (int, error) {
	s := string(b)
	if !strings.HasPrefix(s, "RFB 003.") || b[11] != '\n' {
		return 0, fmt.Errorf("not an RFB server: it said %q", strings.TrimSpace(s))
	}
	minor, err := strconv.Atoi(s[8:11])
	if err != nil || minor < 0 {
		return 0, fmt.Errorf("unreadable RFB version %q", strings.TrimSpace(s))
	}
	return minor, nil
}

func (c *Client) chooseSecurity(version int) (byte, error) {
	if version < 7 {
		var t uint32
		if err := binary.Read(c.br, binary.BigEndian, &t); err != nil {
			return 0, err
		}
		if t == 0 {
			return 0, c.refusal("the RFB server refused the connection")
		}
		if t != secNone && t != secVNCAuth {
			return 0, fmt.Errorf("the RFB server wants security type %d, which is not supported", t)
		}
		return byte(t), nil
	}
	n, err := c.br.ReadByte()
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, c.refusal("the RFB server refused the connection")
	}
	types := make([]byte, n)
	if _, err := io.ReadFull(c.br, types); err != nil {
		return 0, err
	}
	pick := byte(0)
	for _, t := range types {
		if t == secNone {
			pick = secNone
			break
		}
		if t == secVNCAuth {
			pick = secVNCAuth
		}
	}
	if pick == 0 {
		return 0, fmt.Errorf("the RFB server offers security types %v; only none and VNC password are supported", types)
	}
	_, err = c.rw.Write([]byte{pick})
	return pick, err
}

// refusal reads a length-prefixed reason and returns it as an error.
func (c *Client) refusal(prefix string) error {
	var n uint32
	if err := binary.Read(c.br, binary.BigEndian, &n); err != nil {
		return errors.New(prefix)
	}
	if n > maxReason {
		n = maxReason
	}
	reason := make([]byte, n)
	if _, err := io.ReadFull(c.br, reason); err != nil {
		return errors.New(prefix)
	}
	return fmt.Errorf("%s: %s", prefix, reason)
}

func (c *Client) vncAuth(password string) error {
	var challenge [securityChallengeSz]byte
	if _, err := io.ReadFull(c.br, challenge[:]); err != nil {
		return err
	}
	resp, err := vncResponse(challenge[:], password)
	if err != nil {
		return err
	}
	_, err = c.rw.Write(resp)
	return err
}

// vncResponse encrypts the challenge with DES, keyed by the first eight bytes
// of the password with every byte's bits reversed, as RFB defines.
func vncResponse(challenge []byte, password string) ([]byte, error) {
	key := make([]byte, 8)
	copy(key, password)
	for i, b := range key {
		var r byte
		for bit := 0; bit < 8; bit++ {
			r |= (b >> bit & 1) << (7 - bit)
		}
		key[i] = r
	}
	block, err := des.NewCipher(key) //nolint:gosec // see the import
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(challenge))
	for i := 0; i < len(challenge); i += 8 {
		// codeql[go/weak-cryptographic-algorithm] RFB defines VNC authentication as DES; it is the wire protocol, not our choice of cipher.
		block.Encrypt(out[i:i+8], challenge[i:i+8])
	}
	return out, nil
}

func (c *Client) securityResult(version int) error {
	var res uint32
	if err := binary.Read(c.br, binary.BigEndian, &res); err != nil {
		return err
	}
	if res == 0 {
		return nil
	}
	if version >= 8 {
		return c.refusal("the RFB server rejected the password")
	}
	return errors.New("the RFB server rejected the password")
}

// setup sends ClientInit, reads ServerInit and asks for the pixel format and
// encodings the client decodes.
func (c *Client) setup() error {
	if _, err := c.rw.Write([]byte{1}); err != nil { // shared: do not kick other viewers
		return err
	}
	var head [24]byte
	if _, err := io.ReadFull(c.br, head[:]); err != nil {
		return fmt.Errorf("read the RFB server init: %w", err)
	}
	w := int(binary.BigEndian.Uint16(head[0:2]))
	h := int(binary.BigEndian.Uint16(head[2:4]))
	nameLen := binary.BigEndian.Uint32(head[20:24])
	if nameLen > maxReason {
		return fmt.Errorf("the RFB server sent a %d byte desktop name", nameLen)
	}
	name := make([]byte, nameLen)
	if _, err := io.ReadFull(c.br, name); err != nil {
		return err
	}
	c.name = string(name)
	if err := c.resize(w, h); err != nil {
		return err
	}
	var msg bytes.Buffer
	// SetPixelFormat: 32 bits, depth 24, little endian, true colour, 8 bits
	// per channel with red at bit 16, green at 8 and blue at 0.
	msg.Write([]byte{msgSetPixelFormat, 0, 0, 0, 32, 24, 0, 1})
	_ = binary.Write(&msg, binary.BigEndian, [3]uint16{255, 255, 255})
	msg.Write([]byte{16, 8, 0, 0, 0, 0})
	// SetEncodings: Raw, and the DesktopSize pseudo-encoding so a resize is told.
	msg.Write([]byte{msgSetEncodings, 0, 0, 2})
	_ = binary.Write(&msg, binary.BigEndian, [2]int32{encRaw, encDesktopSize})
	_, err := c.rw.Write(msg.Bytes())
	return err
}

func (c *Client) resize(w, h int) error {
	if w <= 0 || h <= 0 || w*h > maxPixels {
		return fmt.Errorf("the guest display is %dx%d, which is not usable", w, h)
	}
	c.width, c.height = w, h
	c.fb = image.NewRGBA(image.Rect(0, 0, w, h))
	c.painted = 0
	return nil
}

func (c *Client) requestUpdate(incremental bool, x, y, w, h int) error {
	var b [10]byte
	b[0] = msgUpdateRequest
	if incremental {
		b[1] = 1
	}
	binary.BigEndian.PutUint16(b[2:], uint16(x)) //nolint:gosec // within the 16-bit framebuffer
	binary.BigEndian.PutUint16(b[4:], uint16(y)) //nolint:gosec // within the 16-bit framebuffer
	binary.BigEndian.PutUint16(b[6:], uint16(w)) //nolint:gosec // within the 16-bit framebuffer
	binary.BigEndian.PutUint16(b[8:], uint16(h)) //nolint:gosec // within the 16-bit framebuffer
	_, err := c.rw.Write(b[:])
	return err
}

// readUpdate reads server messages until one FramebufferUpdate has been
// applied. It reports whether a DesktopSize rectangle changed the display.
func (c *Client) readUpdate() (resized bool, err error) {
	for {
		t, err := c.br.ReadByte()
		if err != nil {
			return false, err
		}
		switch t {
		case srvFramebufferUpd:
			return c.applyUpdate()
		case srvSetColourMap:
			var h [5]byte
			if _, err := io.ReadFull(c.br, h[:]); err != nil {
				return false, err
			}
			n := int64(binary.BigEndian.Uint16(h[3:5]))
			if _, err := io.CopyN(io.Discard, c.br, n*6); err != nil {
				return false, err
			}
		case srvBell:
		case srvServerCutText:
			var h [7]byte
			if _, err := io.ReadFull(c.br, h[:]); err != nil {
				return false, err
			}
			n := int64(binary.BigEndian.Uint32(h[3:7]))
			if n > maxCutText {
				return false, fmt.Errorf("the RFB server sent a %d byte clipboard", n)
			}
			if _, err := io.CopyN(io.Discard, c.br, n); err != nil {
				return false, err
			}
		default:
			return false, fmt.Errorf("the RFB server sent message type %d, which is not supported", t)
		}
	}
}

func (c *Client) applyUpdate() (bool, error) {
	var h [3]byte
	if _, err := io.ReadFull(c.br, h[:]); err != nil {
		return false, err
	}
	n := int(binary.BigEndian.Uint16(h[1:3]))
	resized := false
	for i := 0; i < n; i++ {
		var r [12]byte
		if _, err := io.ReadFull(c.br, r[:]); err != nil {
			return false, err
		}
		x, y := int(binary.BigEndian.Uint16(r[0:2])), int(binary.BigEndian.Uint16(r[2:4]))
		w, hh := int(binary.BigEndian.Uint16(r[4:6])), int(binary.BigEndian.Uint16(r[6:8]))
		enc := int32(binary.BigEndian.Uint32(r[8:12])) //nolint:gosec // an RFB encoding is a signed 32-bit number
		switch enc {
		case encDesktopSize:
			if err := c.resize(w, hh); err != nil {
				return false, err
			}
			resized = true
		case encRaw:
			if err := c.paintRaw(x, y, w, hh); err != nil {
				return false, err
			}
		default:
			return false, fmt.Errorf("the RFB server used encoding %d, which was not requested", enc)
		}
	}
	return resized, nil
}

// paintRaw reads a Raw rectangle (little-endian B, G, R, unused) into the
// framebuffer.
func (c *Client) paintRaw(x, y, w, h int) error {
	if x+w > c.width || y+h > c.height {
		return fmt.Errorf("the RFB server sent a %dx%d rectangle at %d,%d outside the %dx%d display", w, h, x, y, c.width, c.height)
	}
	row := make([]byte, w*4)
	for j := 0; j < h; j++ {
		if _, err := io.ReadFull(c.br, row); err != nil {
			return err
		}
		off := c.fb.PixOffset(x, y+j)
		for i := 0; i < w; i++ {
			c.fb.Pix[off+i*4+0] = row[i*4+2]
			c.fb.Pix[off+i*4+1] = row[i*4+1]
			c.fb.Pix[off+i*4+2] = row[i*4+0]
			c.fb.Pix[off+i*4+3] = 0xff
		}
	}
	c.painted += w * h
	return nil
}

// Screenshot reads the whole display and returns it as a PNG.
func (c *Client) Screenshot(ctx context.Context) ([]byte, error) {
	var out []byte
	err := c.guard(ctx, func() error {
		c.painted = 0
		if err := c.requestUpdate(false, 0, 0, c.width, c.height); err != nil {
			return err
		}
		for c.painted < c.width*c.height {
			resized, err := c.readUpdate()
			if err != nil {
				return err
			}
			if resized {
				if err := c.requestUpdate(false, 0, 0, c.width, c.height); err != nil {
					return err
				}
			}
		}
		var b bytes.Buffer
		if err := png.Encode(&b, c.fb); err != nil {
			return err
		}
		out = b.Bytes()
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the guest display: %w", err)
	}
	return out, nil
}

// flush proves the server has processed everything sent so far: it asks for
// one pixel and waits for the answer, which an in-order server can only give
// after the events before the request.
func (c *Client) flush() error {
	if err := c.requestUpdate(false, 0, 0, 1, 1); err != nil {
		return err
	}
	_, err := c.readUpdate()
	return err
}

// Sync waits until the server has handled every event sent so far.
func (c *Client) Sync(ctx context.Context) error {
	if err := c.guard(ctx, c.flush); err != nil {
		return fmt.Errorf("wait for the guest to take the input: %w", err)
	}
	return nil
}

func (c *Client) key(sym uint32, down bool) error {
	var b [8]byte
	b[0] = msgKeyEvent
	if down {
		b[1] = 1
	}
	binary.BigEndian.PutUint32(b[4:], sym)
	_, err := c.rw.Write(b[:])
	return err
}

func (c *Client) pointer(mask byte, x, y int) error {
	if x < 0 || y < 0 || x > 0xffff || y > 0xffff {
		return fmt.Errorf("point %d,%d does not fit the RFB pointer message", x, y)
	}
	var b [6]byte
	b[0] = msgPointerEvent
	b[1] = mask
	binary.BigEndian.PutUint16(b[2:], uint16(x)) //nolint:gosec // checked against the display size
	binary.BigEndian.PutUint16(b[4:], uint16(y)) //nolint:gosec // checked against the display size
	_, err := c.rw.Write(b[:])
	return err
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
