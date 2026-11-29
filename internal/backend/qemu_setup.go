//go:build linux || darwin

package backend

import (
	"context"
	"fmt"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/qemu"
)

// setup does what the definition asks for once the guest agent answers: mount
// the shares on every boot, then run the provision steps on the first boot
// only. Steps run in order and the first failure ends the run and fails Start,
// which stops the VM. The next Start runs every step again from the first, so
// steps should be safe to repeat.
func (b *qemuBackend) setup(ctx context.Context, rec *vmRecord, dir string, client agent.Client) error {
	for i, mt := range rec.Mounts {
		if mt.isCopy() {
			continue
		}
		opts := "trans=virtio,version=9p2000.L,msize=524288"
		if err := client.Mount(ctx, qemu.ShareTag(i), mt.Target, "9p", opts, mt.ReadOnly); err != nil {
			return fmt.Errorf("mount %s on %s: %w", mt.Source, mt.Target, err)
		}
	}
	if err := b.copyMounts(ctx, rec, dir, client); err != nil {
		return err
	}
	if rec.Provisioned || len(rec.Provision) == 0 {
		return nil
	}
	manifest, err := image.LoadManifest(rec.ImagePath)
	if err != nil {
		return err
	}
	if err := runProvision(ctx, client, manifest.GuestOS(), rec.Provision); err != nil {
		return err
	}
	rec.Provisioned = true
	return b.save(dir, rec)
}

// copyMounts copies each copy-mode mount into the guest on the first boot
// only, before the provision steps so they can use the files. The tree lands
// in the target directory, merged with whatever the image has there. A failure
// fails Start; nothing is recorded, so the next Start copies again.
func (b *qemuBackend) copyMounts(ctx context.Context, rec *vmRecord, dir string, client agent.Client) error {
	if rec.Copied {
		return nil
	}
	var guestOS string
	copied := false
	for _, mt := range rec.Mounts {
		if !mt.isCopy() {
			continue
		}
		if !copied {
			manifest, err := image.LoadManifest(rec.ImagePath)
			if err != nil {
				return err
			}
			guestOS = manifest.GuestOS()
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
