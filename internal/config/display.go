package config

import "fmt"

// Display limits for Display.Width and Display.Height, in pixels.
const (
	MinDisplayWidth  = 640
	MinDisplayHeight = 480
	MaxDisplayWidth  = 7680
	MaxDisplayHeight = 4320
)

// Display is the guest's virtual screen. Every field is optional; a driver
// keeps its own default for what is left out. A driver that cannot apply a
// setting rejects the definition at create time with an error that wraps
// backend.ErrNotSupported, never ignores it.
type Display struct {
	// Width and Height are the screen size in pixels. Set both or neither.
	Width  int `yaml:"width,omitempty" json:"width,omitempty"`
	Height int `yaml:"height,omitempty" json:"height,omitempty"`
	// Scale is the pixel density multiplier: 1 is a standard screen, 2 a
	// HiDPI one. Zero keeps the driver's default.
	Scale int `yaml:"scale,omitempty" json:"scale,omitempty"`
}

// IsZero reports whether the section is unset, so omitzero drops it.
func (d Display) IsZero() bool { return d == Display{} }

// HasSize reports whether width and height are set.
func (d Display) HasSize() bool { return d.Width > 0 && d.Height > 0 }

// Validate returns the problems with the section, each prefixed with display.
func (d Display) Validate() []string {
	var p []string
	add := func(format string, args ...any) { p = append(p, fmt.Sprintf(format, args...)) }
	if (d.Width == 0) != (d.Height == 0) {
		add("display: width and height must be set together")
	} else if d.Width != 0 {
		if d.Width < MinDisplayWidth || d.Width > MaxDisplayWidth {
			add("display.width: must be between %d and %d, got %d", MinDisplayWidth, MaxDisplayWidth, d.Width)
		}
		if d.Height < MinDisplayHeight || d.Height > MaxDisplayHeight {
			add("display.height: must be between %d and %d, got %d", MinDisplayHeight, MaxDisplayHeight, d.Height)
		}
	}
	switch d.Scale {
	case 0, 1, 2:
	default:
		add("display.scale: must be 1 or 2, got %d", d.Scale)
	}
	return p
}
