package backend

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// Snapshots and branches of a container VM (decision 0017's contract) are
// images made with `container commit`: a snapshot is an image of the stopped
// container's filesystem, a restore builds the container again from it, and a
// clone builds a second container from a commit of the first. Only the
// filesystem is kept, never memory, like every other driver.

func containerSnapshotImage(id, name string) string {
	return containerRegistry + "/" + id + ":snap-" + name
}

// Snapshot commits the stopped container's filesystem under name.
func (b *containerBackend) Snapshot(ctx context.Context, id, name string) (Snapshot, error) {
	sp, err := b.store.load(id)
	if err != nil {
		return Snapshot{}, err
	}
	if !containerSnapRE.MatchString(name) {
		return Snapshot{}, fmt.Errorf("invalid snapshot name %q: use letters, digits, '.', '_' and '-'", name)
	}
	if slices.ContainsFunc(sp.Snapshots, func(s containerSnapshot) bool { return s.Name == name }) {
		return Snapshot{}, fmt.Errorf("%w: %q on %q", ErrSnapshotExists, name, id)
	}
	if err := b.requireStopped(ctx, id); err != nil {
		return Snapshot{}, err
	}
	ref := containerSnapshotImage(id, name)
	if _, err := b.run(ctx, "commit", id, ref); err != nil {
		return Snapshot{}, fmt.Errorf("snapshot %q: %w", name, err)
	}
	snap := containerSnapshot{Name: name, Image: ref, Created: b.now().UTC(), Started: sp.Started, Copied: sp.Copied, Provisioned: sp.Provisioned}
	sp.Snapshots = append(sp.Snapshots, snap)
	sp.Owned = append(sp.Owned, ref)
	if err := b.store.save(sp); err != nil {
		_, _ = b.run(context.WithoutCancel(ctx), "image", "delete", ref)
		return Snapshot{}, err
	}
	return Snapshot{ID: name, Name: name, Created: snap.Created}, nil
}

// Snapshots lists the VM's snapshots, oldest first.
func (b *containerBackend) Snapshots(_ context.Context, id string) ([]Snapshot, error) {
	sp, err := b.store.load(id)
	if err != nil {
		return nil, err
	}
	out := make([]Snapshot, 0, len(sp.Snapshots))
	for _, s := range sp.Snapshots {
		out = append(out, Snapshot{ID: s.Name, Name: s.Name, Created: s.Created})
	}
	return out, nil
}

func (sp containerSpec) snapshot(name string) (containerSnapshot, error) {
	for _, s := range sp.Snapshots {
		if s.Name == name {
			return s, nil
		}
	}
	return containerSnapshot{}, fmt.Errorf("%w: %q on %q", ErrSnapshotNotFound, name, sp.ID)
}

// Restore builds the container again from the snapshot's image, which drops
// every write since. The snapshot is kept.
func (b *containerBackend) Restore(ctx context.Context, id, name string) error {
	sp, err := b.store.load(id)
	if err != nil {
		return err
	}
	snap, err := sp.snapshot(name)
	if err != nil {
		return err
	}
	if err := b.requireStopped(ctx, id); err != nil {
		return err
	}
	if _, found, err := b.inspect(ctx, id); err != nil {
		return err
	} else if found {
		if _, err := b.run(ctx, "delete", id); err != nil {
			return fmt.Errorf("restore %q: %w", name, err)
		}
	}
	if _, err := b.run(ctx, b.createArgs(id, snap.Image, sp.Flags, sp.Publish)...); err != nil {
		// The old container is gone; put an empty one back from the image it
		// had so the VM is not left without a container.
		_, _ = b.run(context.WithoutCancel(ctx), b.createArgs(id, sp.Current, sp.Flags, sp.Publish)...)
		return fmt.Errorf("restore %q: %w", name, err)
	}
	sp.Current, sp.Copied, sp.Provisioned = snap.Image, snap.Copied, snap.Provisioned
	sp.Started = snap.Started
	return b.store.save(sp)
}

// DeleteSnapshot removes the snapshot and its image.
func (b *containerBackend) DeleteSnapshot(ctx context.Context, id, name string) error {
	sp, err := b.store.load(id)
	if err != nil {
		return err
	}
	snap, err := sp.snapshot(name)
	if err != nil {
		return err
	}
	if _, err := b.run(ctx, "image", "delete", snap.Image); err != nil && !isContainerNotFound(err) {
		return fmt.Errorf("delete snapshot %q: %w", name, err)
	}
	sp.Snapshots = slices.DeleteFunc(sp.Snapshots, func(s containerSnapshot) bool { return s.Name == name })
	sp.Owned = slices.DeleteFunc(sp.Owned, func(ref string) bool { return ref == snap.Image })
	return b.store.save(sp)
}

// Clone creates a second VM, name, from a commit of the stopped source. The
// two then diverge; the clone keeps the source's definition (resources,
// mounts, ports, provision state) and its snapshots stay with the source.
func (b *containerBackend) Clone(ctx context.Context, id, name string) (VM, error) {
	src, err := b.store.load(id)
	if err != nil {
		return VM{}, err
	}
	if !validContainerName(name) {
		return VM{}, fmt.Errorf("invalid vm name %q for the container backend: use lower case letters, digits, '.', '_' and '-'", name)
	}
	if _, err := b.store.load(name); err == nil {
		return VM{}, fmt.Errorf("%w: %q", ErrExists, name)
	} else if !errors.Is(err, ErrNotFound) {
		return VM{}, err
	}
	if err := b.requireStopped(ctx, id); err != nil {
		return VM{}, err
	}
	if _, found, err := b.inspect(ctx, name); err != nil {
		return VM{}, err
	} else if found {
		return VM{}, fmt.Errorf("%w: the container tool already has a container named %q that backroom does not manage", ErrExists, name)
	}
	base := containerRegistry + "/" + name + ":base"
	if _, err := b.run(ctx, "commit", id, base); err != nil {
		return VM{}, fmt.Errorf("clone %q: %w", id, err)
	}
	if _, err := b.run(ctx, b.createArgs(name, base, src.Flags, nil)...); err != nil {
		_, _ = b.run(context.WithoutCancel(ctx), "image", "delete", base)
		return VM{}, fmt.Errorf("clone %q: %w", id, err)
	}
	dst := containerSpec{
		ID: name, Created: b.now().UTC(), Image: src.Image, Current: base, Flags: src.Flags,
		Exec: src.Exec, Provision: src.Provision, Copies: src.Copies,
		Started: src.Started, Copied: src.Copied, Provisioned: src.Provisioned, Owned: []string{base},
	}
	if err := b.store.save(dst); err != nil {
		_, _ = b.run(context.WithoutCancel(ctx), "delete", name)
		_, _ = b.run(context.WithoutCancel(ctx), "image", "delete", base)
		return VM{}, err
	}
	return VM{ID: name, Name: name}, nil
}
