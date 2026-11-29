// Package input is the platform-neutral vocabulary for keyboard and pointer
// input to a guest: key specs such as "ctrl+alt+delete", the US keyboard
// layout that turns typed text into key presses, and validation of an input
// event. Each driver maps these names onto its own device (QEMU qcodes, Hyper-V
// virtual-key codes); this package never talks to a device.
package input

import (
	"errors"
	"fmt"
	"strings"
)

// Event kinds.
const (
	KindKey   = "key"
	KindType  = "type"
	KindClick = "click"
	KindMove  = "move"
)

// Pointer buttons.
const (
	ButtonLeft   = "left"
	ButtonRight  = "right"
	ButtonMiddle = "middle"
)

// Press is one key press: a key name from the table below and the modifiers
// held while it goes down. Names are lower case: "a", "1", "enter", "f5".
type Press struct {
	Key  string
	Mods []string // subset of "shift", "ctrl", "alt", "super", in that order
}

var modifierAliases = map[string]string{
	"shift": "shift", "ctrl": "ctrl", "control": "ctrl",
	"alt": "alt", "opt": "alt", "option": "alt",
	"super": "super", "cmd": "super", "command": "super", "win": "super", "meta": "super",
}

var modOrder = []string{"shift", "ctrl", "alt", "super"}

var keyAliases = map[string]string{
	"return": "enter", "esc": "escape", "del": "delete", "bksp": "backspace",
	"pgup": "pageup", "pgdn": "pagedown", "pagedown": "pagedown", "ins": "insert",
}

// namedKeys are the keys that have a name rather than a character.
var namedKeys = map[string]bool{
	"enter": true, "tab": true, "space": true, "backspace": true, "delete": true,
	"escape": true, "insert": true, "home": true, "end": true, "pageup": true,
	"pagedown": true, "up": true, "down": true, "left": true, "right": true,
}

// shiftedPairs maps the shifted character to its unshifted key on a US layout.
const (
	shiftedFrom = `!@#$%^&*()_+{}|:"<>?~`
	shiftedTo   = `1234567890-=[]\;',./` + "`"
)

// punctuation are the unshifted symbol keys, by character.
const punctuation = "-=[]\\;',./`"

// ParseKey parses a key spec such as "enter", "ctrl+c" or "ctrl+alt+delete".
func ParseKey(spec string) (Press, error) {
	if strings.TrimSpace(spec) == "" {
		return Press{}, errors.New("empty key")
	}
	parts := strings.Split(strings.ToLower(spec), "+")
	last := parts[len(parts)-1]
	if last == "" && len(parts) >= 2 && parts[len(parts)-2] == "" {
		// "ctrl++" means ctrl and the plus key.
		last = "+"
		parts = parts[:len(parts)-1]
	}
	held := map[string]bool{}
	for _, m := range parts[:len(parts)-1] {
		canon, ok := modifierAliases[m]
		if !ok {
			return Press{}, fmt.Errorf("unknown modifier %q in %q", m, spec)
		}
		held[canon] = true
	}
	key, shift, err := canonicalKey(last)
	if err != nil {
		return Press{}, fmt.Errorf("%w in %q", err, spec)
	}
	if shift {
		held["shift"] = true
	}
	p := Press{Key: key}
	for _, m := range modOrder {
		if held[m] {
			p.Mods = append(p.Mods, m)
		}
	}
	return p, nil
}

// canonicalKey resolves one key name or character; shift reports that the
// character needs shift on a US layout ("+" is shift and "=").
func canonicalKey(name string) (key string, shift bool, err error) {
	if a, ok := keyAliases[name]; ok {
		name = a
	}
	if namedKeys[name] {
		return name, false, nil
	}
	if len(name) >= 2 && name[0] == 'f' {
		var n int
		if _, err := fmt.Sscanf(name[1:], "%d", &n); err == nil && n >= 1 && n <= 12 && fmt.Sprint(n) == name[1:] {
			return name, false, nil
		}
	}
	rs := []rune(name)
	if len(rs) != 1 {
		return "", false, fmt.Errorf("unknown key %q", name)
	}
	p, err := ForRune(rs[0])
	if err != nil {
		return "", false, err
	}
	return p.Key, len(p.Mods) > 0, nil
}

// ForRune returns the key press that types r on a US keyboard.
func ForRune(r rune) (Press, error) {
	switch {
	case r == '\n' || r == '\r':
		return Press{Key: "enter"}, nil
	case r == '\t':
		return Press{Key: "tab"}, nil
	case r == ' ':
		return Press{Key: "space"}, nil
	case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		return Press{Key: string(r)}, nil
	case r >= 'A' && r <= 'Z':
		return Press{Key: string(r + 'a' - 'A'), Mods: []string{"shift"}}, nil
	case strings.ContainsRune(punctuation, r):
		return Press{Key: string(r)}, nil
	}
	if i := strings.IndexRune(shiftedFrom, r); i >= 0 {
		return Press{Key: string(shiftedTo[i]), Mods: []string{"shift"}}, nil
	}
	return Press{}, fmt.Errorf("cannot type %q: not on a US keyboard", r)
}

// Text expands text into the key presses that type it.
func Text(text string) ([]Press, error) {
	out := make([]Press, 0, len(text))
	for _, r := range text {
		p, err := ForRune(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// ValidButton reports whether b names a pointer button; empty means left.
func ValidButton(b string) bool {
	switch b {
	case "", ButtonLeft, ButtonRight, ButtonMiddle:
		return true
	}
	return false
}
