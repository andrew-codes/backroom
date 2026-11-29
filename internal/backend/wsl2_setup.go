package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/andrew-codes/backroom/internal/hyperv"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/wsl"
)

// proxied are the port forwards that need a host port proxy. A forward whose
// host and guest ports are equal needs nothing: WSL 2 already makes a port the
// guest listens on reachable at localhost on the host.
func (r *wsl2Record) proxied() []hyperv.Forward {
	var out []hyperv.Forward
	for _, p := range r.Ports {
		for _, f := range p.Forwards() {
			if f.Host != f.Guest {
				out = append(out, hyperv.Forward{Host: f.Host, Guest: f.Guest})
			}
		}
	}
	return out
}

// setup does what the definition asks for once the distro runs: bind-mount the
// host folders and forward the ports (both on every boot), then make the copy
// mounts and run the provision steps on the first boot only. The first failure
// ends it and fails Start, which stops the distro. The next Start repeats what
// was not recorded as done.
func (b *wsl2Backend) setup(ctx context.Context, rec *wsl2Record, dir string) error {
	g := b.guest(rec.ID)
	if err := b.bindShares(ctx, rec, g); err != nil {
		return err
	}
	if fwds := rec.proxied(); len(fwds) > 0 {
		addr, err := b.ctl.GuestAddr(ctx, wsl.DistroName(rec.ID))
		if err != nil {
			return fmt.Errorf("forward ports: %w", err)
		}
		if addr == "" {
			return errors.New("forward ports: the distro reported no IPv4 address; the wsl2 driver needs WSL's NAT networking (networkingMode=nat in .wslconfig)")
		}
		if err := b.ports.Forward(ctx, addr, fwds); err != nil {
			return fmt.Errorf("forward ports: %w (host port proxies need an elevated shell)", err)
		}
	}
	if err := b.copyMounts(ctx, rec, dir, g); err != nil {
		return err
	}
	if rec.Provisioned || len(rec.Provision) == 0 {
		return nil
	}
	if err := runProvision(ctx, g, image.OSLinux, rec.Provision); err != nil {
		return err
	}
	rec.Provisioned = true
	return b.save(dir, rec)
}

// bindShares makes each share mount visible in the guest: the host folder is
// already there through WSL's own drive mounts (/mnt/c, ...), so the guest
// path is found with wslpath and bind-mounted on the target. The mounts end
// with the distro, so this runs on every boot.
func (b *wsl2Backend) bindShares(ctx context.Context, rec *wsl2Record, g *wsl2Guest) error {
	for _, mt := range rec.Mounts {
		if mt.isCopy() {
			continue
		}
		resp, err := g.Exec(ctx, []string{"wslpath", "-u", mt.Source}, nil, "", "")
		if err != nil {
			return err
		}
		src := strings.TrimSpace(string(resp.Stdout))
		if resp.ExitCode != 0 || src == "" {
			return fmt.Errorf("mount %s on %s: the guest cannot see that host folder (WSL mounts the Windows drives under /mnt; a UNC path or a disabled automount cannot be shared): %s", mt.Source, mt.Target, stepOutput(resp))
		}
		opts := "bind"
		if mt.ReadOnly {
			opts = "bind,ro"
		}
		const script = `mkdir -p "$2" && mount -o "$3" "$1" "$2"`
		if err := guestRun(ctx, g, []string{"/bin/sh", "-c", script, "sh", src, mt.Target, opts}); err != nil {
			return fmt.Errorf("mount %s on %s: %w", mt.Source, mt.Target, err)
		}
	}
	return nil
}

// copyMounts copies each copy-mode mount into the guest on the first boot only,
// before the provision steps so they can use the files.
func (b *wsl2Backend) copyMounts(ctx context.Context, rec *wsl2Record, dir string, g *wsl2Guest) error {
	if rec.Copied {
		return nil
	}
	copied := false
	for _, mt := range rec.Mounts {
		if !mt.isCopy() {
			continue
		}
		copied = true
		if err := copyMount(ctx, g, image.OSLinux, mt); err != nil {
			return fmt.Errorf("copy %s to %s: %w", mt.Source, mt.Target, err)
		}
	}
	if !copied {
		return nil
	}
	rec.Copied = true
	return b.save(dir, rec)
}

// teardown removes the host port proxies. It does nothing for a VM without any.
func (b *wsl2Backend) teardown(ctx context.Context, rec *wsl2Record) error {
	if fwds := rec.proxied(); len(fwds) > 0 {
		if err := b.ports.Unforward(ctx, fwds); err != nil {
			return fmt.Errorf("remove port forwards: %w", err)
		}
	}
	return nil
}
