package backend

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/hyperv"
	"github.com/andrew-codes/backroom/internal/image"
)

// checkHyperVSetup rejects what the Hyper-V driver cannot do for this guest,
// so the mistake shows at create and not at the first boot.
func checkHyperVSetup(guestOS string, c config.Config) error {
	windows := guestOS == image.OSWindows
	for i, m := range c.Mounts {
		switch {
		case windows && m.Mode != config.MountCopy:
			return fmt.Errorf("mounts[%d]: a share mount needs a Linux guest on hyperv (it is mounted with cifs); use mode: copy", i)
		case windows && m.Owner != "":
			return fmt.Errorf("mounts[%d]: owner is not supported on a Windows guest", i)
		case !windows && config.IsWindowsPath(m.Target):
			return fmt.Errorf("mounts[%d]: target %q is a Windows path, but the guest is %s", i, m.Target, guestOS)
		}
	}
	for _, p := range c.Ports {
		if p.Protocol != "" && p.Protocol != "tcp" {
			return fmt.Errorf("port %s: hyperv forwards tcp only, not %s", p.Host, p.Protocol)
		}
	}
	return checkProvision(guestOS, c.Provision)
}

func (r *hypervRecord) shares() (out []hyperv.Share, idx []int) {
	for i, m := range r.Mounts {
		if !m.isCopy() {
			out = append(out, hyperv.Share{Name: hyperv.ShareName(r.ID, i), Path: m.Source, ReadOnly: m.ReadOnly})
			idx = append(idx, i)
		}
	}
	return out, idx
}

func (r *hypervRecord) forwards() []hyperv.Forward {
	var out []hyperv.Forward
	for _, p := range r.Ports {
		for _, f := range p.Forwards() {
			out = append(out, hyperv.Forward{Host: f.Host, Guest: f.Guest})
		}
	}
	return out
}

// waitGuestAddr polls until the guest reports an IPv4 address.
func (b *hypervBackend) waitGuestAddr(ctx context.Context, id string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, b.addrWait)
	defer cancel()
	for {
		addr, err := b.ctl.GuestAddr(ctx, id)
		if err != nil {
			return "", err
		}
		if addr != "" {
			return addr, nil
		}
		select {
		case <-ctx.Done():
			return "", errors.New("the guest reported no IPv4 address; the image needs the Hyper-V integration services (hv_kvp_daemon) and a DHCP client, and the VM a virtual switch")
		case <-time.After(b.statePoll):
		}
	}
}

func newSharePassword() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	// Hex is lower-case letters and digits only; the suffix adds an upper-case
	// letter and a symbol, so a host that enforces password complexity (the
	// Windows Server default) accepts it. No comma: it ends a mount option.
	return hex.EncodeToString(buf) + "-Aa", nil
}

// setup does what the definition asks for once the guest agent answers: share
// the host folders and mount them, forward the ports (all on every boot), then
// make the copy mounts and run the provision steps on the first boot only. The
// first failure ends it and fails Start, which stops the VM. The next Start
// repeats whatever was not recorded as done.
func (b *hypervBackend) setup(ctx context.Context, rec *hypervRecord, dir, id string) error {
	shares, idx := rec.shares()
	fwds := rec.forwards()
	client := b.agentClient(id)
	manifest, err := image.LoadManifest(rec.ImagePath)
	if err != nil {
		return err
	}
	if len(shares) > 0 || len(fwds) > 0 {
		guest, err := b.waitGuestAddr(ctx, id)
		if err != nil {
			return err
		}
		if err := b.shareAndMount(ctx, rec, client, guest, shares, idx); err != nil {
			return err
		}
		if err := b.ctl.Forward(ctx, guest, fwds); err != nil {
			return fmt.Errorf("forward ports: %w", err)
		}
	}
	if err := b.copyMounts(ctx, rec, dir, client, manifest.GuestOS()); err != nil {
		return err
	}
	if rec.Provisioned || len(rec.Provision) == 0 {
		return nil
	}
	for _, step := range rec.Provision {
		if err := runProvisionStep(ctx, client, manifest.GuestOS(), step); err != nil {
			return err
		}
	}
	rec.Provisioned = true
	return b.save(dir, rec)
}

// shareAndMount offers the host folders over SMB with a throwaway user and
// password (made here, never stored), then has the guest mount each one.
func (b *hypervBackend) shareAndMount(ctx context.Context, rec *hypervRecord, client agent.Client, guest string, shares []hyperv.Share, idx []int) error {
	if len(shares) == 0 {
		return nil
	}
	host, err := b.ctl.HostAddr(ctx, rec.ID)
	if err != nil {
		return fmt.Errorf("share host folders: %w", err)
	}
	pw, err := newSharePassword()
	if err != nil {
		return err
	}
	user := hyperv.ShareUser(rec.ID)
	spec := hyperv.ShareSpec{VM: rec.ID, User: user, Password: pw, GuestAddr: guest, Shares: shares}
	if err := b.ctl.Share(ctx, spec); err != nil {
		return fmt.Errorf("share host folders: %w", redact(err, pw))
	}
	for k, sh := range shares {
		mt := rec.Mounts[idx[k]]
		opts := fmt.Sprintf("vers=3.0,ip=%s,username=%s,password=%s", host, user, pw)
		if err := client.Mount(ctx, "//"+host+"/"+sh.Name, mt.Target, "cifs", opts, mt.ReadOnly); err != nil {
			return fmt.Errorf("mount %s on %s: %w", mt.Source, mt.Target, redact(err, pw))
		}
	}
	return nil
}

func redact(err error, secret string) error {
	return errors.New(strings.ReplaceAll(err.Error(), secret, "***"))
}

// copyMounts copies each copy-mode mount into the guest on the first boot only,
// before the provision steps so they can use the files.
func (b *hypervBackend) copyMounts(ctx context.Context, rec *hypervRecord, dir string, client agent.Client, guestOS string) error {
	if rec.Copied {
		return nil
	}
	copied := false
	for _, mt := range rec.Mounts {
		if !mt.isCopy() {
			continue
		}
		copied = true
		if err := copyMount(ctx, client, guestOS, mt); err != nil {
			return fmt.Errorf("copy %s to %s: %w", mt.Source, mt.Target, err)
		}
	}
	if !copied {
		return nil
	}
	rec.Copied = true
	return b.save(dir, rec)
}

// teardown removes the host side of the shares and port forwards. It does
// nothing for a VM that has neither.
func (b *hypervBackend) teardown(ctx context.Context, rec *hypervRecord) error {
	var errs []error
	if shares, _ := rec.shares(); len(shares) > 0 {
		paths := make([]string, len(shares))
		for i, s := range shares {
			paths[i] = s.Path
		}
		if err := b.ctl.Unshare(ctx, rec.ID, paths); err != nil {
			errs = append(errs, fmt.Errorf("remove shares: %w", err))
		}
	}
	if fwds := rec.forwards(); len(fwds) > 0 {
		if err := b.ctl.Unforward(ctx, fwds); err != nil {
			errs = append(errs, fmt.Errorf("remove port forwards: %w", err))
		}
	}
	return errors.Join(errs...)
}
