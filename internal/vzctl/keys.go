package vzctl

import (
	"fmt"
	"strings"
)

// Key is one physical key press on a US keyboard.
type Key struct {
	Code  uint16 // macOS virtual key code
	Shift bool
	Chars string // characters the key produces with the modifiers applied
}

// Modifier flag bits, matching NSEventModifierFlags.
const (
	ModShift   uint64 = 1 << 17
	ModControl uint64 = 1 << 18
	ModOption  uint64 = 1 << 19
	ModCommand uint64 = 1 << 20
)

var baseKeys = map[rune]uint16{
	'a': 0, 's': 1, 'd': 2, 'f': 3, 'h': 4, 'g': 5, 'z': 6, 'x': 7, 'c': 8, 'v': 9, 'b': 11,
	'q': 12, 'w': 13, 'e': 14, 'r': 15, 'y': 16, 't': 17, '1': 18, '2': 19, '3': 20, '4': 21,
	'6': 22, '5': 23, '=': 24, '9': 25, '7': 26, '-': 27, '8': 28, '0': 29, ']': 30, 'o': 31,
	'u': 32, '[': 33, 'i': 34, 'p': 35, 'l': 37, 'j': 38, '\'': 39, 'k': 40, ';': 41, '\\': 42,
	',': 43, '/': 44, 'n': 45, 'm': 46, '.': 47, ' ': 49, '`': 50,
}

const shiftedFrom = `!@#$%^&*()_+{}|:"<>?~`
const shiftedTo = `1234567890-=[]\;',./` + "`"

var named = map[string]Key{
	"return": {Code: 36, Chars: "\r"}, "enter": {Code: 36, Chars: "\r"}, "tab": {Code: 48, Chars: "\t"},
	"space": {Code: 49, Chars: " "}, "delete": {Code: 51, Chars: "\x7f"}, "backspace": {Code: 51, Chars: "\x7f"},
	"esc": {Code: 53}, "escape": {Code: 53},
	"left": {Code: 123}, "right": {Code: 124}, "down": {Code: 125}, "up": {Code: 126},
}

// KeyForRune maps one typed character to the key press that produces it.
func KeyForRune(r rune) (Key, error) {
	if r == '\n' {
		return named["return"], nil
	}
	if i := strings.IndexRune(shiftedFrom, r); i >= 0 {
		base := rune(shiftedTo[i])
		return Key{Code: baseKeys[base], Shift: true, Chars: string(r)}, nil
	}
	if r >= 'A' && r <= 'Z' {
		return Key{Code: baseKeys[r+'a'-'A'], Shift: true, Chars: string(r)}, nil
	}
	if c, ok := baseKeys[r]; ok {
		return Key{Code: c, Chars: string(r)}, nil
	}
	return Key{}, fmt.Errorf("cannot type %q: not on a US keyboard", r)
}

// ParseKey parses a key spec such as "return", "tab", "cmd+q" or "ctrl+shift+a".
// It returns the key and the NSEventModifierFlags to hold.
func ParseKey(spec string) (Key, uint64, error) {
	parts := strings.Split(strings.ToLower(spec), "+")
	var flags uint64
	for _, m := range parts[:len(parts)-1] {
		switch m {
		case "shift":
			flags |= ModShift
		case "ctrl", "control":
			flags |= ModControl
		case "alt", "opt", "option":
			flags |= ModOption
		case "cmd", "command", "super":
			flags |= ModCommand
		default:
			return Key{}, 0, fmt.Errorf("unknown modifier %q in %q", m, spec)
		}
	}
	last := parts[len(parts)-1]
	if k, ok := named[last]; ok {
		return k, flags, nil
	}
	rs := []rune(last)
	if len(rs) != 1 {
		return Key{}, 0, fmt.Errorf("unknown key %q", last)
	}
	k, err := KeyForRune(rs[0])
	if err != nil {
		return Key{}, 0, err
	}
	if k.Shift {
		flags |= ModShift
	}
	return k, flags, nil
}
