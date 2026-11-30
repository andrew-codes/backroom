package remote

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
)

// DebugEnv switches on the remote diagnostics: with it set to anything but
// empty, 0 or false, the Proxmox serial relay prints the steps of its
// handshake and the first bytes it exchanges to standard error. Tickets, the
// token secret and anything past the first few frames are never printed, so the
// output is safe to paste into an issue.
const DebugEnv = "BACKROOM_REMOTE_DEBUG"

// debugPreview is the most bytes of one frame the diagnostics print.
const debugPreview = 48

// debugFrames is how many frames per direction the diagnostics print after the
// handshake; the rest of a session is guest data that may carry secrets.
const debugFrames = 4

// debugLog writes diagnostics. The zero value and nil print nothing.
type debugLog struct {
	mu sync.Mutex
	w  io.Writer
}

// debugFromEnv returns a log on standard error when DebugEnv asks for it.
func debugFromEnv() *debugLog {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(DebugEnv))) {
	case "", "0", "false", "no", "off":
		return nil
	}
	return &debugLog{w: os.Stderr}
}

func (d *debugLog) on() bool { return d != nil && d.w != nil }

func (d *debugLog) printf(format string, args ...any) {
	if !d.on() {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	_, _ = fmt.Fprintf(d.w, "backroom remote debug: "+format+"\n", args...)
}

// preview describes a frame: its length and the quoted start of it.
func preview(b []byte) string {
	cut := b
	more := ""
	if len(cut) > debugPreview {
		cut, more = cut[:debugPreview], "..."
	}
	return strconv.Itoa(len(b)) + " bytes " + strconv.Quote(string(cut)) + more
}
