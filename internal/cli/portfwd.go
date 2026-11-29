package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/portfwd"
)

// newPortfwdCmd is the hidden helper the firecracker driver re-runs backroom
// as, so port forwards keep serving after `backroom up` has returned. It binds
// the forwards, creates the ready file and serves until it is signalled. It is
// not part of the CLI contract.
func newPortfwdCmd(d Deps, _ *options) *cobra.Command {
	return &cobra.Command{
		Use:                portfwd.HelperCommand,
		Hidden:             true,
		DisableFlagParsing: true,
		SilenceUsage:       true,
		RunE: func(cmd *cobra.Command, args []string) error {
			parent := cmd.Context()
			if parent == nil {
				parent = context.Background()
			}
			ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
			defer stop()
			return portfwd.RunHelper(ctx, args, d.Err)
		},
	}
}
