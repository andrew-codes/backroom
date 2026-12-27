// Package vzctl is the wire protocol of the macOS (vz) driver. It is pure Go
// and builds on every OS so the protocol is unit-testable anywhere.
//
// It carries the CLI's control requests (status, stop, screenshot, input) to the
// per-VM host process as length-prefixed JSON frames over a unix socket in the
// VM directory. Commands for the guest use internal/agent instead.
package vzctl

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// AgentPort is the vsock port the guest agent listens on and the host process
// proxies to its agent socket.
const AgentPort = 1024

// MaxFrame bounds one frame so a corrupt peer cannot force a huge allocation.
const MaxFrame = 256 << 20

// Operations understood by the host process. Exec and ping do not go through
// here: the host process exposes the guest agent on its own socket, which is
// spoken to with internal/agent.Client.
const (
	OpStatus     = "status"
	OpScreenshot = "screenshot"
	OpStop       = "stop"
	OpInput      = "input"
	OpPause      = "pause"
	OpResume     = "resume"
	// OpSave pauses the guest, writes its memory and device state to the file
	// named by Request.Path and then ends the host process, which takes the
	// guest with it. The request fails, and the guest keeps running, if the
	// state cannot be written.
	OpSave = "save"
)

// Request is one command to the host process.
type Request struct {
	Op string `json:"op"`
	// Kind, Keys, X and Y describe an input event (op input): kind is "key",
	// "type", "click" or "move"; X and Y are guest pixels from the top-left.
	Kind string `json:"kind,omitempty"`
	// GraceMS (op stop) is how long the guest may take to shut down cleanly
	// before it is forced off, in milliseconds. Zero means the host's default.
	GraceMS int64 `json:"grace_ms,omitempty"`
	// Path (op save) is the file the state is written to.
	Path string `json:"path,omitempty"`
	Keys string `json:"keys,omitempty"`
	X    int    `json:"x,omitempty"`
	Y    int    `json:"y,omitempty"`
}

// Response answers one Request.
type Response struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// PNG carries a screenshot.
	PNG []byte `json:"png,omitempty"`
	// State is the VM state reported by the host process.
	State string `json:"state,omitempty"`
}

// Err converts a failed response into an error.
func (r Response) Err() error {
	if r.OK {
		return nil
	}
	if r.Error == "" {
		return errors.New("request failed")
	}
	return errors.New(r.Error)
}

// WriteFrame writes v as one frame.
func WriteFrame(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > MaxFrame {
		return fmt.Errorf("frame too large: %d bytes", len(b))
	}
	buf := make([]byte, 4, 4+len(b))
	binary.BigEndian.PutUint32(buf, uint32(len(b))) //nolint:gosec // bounded by MaxFrame
	_, err = w.Write(append(buf, b...))
	return err
}

// ReadFrame reads one frame into v.
func ReadFrame(r io.Reader, v any) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > MaxFrame {
		return fmt.Errorf("frame too large: %d bytes", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// Roundtrip sends req on rw and reads the response.
func Roundtrip(rw io.ReadWriter, req Request) (Response, error) {
	var resp Response
	if err := WriteFrame(rw, req); err != nil {
		return resp, err
	}
	if err := ReadFrame(rw, &resp); err != nil {
		return resp, err
	}
	return resp, nil
}

// HostStartTimeout bounds how long the driver waits for a new host process to
// answer. What the host process does before that has to end sooner, or its own
// error is lost.
const HostStartTimeout = 30 * time.Second

// SaveTimeout bounds how long the host process may take to write a saved state.
const SaveTimeout = 10 * time.Minute

// CallWithin is Call with a deadline on the whole exchange, for a request such
// as save that legitimately takes a while.
func CallWithin(path string, req Request, d time.Duration) (Response, error) {
	c, err := net.DialTimeout("unix", path, 5*time.Second)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = c.Close() }()
	if err := c.SetDeadline(time.Now().Add(d)); err != nil {
		return Response{}, err
	}
	return Roundtrip(c, req)
}

// Call sends one request to the host process listening on the unix socket at
// path and returns its response.
func Call(path string, req Request) (Response, error) {
	c, err := net.DialTimeout("unix", path, 5*time.Second)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = c.Close() }()
	return Roundtrip(c, req)
}
