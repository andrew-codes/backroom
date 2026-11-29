// Package rfbtest is a fake RFB server for tests: it speaks enough of the
// protocol (RFC 6143) to be driven by internal/rfb, serves a synthetic
// framebuffer and records the key and pointer events it receives. It can also
// misbehave in the ways a real server might, so the client's error paths run.
package rfbtest

import (
	"crypto/des" //nolint:gosec // RFB's VNC authentication is single DES
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
)

// Fault is a way for the server to misbehave.
type Fault int

// Faults a Server can inject.
const (
	FaultNone Fault = iota
	// FaultEncoding answers an update with an encoding the client never asked for.
	FaultEncoding
	// FaultRect sends a rectangle outside the display.
	FaultRect
	// FaultMessage sends a server message type that does not exist.
	FaultMessage
	// FaultHangUp closes the connection when the first update is requested.
	FaultHangUp
	// FaultSilent never answers an update request.
	FaultSilent
	// FaultHugeCutText sends a clipboard message far over the limit.
	FaultHugeCutText
)

// KeyEvent is one key event the server received.
type KeyEvent struct {
	Down   bool
	Keysym uint32
}

// PointerEvent is one pointer event the server received.
type PointerEvent struct {
	Mask byte
	X, Y int
}

// Server is a fake RFB server. Set its fields before the first connection.
type Server struct {
	Width, Height int
	// Password is the VNC password; empty means security type None.
	Password string
	// Minor is the RFB 3.x minor version to speak: 3, 7 or 8 (default 8).
	Minor int
	// Name is the desktop name.
	Name string
	// Refuse, when set, is the reason the server gives for refusing every
	// connection at the security step.
	Refuse string
	// Chatter makes the server send a bell, a colour map and clipboard text
	// ahead of every update, which a client must skip.
	Chatter bool
	// Split sends a full update as one rectangle per row.
	Split bool
	// ResizeTo, when set, makes the server announce a DesktopSize change to
	// that size when it first sees an update request.
	ResizeTo [2]int
	// Pixel gives the colour at x, y; the default is a gradient.
	Pixel func(x, y int) (r, g, b byte)
	Fault Fault

	mu       sync.Mutex
	keys     []KeyEvent
	pointers []PointerEvent
	format   []byte
	encs     []int32
	requests int
	resized  bool
}

// Keys returns the key events received so far.
func (s *Server) Keys() []KeyEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]KeyEvent(nil), s.keys...)
}

// Pointers returns the pointer events received so far.
func (s *Server) Pointers() []PointerEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]PointerEvent(nil), s.pointers...)
}

// PixelFormat returns the 16 pixel-format bytes the client asked for.
func (s *Server) PixelFormat() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.format...)
}

// Encodings returns the encodings the client asked for.
func (s *Server) Encodings() []int32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int32(nil), s.encs...)
}

// Requests returns how many update requests have arrived.
func (s *Server) Requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// Pipe starts the server on one end of an in-memory connection and returns the
// other end for the client.
func (s *Server) Pipe() io.ReadWriteCloser {
	cli, srv := net.Pipe()
	go func() {
		defer func() { _ = srv.Close() }()
		_ = s.Serve(srv)
	}()
	return cli
}

func (s *Server) pixel(x, y int) (byte, byte, byte) {
	if s.Pixel != nil {
		return s.Pixel(x, y)
	}
	return byte(x * 7 & 0xff), byte(y * 11 & 0xff), byte((x + y) & 0xff) //nolint:gosec // masked
}

// Serve speaks RFB on rw until the client leaves or a step fails.
func (s *Server) Serve(rw io.ReadWriter) error {
	minor := s.Minor
	if minor == 0 {
		minor = 8
	}
	if _, err := fmt.Fprintf(rw, "RFB 003.%03d\n", minor); err != nil {
		return err
	}
	var ver [12]byte
	if _, err := io.ReadFull(rw, ver[:]); err != nil {
		return err
	}
	var cm int
	if _, err := fmt.Sscanf(string(ver[8:11]), "%03d", &cm); err != nil {
		return err
	}
	use := min(cm, minor)
	if err := s.security(rw, use); err != nil {
		return err
	}
	var shared [1]byte
	if _, err := io.ReadFull(rw, shared[:]); err != nil {
		return err
	}
	name := s.Name
	if name == "" {
		name = "fake"
	}
	init := make([]byte, 24, 24+len(name))
	binary.BigEndian.PutUint16(init[0:], uint16(s.Width))  //nolint:gosec // test sizes
	binary.BigEndian.PutUint16(init[2:], uint16(s.Height)) //nolint:gosec // test sizes
	copy(init[4:], []byte{32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0})
	binary.BigEndian.PutUint32(init[20:], uint32(len(name))) //nolint:gosec // short test names
	if _, err := rw.Write(append(init, name...)); err != nil {
		return err
	}
	return s.loop(rw)
}

func (s *Server) security(rw io.ReadWriter, use int) error {
	want := byte(1)
	if s.Password != "" {
		want = 2
	}
	if s.Refuse != "" {
		if use >= 7 {
			if _, err := rw.Write([]byte{0}); err != nil {
				return err
			}
		} else if _, err := rw.Write([]byte{0, 0, 0, 0}); err != nil {
			return err
		}
		return s.reason(rw, s.Refuse)
	}
	if use >= 7 {
		offer := []byte{1, want}
		if want == 1 {
			offer = []byte{1, 1}
		}
		if _, err := rw.Write(offer); err != nil {
			return err
		}
		var pick [1]byte
		if _, err := io.ReadFull(rw, pick[:]); err != nil {
			return err
		}
		if pick[0] != want {
			return fmt.Errorf("client picked security %d, want %d", pick[0], want)
		}
	} else if _, err := rw.Write([]byte{0, 0, 0, want}); err != nil {
		return err
	}
	if want == 2 {
		ok, err := s.vncAuth(rw)
		if err != nil {
			return err
		}
		if !ok {
			if _, err := rw.Write([]byte{0, 0, 0, 1}); err != nil {
				return err
			}
			if use >= 8 {
				return s.reason(rw, "Authentication failure")
			}
			return nil
		}
	}
	if use >= 8 || want != 1 {
		_, err := rw.Write([]byte{0, 0, 0, 0})
		return err
	}
	return nil
}

func (s *Server) reason(rw io.Writer, text string) error {
	b := make([]byte, 4, 4+len(text))
	binary.BigEndian.PutUint32(b, uint32(len(text))) //nolint:gosec // short test text
	_, err := rw.Write(append(b, text...))
	return err
}

func (s *Server) vncAuth(rw io.ReadWriter) (bool, error) {
	challenge := []byte("0123456789abcdef")
	if _, err := rw.Write(challenge); err != nil {
		return false, err
	}
	got := make([]byte, 16)
	if _, err := io.ReadFull(rw, got); err != nil {
		return false, err
	}
	key := make([]byte, 8)
	copy(key, s.Password)
	for i, b := range key {
		var r byte
		for bit := 0; bit < 8; bit++ {
			r |= (b >> bit & 1) << (7 - bit)
		}
		key[i] = r
	}
	block, err := des.NewCipher(key) //nolint:gosec // see the import
	if err != nil {
		return false, err
	}
	want := make([]byte, 16)
	// codeql[go/weak-cryptographic-algorithm] same DES challenge.
	block.Encrypt(want[0:8], challenge[0:8])
	// codeql[go/weak-cryptographic-algorithm] same DES challenge.
	block.Encrypt(want[8:16], challenge[8:16])
	return string(got) == string(want), nil
}

func (s *Server) loop(rw io.ReadWriter) error {
	for {
		var t [1]byte
		if _, err := io.ReadFull(rw, t[:]); err != nil {
			return err
		}
		switch t[0] {
		case 0: // SetPixelFormat
			var b [19]byte
			if _, err := io.ReadFull(rw, b[:]); err != nil {
				return err
			}
			s.mu.Lock()
			s.format = append([]byte(nil), b[3:19]...)
			s.mu.Unlock()
		case 2: // SetEncodings
			var b [3]byte
			if _, err := io.ReadFull(rw, b[:]); err != nil {
				return err
			}
			n := int(binary.BigEndian.Uint16(b[1:3]))
			encs := make([]int32, n)
			for i := range encs {
				var e [4]byte
				if _, err := io.ReadFull(rw, e[:]); err != nil {
					return err
				}
				encs[i] = int32(binary.BigEndian.Uint32(e[:])) //nolint:gosec // signed on the wire
			}
			s.mu.Lock()
			s.encs = encs
			s.mu.Unlock()
		case 3: // FramebufferUpdateRequest
			var b [9]byte
			if _, err := io.ReadFull(rw, b[:]); err != nil {
				return err
			}
			if err := s.update(rw, b); err != nil {
				return err
			}
		case 4: // KeyEvent
			var b [7]byte
			if _, err := io.ReadFull(rw, b[:]); err != nil {
				return err
			}
			s.mu.Lock()
			s.keys = append(s.keys, KeyEvent{Down: b[0] == 1, Keysym: binary.BigEndian.Uint32(b[3:7])})
			s.mu.Unlock()
		case 5: // PointerEvent
			var b [5]byte
			if _, err := io.ReadFull(rw, b[:]); err != nil {
				return err
			}
			s.mu.Lock()
			s.pointers = append(s.pointers, PointerEvent{Mask: b[0], X: int(binary.BigEndian.Uint16(b[1:3])), Y: int(binary.BigEndian.Uint16(b[3:5]))})
			s.mu.Unlock()
		default:
			return fmt.Errorf("client sent message type %d", t[0])
		}
	}
}

func rect(x, y, w, h int, enc int32) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint16(b[0:], uint16(x))   //nolint:gosec // test sizes
	binary.BigEndian.PutUint16(b[2:], uint16(y))   //nolint:gosec // test sizes
	binary.BigEndian.PutUint16(b[4:], uint16(w))   //nolint:gosec // test sizes
	binary.BigEndian.PutUint16(b[6:], uint16(h))   //nolint:gosec // test sizes
	binary.BigEndian.PutUint32(b[8:], uint32(enc)) //nolint:gosec // an encoding is signed on the wire
	return b
}

func header(n int) []byte {
	return []byte{0, 0, byte(n >> 8 & 0xff), byte(n & 0xff)} //nolint:gosec // masked
}

func (s *Server) update(rw io.Writer, b [9]byte) error {
	x := int(binary.BigEndian.Uint16(b[1:3]))
	y := int(binary.BigEndian.Uint16(b[3:5]))
	w := int(binary.BigEndian.Uint16(b[5:7]))
	h := int(binary.BigEndian.Uint16(b[7:9]))
	s.mu.Lock()
	s.requests++
	first := !s.resized && s.ResizeTo[0] > 0
	if first {
		s.resized = true
		s.Width, s.Height = s.ResizeTo[0], s.ResizeTo[1]
	}
	s.mu.Unlock()

	switch s.Fault {
	case FaultHangUp:
		return io.EOF
	case FaultSilent:
		return nil
	case FaultMessage:
		_, err := rw.Write([]byte{99})
		return err
	case FaultHugeCutText:
		_, err := rw.Write([]byte{3, 0, 0, 0, 0xff, 0xff, 0xff, 0xff})
		return err
	case FaultEncoding:
		out := append(header(1), rect(0, 0, 1, 1, 7)...)
		_, err := rw.Write(out)
		return err
	case FaultRect:
		out := append(header(1), rect(s.Width, s.Height, 1, 1, 0)...)
		out = append(out, 0, 0, 0, 0)
		_, err := rw.Write(out)
		return err
	}
	var out []byte
	if s.Chatter {
		out = append(out, 2)                                  // Bell
		out = append(out, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0) // colour map: one entry
		out = append(out, 3, 0, 0, 0, 0, 0, 0, 2, 'h', 'i')   // cut text "hi"
	}
	if first {
		out = append(out, header(1)...)
		out = append(out, rect(0, 0, s.Width, s.Height, -223)...)
		_, err := rw.Write(out)
		return err
	}
	x, y, w, h = clip(x, y, w, h, s.Width, s.Height)
	if s.Split && h > 1 {
		out = append(out, header(h)...)
		for j := 0; j < h; j++ {
			out = append(out, rect(x, y+j, w, 1, 0)...)
			out = s.pixels(out, x, y+j, w, 1)
		}
	} else {
		out = append(out, header(1)...)
		out = append(out, rect(x, y, w, h, 0)...)
		out = s.pixels(out, x, y, w, h)
	}
	_, err := rw.Write(out)
	return err
}

func clip(x, y, w, h, maxW, maxH int) (int, int, int, int) {
	x, y = min(x, maxW-1), min(y, maxH-1)
	return x, y, min(w, maxW-x), min(h, maxH-y)
}

// pixels appends the rectangle as little-endian B, G, R, 0.
func (s *Server) pixels(out []byte, x, y, w, h int) []byte {
	for j := 0; j < h; j++ {
		for i := 0; i < w; i++ {
			r, g, b := s.pixel(x+i, y+j)
			out = append(out, b, g, r, 0)
		}
	}
	return out
}
