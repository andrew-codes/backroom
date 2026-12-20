package cli

import (
	"fmt"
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
	// --help asks for the command's text and runs nothing, so it is a valid line.
	cmd.InitDefaultHelpFlag()
	if err := cmd.ParseFlags(rest); err != nil {
		return err
	}
	if help, _ := cmd.Flags().GetBool("help"); help {
		return nil
	}
	// Find stops at the last command it matches, so "snapshot creat x" resolves
	// to the group "snapshot". Once flags are parsed, the words left over are the
	// positional arguments; a group with no action of its own cannot take them,
	// so they are a misspelled subcommand. Flags such as --help are not left over.
	words := cmd.Flags().Args()
	if len(words) > 0 && cmd.HasSubCommands() && !cmd.Runnable() {
		return fmt.Errorf("unknown command %q for %q", words[0], cmd.CommandPath())
	}
	// The root's pre-run hook checks the --output value, which a parse alone
	// accepts: "-o shot.png" is a valid flag with a bad value.
	if err := root.PersistentPreRunE(cmd, words); err != nil {
		return err
	}
	return cmd.ValidateArgs(words)
}
