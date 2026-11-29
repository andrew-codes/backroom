package vbox

import (
	"fmt"

	"github.com/andrew-codes/backroom/internal/input"
)

// Scan codes are PS/2 set 1, which `VBoxManage controlvm keyboardputscancode`
// takes: a key down is the code, a key up is the code with bit 7 set, and an
// extended key has an 0xE0 byte in front of both.
var scanCodes = map[string][]byte{
	"a": {0x1E}, "b": {0x30}, "c": {0x2E}, "d": {0x20}, "e": {0x12}, "f": {0x21},
	"g": {0x22}, "h": {0x23}, "i": {0x17}, "j": {0x24}, "k": {0x25}, "l": {0x26},
	"m": {0x32}, "n": {0x31}, "o": {0x18}, "p": {0x19}, "q": {0x10}, "r": {0x13},
	"s": {0x1F}, "t": {0x14}, "u": {0x16}, "v": {0x2F}, "w": {0x11}, "x": {0x2D},
	"y": {0x15}, "z": {0x2C},
	"1": {0x02}, "2": {0x03}, "3": {0x04}, "4": {0x05}, "5": {0x06}, "6": {0x07},
	"7": {0x08}, "8": {0x09}, "9": {0x0A}, "0": {0x0B},
	"-": {0x0C}, "=": {0x0D}, "[": {0x1A}, "]": {0x1B}, "\\": {0x2B}, ";": {0x27},
	"'": {0x28}, "`": {0x29}, ",": {0x33}, ".": {0x34}, "/": {0x35},
	"enter": {0x1C}, "tab": {0x0F}, "space": {0x39}, "backspace": {0x0E}, "escape": {0x01},
	"delete": {0xE0, 0x53}, "insert": {0xE0, 0x52}, "home": {0xE0, 0x47}, "end": {0xE0, 0x4F},
	"pageup": {0xE0, 0x49}, "pagedown": {0xE0, 0x51},
	"up": {0xE0, 0x48}, "down": {0xE0, 0x50}, "left": {0xE0, 0x4B}, "right": {0xE0, 0x4D},
	"f1": {0x3B}, "f2": {0x3C}, "f3": {0x3D}, "f4": {0x3E}, "f5": {0x3F}, "f6": {0x40},
	"f7": {0x41}, "f8": {0x42}, "f9": {0x43}, "f10": {0x44}, "f11": {0x57}, "f12": {0x58},
}

var modCodes = map[string][]byte{
	"shift": {0x2A}, "ctrl": {0x1D}, "alt": {0x38}, "super": {0xE0, 0x5B},
}

// up returns the key-up form of a key-down code.
func up(code []byte) []byte {
	out := append([]byte(nil), code...)
	out[len(out)-1] |= 0x80
	return out
}

// ScanCodes returns the byte sequence for the presses: for each, the modifiers
// down, the key down and up, then the modifiers up in reverse.
func ScanCodes(presses []input.Press) ([]byte, error) {
	var out []byte
	for _, p := range presses {
		key, ok := scanCodes[p.Key]
		if !ok {
			return nil, fmt.Errorf("no scan code for key %q", p.Key)
		}
		for _, m := range p.Mods {
			c, ok := modCodes[m]
			if !ok {
				return nil, fmt.Errorf("no scan code for modifier %q", m)
			}
			out = append(out, c...)
		}
		out = append(out, key...)
		out = append(out, up(key)...)
		for i := len(p.Mods) - 1; i >= 0; i-- {
			out = append(out, up(modCodes[p.Mods[i]])...)
		}
	}
	return out, nil
}

// hexBytes formats scan code bytes as the two-digit hex words controlvm takes.
func hexBytes(b []byte) []string {
	out := make([]string, len(b))
	for i, c := range b {
		out[i] = fmt.Sprintf("%02x", c)
	}
	return out
}
