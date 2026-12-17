package backend

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"path/filepath"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// What the definition asks for beyond the machine itself, on the vz driver:
// share mounts are virtio-fs devices the host process attaches; copy mounts and
// provision steps run through the guest agent on the first boot (vz.setup);
// port forwards are listeners in the host process (internal/portfwd) that reach
// the guest's NAT address. See agent-docs/decisions/0014-provision-shell-ports-mount-mode.md.

// guestMacOS is the guest OS name for a macOS guest. The shell table in
// provisionCommand treats every non-Windows guest alike.
const guestMacOS = "macos"

// checkVZDefinition rejects what the guest cannot do, at create, so the mistake
// shows before anything boots: the mounts error and the provision error, each
// nil when accepted. Copy mounts and provision steps need the guest agent; a
// macOS image built without one cannot honour them.
func checkVZDefinition(c config.Config, guestOS string, agentReady bool) (mounts, provision error) {
	provision = checkProvision(guestOS, c.Provision)
	if agentReady {
		return checkVZOwner(c.Mounts), provision
	}
	if provision == nil && len(c.Provision) > 0 {
		provision = fmt.Errorf("provision needs the guest agent, and image %s:%s has none; install it with scripts/vz/guest-install.sh (see docs/backends/macos.md)", c.Image.Name, orDefault(c.Image.Tag))
	}
	for i, m := range c.Mounts {
		if m.Mode == config.MountCopy {
			return fmt.Errorf("mounts[%d] has mode copy, which needs the guest agent, and image %s:%s has none; install it with scripts/vz/guest-install.sh (see docs/backends/macos.md)", i, c.Image.Name, orDefault(c.Image.Tag)), provision
		}
	}
	return nil, provision
}

// checkVZOwner rejects the owner of a copy mount. The first-boot copy (copyAll)
// never runs chown, so the files would keep the agent's account (decision 0053).
func checkVZOwner(mounts []config.Mount) error {
	for i, m := range mounts {
		if m.Owner != "" {
			return fmt.Errorf("mounts[%d]: %w: the vz driver cannot apply owner %q to a copy mount; run chown in a provision step", i, ErrNotSupported, m.Owner)
		}
	}
	return nil
}

// checkVZDisplay rejects a display section the vz driver cannot apply to this
// guest: a macOS guest takes a density, a Linux guest has none to set.
func checkVZDisplay(c config.Config, guestOS string) error {
	maxScale := 2
	if guestOS == image.OSLinux {
		maxScale = 1
	}
	return checkDisplay("the vz driver on a "+guestOS+" guest", c.Display, "", maxScale)
}

// applyVZDefinition records the definition's mounts, ports and provision steps
// in the VM spec: shares for the host process, copies and provision steps for
// the first boot, port forwards for the host process, and the MAC address that
// lets the host process find the guest on the NAT network.
func applyVZDefinition(sp *vzstore.Spec, c config.Config) error {
	if c.Display.HasSize() {
		sp.Width, sp.Height = c.Display.Width, c.Display.Height
	}
	if c.Display.Scale > 0 {
		sp.PPI = displayScalePPI * c.Display.Scale
	}
	for _, m := range c.Mounts {
		abs, err := m.ResolveSource()
		if err != nil {
			return err
		}
		if m.Mode == config.MountCopy {
			sp.Copies = append(sp.Copies, vzstore.Copy{Source: abs, Target: m.Target})
			continue
		}
		sp.Mounts = append(sp.Mounts, vzstore.Mount{Source: abs, ReadOnly: m.ReadOnly})
	}
	sp.Provision = c.Provision
	for _, f := range c.Forwards() {
		sp.Ports = append(sp.Ports, vzstore.Forward{Host: f.Host, Guest: f.Guest, Protocol: f.Protocol})
	}
	mac, err := newMAC()
	if err != nil {
		return err
	}
	sp.MAC = mac
	return nil
}

// newMAC returns a random unicast, locally administered MAC address.
func newMAC() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("mac address: %w", err)
	}
	b[0] = b[0]&^1 | 2
	return net.HardwareAddr(b).String(), nil
}

// setup does the first-boot work once the guest agent answers: copy the copy
// mounts into the guest, then run the provision steps, each part once. A
// failure fails Start, which stops the VM; nothing is recorded for the part
// that failed, so the next Start repeats it from its first step.
func (v *vz) setup(ctx context.Context, sp *vzstore.Spec) error {
	if (sp.Copied || len(sp.Copies) == 0) && (sp.Provisioned || len(sp.Provision) == 0) {
		return nil
	}
	client := v.agent(sp.ID)
	save := func() error { return vzstore.WriteJSON(filepath.Join(v.store.VMDir(sp.ID), vzstore.SpecFile), sp) }
	if !sp.Copied && len(sp.Copies) > 0 {
		if err := copyAll(ctx, client, vzGuestOS(*sp), sp.Copies); err != nil {
			return err
		}
		sp.Copied = true
		if err := save(); err != nil {
			return err
		}
	}
	if !sp.Provisioned && len(sp.Provision) > 0 {
		if err := runProvision(ctx, client, vzGuestOS(*sp), sp.Provision); err != nil {
			return err
		}
		sp.Provisioned = true
		return save()
	}
	return nil
}

// vzGuestOS is the guest OS name the shell table and copy code work with.
func vzGuestOS(sp vzstore.Spec) string {
	if sp.Linux() {
		return image.OSLinux
	}
	return guestMacOS
}

func copyAll(ctx context.Context, client agent.Client, guestOS string, copies []vzstore.Copy) error {
	for _, c := range copies {
		if err := copyToGuest(ctx, client, guestOS, c.Source, c.Target, ""); err != nil {
			return fmt.Errorf("copy %s to %s: %w", c.Source, c.Target, err)
		}
	}
	return nil
}
