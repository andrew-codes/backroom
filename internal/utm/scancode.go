package utm

import (
	"fmt"

	"github.com/andrew-codes/backroom/internal/input"
)

// extended is the PC AT prefix of the keys that sit in the extended block.
const extended = 0xE0

// breakBit turns a make code into the matching break code.
const breakBit = 0x80

// scanSet1 maps a key name of internal/input to its PC AT set 1 make code.
var scanSet1 = map[string]int{
	"escape": 0x01, "1": 0x02, "2": 0x03, "3": 0x04, "4": 0x05, "5": 0x06, "6": 0x07,
	"7": 0x08, "8": 0x09, "9": 0x0A, "0": 0x0B, "-": 0x0C, "=": 0x0D, "backspace": 0x0E,
	"tab": 0x0F, "q": 0x10, "w": 0x11, "e": 0x12, "r": 0x13, "t": 0x14, "y": 0x15,
	"u": 0x16, "i": 0x17, "o": 0x18, "p": 0x19, "[": 0x1A, "]": 0x1B, "enter": 0x1C,
	"a": 0x1E, "s": 0x1F, "d": 0x20, "f": 0x21, "g": 0x22, "h": 0x23, "j": 0x24,
	"k": 0x25, "l": 0x26, ";": 0x27, "'": 0x28, "`": 0x29, "\\": 0x2B,
	"z": 0x2C, "x": 0x2D, "c": 0x2E, "v": 0x2F, "b": 0x30, "n": 0x31, "m": 0x32,
	",": 0x33, ".": 0x34, "/": 0x35, "space": 0x39,
	"f1": 0x3B, "f2": 0x3C, "f3": 0x3D, "f4": 0x3E, "f5": 0x3F, "f6": 0x40,
	"f7": 0x41, "f8": 0x42, "f9": 0x43, "f10": 0x44, "f11": 0x57, "f12": 0x58,
}

// scanExtended are the keys whose codes carry the 0xE0 prefix.
var scanExtended = map[string]int{
	"insert": 0x52, "delete": 0x53, "home": 0x47, "end": 0x4F, "pageup": 0x49,
	"pagedown": 0x51, "up": 0x48, "down": 0x50, "left": 0x4B, "right": 0x4D,
}

// modScan are the modifier keys; super is the left Windows or Command key.
var modScan = map[string][]int{
	"shift": {0x2A}, "ctrl": {0x1D}, "alt": {0x38}, "super": {extended, 0x5B},
}

// keyCodes returns the codes that press the key and the codes that release it.
func keyCodes(name string) (down, up []int, err error) {
	if c, ok := scanSet1[name]; ok {
		return []int{c}, []int{c | breakBit}, nil
	}
	if c, ok := scanExtended[name]; ok {
		return []int{extended, c}, []int{extended, c | breakBit}, nil
	}
	return nil, nil, fmt.Errorf("key %q has no scan code", name)
}

// ScanCodes returns the scan code sequence for one key press: the modifiers go
// down in order, the key goes down and up, then the modifiers come up in
// reverse.
func ScanCodes(p input.Press) ([]int, error) {
	down, up, err := keyCodes(p.Key)
	if err != nil {
		return nil, err
	}
	var codes []int
	for _, m := range p.Mods {
		mk, ok := modScan[m]
		if !ok {
			return nil, fmt.Errorf("modifier %q has no scan code", m)
		}
		codes = append(codes, mk...)
	}
	codes = append(codes, down...)
	codes = append(codes, up...)
	for i := len(p.Mods) - 1; i >= 0; i-- {
		mk := modScan[p.Mods[i]]
		if len(mk) == 2 {
			codes = append(codes, mk[0], mk[1]|breakBit)
		} else {
			codes = append(codes, mk[0]|breakBit)
		}
	}
	return codes, nil
}
