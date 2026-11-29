package rfb

import (
	"context"
	"fmt"
	"strconv"

	"github.com/andrew-codes/backroom/internal/input"
)

// X11 keysyms for the keys internal/input names. QEMU's VNC server turns a
// keysym into the guest's scancode, so the guest sees a real key press.
var namedSyms = map[string]uint32{
	"enter": 0xff0d, "tab": 0xff09, "space": 0x20, "backspace": 0xff08,
	"delete": 0xffff, "escape": 0xff1b, "insert": 0xff63, "home": 0xff50,
	"end": 0xff57, "pageup": 0xff55, "pagedown": 0xff56, "up": 0xff52,
	"down": 0xff54, "left": 0xff51, "right": 0xff53,
}

var modSyms = map[string]uint32{"shift": 0xffe1, "ctrl": 0xffe3, "alt": 0xffe9, "super": 0xffeb}

// Keysym returns the X11 keysym of an input key name: a named key, f1 to f12,
// or one printable ASCII character.
func Keysym(key string) (uint32, error) {
	if s, ok := namedSyms[key]; ok {
		return s, nil
	}
	if len(key) >= 2 && key[0] == 'f' {
		if n, err := strconv.Atoi(key[1:]); err == nil && n >= 1 && n <= 12 {
			return 0xffbe + uint32(n-1), nil //nolint:gosec // n is 1..12
		}
	}
	if len(key) == 1 && key[0] > 0x20 && key[0] < 0x7f {
		return uint32(key[0]), nil
	}
	return 0, fmt.Errorf("no keysym for key %q", key)
}

// pressKeys resolves a press to the keysyms to hold (modifiers first) and the
// key's own.
func pressKeys(p input.Press) (mods []uint32, key uint32, err error) {
	key, err = Keysym(p.Key)
	if err != nil {
		return nil, 0, err
	}
	for _, m := range p.Mods {
		s, ok := modSyms[m]
		if !ok {
			return nil, 0, fmt.Errorf("unknown modifier %q", m)
		}
		mods = append(mods, s)
	}
	return mods, key, nil
}

// sendPress holds the modifiers, taps the key and releases everything in
// reverse. A failure part way still releases what is down.
func (c *Client) sendPress(ctx context.Context, mods []uint32, key uint32) (err error) {
	var down []uint32
	defer func() {
		for i := len(down) - 1; i >= 0; i-- {
			if rerr := c.key(down[i], false); err == nil {
				err = rerr
			}
		}
	}()
	for _, m := range mods {
		if err := c.key(m, true); err != nil {
			return err
		}
		down = append(down, m)
	}
	if err := c.key(key, true); err != nil {
		return err
	}
	down = append(down, key)
	return sleep(ctx, c.Hold)
}

// Key presses a key spec such as "ctrl+alt+delete" and waits for the guest to
// take it.
func (c *Client) Key(ctx context.Context, spec string) error {
	p, err := input.ParseKey(spec)
	if err != nil {
		return err
	}
	return c.Press(ctx, p)
}

// Press sends one key press.
func (c *Client) Press(ctx context.Context, p input.Press) error {
	mods, key, err := pressKeys(p)
	if err != nil {
		return err
	}
	return c.guard(ctx, func() error {
		if err := c.sendPress(ctx, mods, key); err != nil {
			return err
		}
		return c.flush()
	})
}

// Type types text on a US keyboard, one key press at a time.
func (c *Client) Type(ctx context.Context, text string) error {
	presses, err := input.Text(text)
	if err != nil {
		return err
	}
	return c.guard(ctx, func() error {
		for i, p := range presses {
			mods, key, err := pressKeys(p)
			if err != nil {
				return err
			}
			if err := c.sendPress(ctx, mods, key); err != nil {
				return err
			}
			if i < len(presses)-1 {
				if err := sleep(ctx, c.TypePause); err != nil {
					return err
				}
			}
		}
		return c.flush()
	})
}

func buttonMask(button string) (byte, error) {
	switch button {
	case "", input.ButtonLeft:
		return ButtonLeft, nil
	case input.ButtonRight:
		return ButtonRight, nil
	case input.ButtonMiddle:
		return ButtonMiddle, nil
	}
	return 0, fmt.Errorf("unknown button %q", button)
}

func (c *Client) inBounds(x, y int) error {
	if x < 0 || y < 0 || x >= c.width || y >= c.height {
		return fmt.Errorf("point %d,%d is outside the %dx%d guest display", x, y, c.width, c.height)
	}
	return nil
}

// Move puts the guest pointer at x, y, in guest display pixels.
func (c *Client) Move(ctx context.Context, x, y int) error {
	if err := c.inBounds(x, y); err != nil {
		return err
	}
	return c.guard(ctx, func() error {
		if err := c.pointer(0, x, y); err != nil {
			return err
		}
		return c.flush()
	})
}

// Click moves the guest pointer to x, y and clicks a button there.
func (c *Client) Click(ctx context.Context, x, y int, button string) error {
	mask, err := buttonMask(button)
	if err != nil {
		return err
	}
	if err := c.inBounds(x, y); err != nil {
		return err
	}
	return c.guard(ctx, func() error {
		if err := c.pointer(0, x, y); err != nil {
			return err
		}
		if err := c.pointer(mask, x, y); err != nil {
			return err
		}
		held := sleep(ctx, c.Hold)
		// Release even when the wait was cut short, so no button stays down.
		if err := c.pointer(0, x, y); err != nil {
			return err
		}
		if held != nil {
			return held
		}
		return c.flush()
	})
}
