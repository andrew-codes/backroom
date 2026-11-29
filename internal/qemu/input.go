package qemu

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/input"
)

// Executor runs one QMP command. *QMP implements it; tests substitute a fake.
type Executor interface {
	Execute(command string, args any) (json.RawMessage, error)
}

// absMax is the range of an absolute pointer axis; QEMU scales it to the
// guest display.
const absMax = 0x7fff

// keyHold is how long a key press stays down, long enough for a guest that
// polls its keyboard (USB HID) to see it.
const keyHold = 40 // milliseconds

// qcodes maps input key names to QEMU qcodes where they differ.
var qcodes = map[string]string{
	"enter": "ret", "space": "spc", "escape": "esc", "pageup": "pgup", "pagedown": "pgdn",
	"-": "minus", "=": "equal", "[": "bracket_left", "]": "bracket_right", "\\": "backslash",
	";": "semicolon", "'": "apostrophe", ",": "comma", ".": "dot", "/": "slash", "`": "grave_accent",
}

var modQcodes = map[string]string{"shift": "shift", "ctrl": "ctrl", "alt": "alt", "super": "meta_l"}

func qcode(key string) string {
	if q, ok := qcodes[key]; ok {
		return q
	}
	return key // letters, digits, f1-f12, tab, backspace, delete, insert, home, end, up, down, left, right
}

// SendKey presses p through QMP send-key and releases it.
func SendKey(x Executor, p input.Press) error {
	keys := make([]map[string]any, 0, len(p.Mods)+1)
	for _, m := range p.Mods {
		keys = append(keys, map[string]any{"type": "qcode", "data": modQcodes[m]})
	}
	keys = append(keys, map[string]any{"type": "qcode", "data": qcode(p.Key)})
	_, err := x.Execute("send-key", map[string]any{"keys": keys, "hold-time": keyHold})
	return err
}

// SendKeySpec parses a key spec such as "ctrl+alt+delete" and presses it.
func SendKeySpec(x Executor, spec string) error {
	p, err := input.ParseKey(spec)
	if err != nil {
		return err
	}
	return SendKey(x, p)
}

// SendText types text one key press at a time. pause separates presses so a
// guest that polls its keyboard does not drop or repeat keys.
func SendText(x Executor, text string, pause time.Duration) error {
	presses, err := input.Text(text)
	if err != nil {
		return err
	}
	for _, p := range presses {
		if err := SendKey(x, p); err != nil {
			return err
		}
		time.Sleep(pause)
	}
	return nil
}

// SendPointer moves the guest pointer to pixel (px, py) of a w by h display
// and, when button is not empty, clicks that button there. It needs an
// absolute pointing device in the guest (a USB tablet).
func SendPointer(x Executor, px, py, w, h int, button string) error {
	if w <= 0 || h <= 0 {
		return fmt.Errorf("guest display has no size (%dx%d)", w, h)
	}
	if px >= w || py >= h {
		return fmt.Errorf("point %d,%d is outside the %dx%d guest display", px, py, w, h)
	}
	events := []map[string]any{
		{"type": "abs", "data": map[string]any{"axis": "x", "value": px * absMax / w}},
		{"type": "abs", "data": map[string]any{"axis": "y", "value": py * absMax / h}},
	}
	send := func(evs []map[string]any) error {
		_, err := x.Execute("input-send-event", map[string]any{"events": evs})
		return err
	}
	if err := send(events); err != nil {
		return err
	}
	if button == "" {
		return nil
	}
	press := func(down bool) []map[string]any {
		return []map[string]any{{"type": "btn", "data": map[string]any{"button": button, "down": down}}}
	}
	if err := send(press(true)); err != nil {
		return err
	}
	time.Sleep(keyHold * time.Millisecond)
	return send(press(false))
}

// PPMSize reads the dimensions from the header of a binary PPM.
func PPMSize(r io.Reader) (w, h int, err error) {
	br := bufio.NewReader(r)
	var magic string
	var maxval int
	if err := scanTokens(br, &magic, &w, &h, &maxval); err != nil {
		return 0, 0, fmt.Errorf("read ppm header: %w", err)
	}
	if !strings.HasPrefix(magic, "P6") {
		return 0, 0, fmt.Errorf("unsupported ppm %q", magic)
	}
	return w, h, nil
}
