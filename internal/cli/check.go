package cli

import (
	"io"
	"os"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/registry"
)

// CheckArgs resolves args against the command tree, parses their flags and
// checks the positional arguments against the command's own rule, the way
// Execute would, but runs no command. It returns an error for an unknown
// command, flag, flag value or argument count. The docs check uses it to test
// every command line a page shows.
func CheckArgs(args []string) error {
	d := Deps{Out: io.Discard, Err: io.Discard, In: os.Stdin, Backend: backend.Routed, Images: defaultStore, Registry: registry.New}
	root, _ := newRoot(d)
	cmd, rest, err := root.Find(args)
	if err != nil {
		return err
	}
	if err := cmd.ParseFlags(rest); err != nil {
		return err
	}
	// The root's pre-run hook checks the --output value, which a parse alone
	// accepts: "-o shot.png" is a valid flag with a bad value.
	if err := root.PersistentPreRunE(cmd, cmd.Flags().Args()); err != nil {
		return err
	}
	return cmd.ValidateArgs(cmd.Flags().Args())
}
