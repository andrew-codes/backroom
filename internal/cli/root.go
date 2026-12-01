// Package cli wires the backroom command line.
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/doctor"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/paths"
	"github.com/andrew-codes/backroom/internal/registry"
)

const (
	formatText = "text"
	formatJSON = "json"
	formatTOON = "toon"
)

// Deps are the collaborators the commands use; tests substitute them.
type Deps struct {
	Out, Err io.Writer
	// In is the command's standard input, forwarded to exec and run. Nil
	// forwards nothing.
	In io.Reader
	// Backend returns the driver, or a router over the drivers of this
	// platform. Nil means backend.Routed.
	Backend func() (backend.Backend, error)
	// Images returns the image store. Nil means the store under paths.Home.
	Images func() (image.Store, error)
	// Host describes the machine for doctor. Nil means the real host.
	Host doctor.Host
	// Registry builds the registry client for image push and pull and for the
	// automatic pull in up. Nil means registry.New.
	Registry func(registry.Options) *registry.Client
}

type options struct {
	output string
	config string
	// tty and interactive are the -t and -i flags of exec and run.
	tty, interactive bool
}

// structured reports whether the output format is a machine-readable one
// (json or toon) rather than human text.
func (o *options) structured() bool { return o.output != formatText }

// Execute runs the CLI with args (without the program name) and returns the
// process exit code. Errors are rendered to stderr in the chosen format.
func Execute(args []string, stdout, stderr io.Writer) int {
	return run(args, Deps{Out: stdout, Err: stderr, In: os.Stdin})
}

func run(args []string, d Deps) int {
	if d.Backend == nil {
		d.Backend = backend.Routed
	}
	if d.Images == nil {
		d.Images = defaultStore
	}
	if d.Registry == nil {
		d.Registry = registry.New
	}
	root, opts := newRoot(d)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			return ee.code
		}
		return writeError(d.Err, opts.output, err)
	}
	return ExitOK
}

func newRoot(d Deps) (*cobra.Command, *options) {
	opts := &options{}
	root := &cobra.Command{
		Use:           "backroom",
		Short:         "Define and control ephemeral local virtual machines",
		Long:          "backroom defines and controls ephemeral virtual machines on the local machine so agents can test software in parallel without taking over the host.",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(*cobra.Command, []string) error {
			if !slices.Contains([]string{formatText, formatJSON, formatTOON}, opts.output) {
				return fmt.Errorf("invalid --output %q: want text, json or toon", opts.output)
			}
			return nil
		},
	}
	root.SetOut(d.Out)
	root.SetErr(d.Err)
	root.PersistentFlags().StringVarP(&opts.output, "output", "o", formatText, "output format: text (human), toon (agents) or json (programs)")
	root.PersistentFlags().StringVarP(&opts.config, "config", "c", config.DefaultFile, "path to the VM definition file")

	root.AddCommand(
		newVersionCmd(d, opts),
		newConfigCmd(d, opts),
		newImageCmd(d, opts),
		newUpCmd(d, opts),
		newDownCmd(d, opts),
		newStatusCmd(d, opts),
		newPauseCmd(d, opts),
		newResumeCmd(d, opts),
		newLsCmd(d, opts),
		newExecCmd(d, opts),
		newRunCmd(d, opts),
		newCpCmd(d, opts),
		newSnapshotCmd(d, opts),
		newRestoreCmd(d, opts),
		newBranchCmd(d, opts),
		newScreenshotCmd(d, opts),
		newDoctorCmd(d, opts),
		newInputCmd(d, opts),
		newPortfwdCmd(d, opts),
		newRemoteChanCmd(d, opts),
		newReapCmd(d, opts),
	)
	return root, opts
}

func defaultStore() (image.Store, error) {
	home, err := paths.Home()
	if err != nil {
		return image.Store{}, err
	}
	return image.Store{Root: paths.Images(home)}, nil
}
