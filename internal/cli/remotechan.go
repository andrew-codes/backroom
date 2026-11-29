package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/backend"
)

// newRemoteChanCmd is the hidden helper the proxmox and libvirt drivers re-run
// backroom as for a guest with `ports`: it holds the guest's agent console,
// serves the other commands through it and binds the forwards on 127.0.0.1, so
// they keep working after `backroom up` has returned. It ends when it is
// signalled or the guest stops. It is not part of the CLI contract.
func newRemoteChanCmd(d Deps, _ *options) *cobra.Command {
	return &cobra.Command{
		Use:                backend.RemoteChannelCommand,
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
			return backend.RunRemoteChannel(ctx, args, d.Err)
		},
	}
}
