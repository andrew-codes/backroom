package backend

import (
	"context"
	"fmt"

	"github.com/andrew-codes/backroom/internal/hyperv"
	"github.com/andrew-codes/backroom/internal/input"
)

// Input sends keyboard or pointer input to the guest through the hypervisor's
// virtual keyboard and mouse. It never opens vmconnect or touches the host's
// input devices, so host focus and cursor stay put.
func (b *hypervBackend) Input(ctx context.Context, id string, ev InputEvent) error {
	if err := validateInput(ev); err != nil {
		return err
	}
	var acts []hyperv.KeyAction
	switch ev.Kind {
	case input.KindKey:
		p, err := input.ParseKey(ev.Keys)
		if err != nil {
			return err
		}
		if acts, err = hyperv.KeyActions(p); err != nil {
			return err
		}
	case input.KindType:
		presses, err := input.Text(ev.Keys)
		if err != nil {
			return err
		}
		for _, p := range presses {
			a, err := hyperv.KeyActions(p)
			if err != nil {
				return err
			}
			acts = append(acts, a...)
		}
	}
	button := 0
	if ev.Kind == input.KindClick {
		var err error
		if button, err = hyperv.MouseButton(ev.Button); err != nil {
			return err
		}
	}
	if err := b.requireRunning(ctx, id); err != nil {
		return err
	}
	switch ev.Kind {
	case input.KindKey, input.KindType:
		if len(acts) == 0 {
			return nil
		}
		if err := b.ctl.SendKeys(ctx, id, acts); err != nil {
			return fmt.Errorf("input: %w", err)
		}
		return nil
	}
	if err := b.ctl.SendPointer(ctx, id, ev.X, ev.Y, button); err != nil {
		return fmt.Errorf("input: %w", err)
	}
	return nil
}

// validateInput checks an event before any driver acts on it.
func validateInput(ev InputEvent) error {
	switch ev.Kind {
	case input.KindKey, input.KindType, input.KindMove:
	case input.KindClick:
		if !input.ValidButton(ev.Button) {
			return fmt.Errorf("unknown pointer button %q", ev.Button)
		}
	default:
		return fmt.Errorf("unknown input kind %q", ev.Kind)
	}
	return nil
}
