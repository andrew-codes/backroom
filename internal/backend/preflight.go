package backend

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/portfwd"
	"github.com/andrew-codes/backroom/internal/remote"
	"github.com/andrew-codes/backroom/internal/wsl"
)

// This file holds the StartPreflighter of every driver but vz: whether the VM's
// name is free in the hypervisor, for the drivers that share one namespace with
// VMs backroom did not make, and whether its host ports are free, for the
// drivers whose Start fails on a taken one. hyperv and wsl2 replace a port proxy
// that is in the way, and utm, virtualbox and container leave the binding to
// their tool. utm has no preflight at all: asking UTM anything starts the app,
// which doctor must not do.

// checkHostPorts refuses ports the host side of the forwards cannot bind.
func checkHostPorts(ports []config.Port) error {
	var fws []portfwd.Forward
	for _, p := range ports {
		for _, f := range p.Forwards() {
			fws = append(fws, portfwd.Forward{Host: f.Host, Guest: f.Guest, Protocol: f.Protocol})
		}
	}
	if err := portfwd.CheckFree(fws); err != nil {
		return fmt.Errorf("ports: %w", err)
	}
	return nil
}

// PreflightStart implements StartPreflighter.
func (b *remoteBackend) PreflightStart(ctx context.Context, spec CreateSpec) error {
	if err := b.checkNameFree(ctx, spec.Config.Name); err != nil {
		return err
	}
	return checkHostPorts(spec.Config.Ports)
}

// PreflightStart implements StartPreflighter.
func (b *hypervBackend) PreflightStart(ctx context.Context, spec CreateSpec) error {
	return b.checkNameFree(ctx, spec.Config.Name)
}

// PreflightStart implements StartPreflighter.
func (b *desktopBackend) PreflightStart(ctx context.Context, spec CreateSpec) error {
	return b.checkNameFree(ctx, spec.Config.Name)
}

// PreflightStart implements StartPreflighter.
func (b *wsl2Backend) PreflightStart(ctx context.Context, spec CreateSpec) error {
	return b.checkNameFree(ctx, spec.Config.Name)
}

// PreflightStart implements StartPreflighter.
func (b *containerBackend) PreflightStart(ctx context.Context, spec CreateSpec) error {
	if err := b.cli.Available(); err != nil {
		return err
	}
	return b.checkNameFree(ctx, spec.Config.Name)
}

// checkNameFree refuses the name of any guest on the host, whoever owns it.
func (b *remoteBackend) checkNameFree(ctx context.Context, name string) error {
	g, err := b.host.Get(ctx, name)
	switch {
	case err == nil:
		return fmt.Errorf("%w: %q (owner %q) on this %s host", ErrExists, name, g.Labels.Owner, b.kind)
	case errors.Is(err, remote.ErrNotFound):
		return nil
	}
	return err
}

func (b *hypervBackend) checkNameFree(ctx context.Context, name string) error {
	states, err := b.ctl.VMStates(ctx)
	if err != nil {
		return err
	}
	if _, taken := states[name]; taken {
		return fmt.Errorf("%w: %q", ErrExists, name)
	}
	return nil
}

func (b *desktopBackend) checkNameFree(ctx context.Context, name string) error {
	states, err := b.ctl.States(ctx)
	if err != nil {
		return err
	}
	if _, taken := states[name]; taken {
		return fmt.Errorf("%w: %q", ErrExists, name)
	}
	return nil
}

func (b *wsl2Backend) checkNameFree(ctx context.Context, name string) error {
	names, err := b.ctl.Names(ctx)
	if err != nil {
		return err
	}
	if slices.Contains(names, wsl.DistroName(name)) {
		return fmt.Errorf("%w: %q", ErrExists, name)
	}
	return nil
}

func (b *containerBackend) checkNameFree(ctx context.Context, name string) error {
	_, found, err := b.inspect(ctx, name)
	if err != nil {
		return err
	}
	if found {
		return fmt.Errorf("%w: the container tool already has a container named %q that backroom does not manage", ErrExists, name)
	}
	return nil
}
