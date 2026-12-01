package cli

import (
	"context"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/input"
)

// newInputCmd is "input": synthetic keyboard and pointer events for the guest
// display. They go to the guest's virtual devices, never to the host, so the
// host's focus and cursor stay where they are.
func newInputCmd(d Deps, opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "input",
		Short: "Send keyboard and mouse input to a VM without touching the host",
		Long: "Send keyboard and mouse input to a VM's display. Input goes to the guest's virtual keyboard and pointer, " +
			"so the host's focus, keyboard and cursor are never used. Pointer positions are guest display pixels " +
			"from the top-left; take a `screenshot` to see the size.",
	}
	send := func(ev backend.InputEvent, what string) func(context.Context, backend.Backend, []string) error {
		return func(ctx context.Context, b backend.Backend, args []string) error {
			if err := b.Input(ctx, args[0], ev); err != nil {
				return err
			}
			if opts.structured() {
				return writeOut(d.Out, opts.output, map[string]any{"vm": args[0], "kind": ev.Kind, "sent": what})
			}
			_, err := fmt.Fprintf(d.Out, "sent %s to %s\n", what, args[0])
			return err
		}
	}

	cmd.AddCommand(&cobra.Command{
		Use:   "key <name> <keys>",
		Short: "Press a key or key combination, such as enter or ctrl+alt+delete",
		Long: "Press one key, with optional modifiers joined by +: shift, ctrl, alt, super (cmd and win are aliases). " +
			"Keys are letters, digits, US punctuation, enter, tab, space, backspace, delete, escape, insert, home, end, " +
			"pageup, pagedown, up, down, left, right and f1 to f12.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := input.ParseKey(args[1]); err != nil {
				return err
			}
			ev := backend.InputEvent{Kind: input.KindKey, Keys: args[1]}
			return withBackend(d, send(ev, "key "+args[1]))(cmd, args)
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "type <name> <text>",
		Short: "Type text on the guest keyboard (US layout)",
		Long:  "Type text on the guest keyboard, one key press per character. A newline presses enter. Characters outside the US layout are rejected.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := input.Text(args[1]); err != nil {
				return err
			}
			ev := backend.InputEvent{Kind: input.KindType, Keys: args[1]}
			return withBackend(d, send(ev, fmt.Sprintf("%d characters", len([]rune(args[1])))))(cmd, args)
		},
	})

	var button string
	click := &cobra.Command{
		Use:   "click <name> <x> <y>",
		Short: "Move the guest pointer to x,y and click",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			x, y, err := parsePoint(args[1], args[2])
			if err != nil {
				return err
			}
			if !input.ValidButton(button) {
				return fmt.Errorf("invalid --button %q: want left, right or middle", button)
			}
			ev := backend.InputEvent{Kind: input.KindClick, X: x, Y: y, Button: button}
			return withBackend(d, send(ev, fmt.Sprintf("click at %d,%d", x, y)))(cmd, args)
		},
	}
	click.Flags().StringVar(&button, "button", input.ButtonLeft, "pointer button: left, right or middle")
	cmd.AddCommand(click)

	cmd.AddCommand(&cobra.Command{
		Use:   "move <name> <x> <y>",
		Short: "Move the guest pointer to x,y",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			x, y, err := parsePoint(args[1], args[2])
			if err != nil {
				return err
			}
			ev := backend.InputEvent{Kind: input.KindMove, X: x, Y: y}
			return withBackend(d, send(ev, fmt.Sprintf("move to %d,%d", x, y)))(cmd, args)
		},
	})
	return cmd
}

func parsePoint(xs, ys string) (x, y int, err error) {
	if x, err = strconv.Atoi(xs); err != nil || x < 0 {
		return 0, 0, fmt.Errorf("invalid x %q: want a pixel count of 0 or more", xs)
	}
	if y, err = strconv.Atoi(ys); err != nil || y < 0 {
		return 0, 0, fmt.Errorf("invalid y %q: want a pixel count of 0 or more", ys)
	}
	return x, y, nil
}
