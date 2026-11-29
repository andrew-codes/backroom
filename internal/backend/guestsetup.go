package backend

import (
	"context"
	"fmt"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
)

// This file holds what the guest-agent drivers (qemu and hyperv) share: the
// stored form of a mount and the checks on it. Copy and provision code is in
// provision.go. None of it depends on the hypervisor.

// vmMount is one host directory brought into the guest. Mode is share or
// copy; records from before modes existed have none and are shares.
type vmMount struct {
	Source   string `json:"source"`
	Target   string `json:"target"`
	Mode     string `json:"mode,omitempty"`
	ReadOnly bool   `json:"readonly,omitempty"`
	Owner    string `json:"owner,omitempty"`
}

func (m vmMount) isCopy() bool { return m.Mode == config.MountCopy }

// resolveMounts turns the definition's mounts into absolute host directories,
// expanding $VAR in each source from the host environment.
func resolveMounts(in []config.Mount) ([]vmMount, error) {
	var out []vmMount
	for _, m := range in {
		abs, err := m.ResolveSource()
		if err != nil {
			return nil, err
		}
		out = append(out, vmMount{Source: abs, Target: m.Target, Mode: m.Mode, ReadOnly: m.ReadOnly, Owner: m.Owner})
	}
	return out, nil
}

const qemuShareWhy = ", Windows has no virtio-9p driver in the image"

// checkMounts rejects mounts the guest cannot take, so the mistake shows at
// create. A Linux guest takes shares and copies at paths below /. A Windows
// guest has no virtio-9p driver in the image, so it takes copies only, at a
// drive path or a path below /, and cannot chown them.
func checkMounts(guestOS string, mounts []config.Mount, shareWhy string) error {
	windows := guestOS == image.OSWindows
	for i, m := range mounts {
		switch {
		case windows && m.Mode != config.MountCopy:
			return fmt.Errorf("mounts[%d]: a share mount needs a Linux guest%s; use mode: copy", i, shareWhy)
		case windows && m.Owner != "":
			return fmt.Errorf("mounts[%d]: owner is not supported on a Windows guest", i)
		case !windows && config.IsWindowsPath(m.Target):
			return fmt.Errorf("mounts[%d]: target %q is a Windows path, but the guest is %s", i, m.Target, guestOS)
		}
	}
	return nil
}

// copyMount puts one copy mount into the guest.
func copyMount(ctx context.Context, client agent.Client, guestOS string, mt vmMount) error {
	return copyToGuest(ctx, client, guestOS, mt.Source, mt.Target, mt.Owner)
}
