//go:build !linux && !darwin

package backend

import (
	"context"
	"errors"
	"io"
	"net"

	"github.com/andrew-codes/backroom/internal/config"
)

// remotePortsAvailable is false off Linux and macOS: forwarding ports to a
// remote guest needs a detached helper process and a unix socket (decision
// 0034), so a Windows host gets ErrNotSupported at create.
var remotePortsAvailable = false

// RemoteChannelCommand is the hidden helper command; it only exists to give
// the same CLI on every OS.
const RemoteChannelCommand = "__remotechan"

type remoteChannel interface {
	Start(ctx context.Context, dir, kind, name string, forwards []config.Forward) (int, error)
}

type execChannel struct {
	exe string
	env []string
}

func (execChannel) Start(context.Context, string, string, string, []config.Forward) (int, error) {
	return 0, errors.New("port forwarding to remote guests needs a Linux or macOS backroom host")
}

func channelAlive(string) bool { return false }

func dialChannel(context.Context, string) (net.Conn, bool) { return nil, false }

func stopChannel(string) {}

// RunRemoteChannel is not available on this OS.
func RunRemoteChannel(context.Context, []string, io.Writer) error {
	return errors.New("port forwarding to remote guests needs a Linux or macOS backroom host")
}
