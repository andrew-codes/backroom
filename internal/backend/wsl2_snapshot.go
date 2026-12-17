package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/andrew-codes/backroom/internal/wsl"
)

// Snapshots and branches of WSL 2 distros (decision 0028) are full copies:
// `wsl --export` writes the stopped distro's file system to a tar archive and
// `wsl --import` makes a distro from one. There is no copy-on-write, so each
// snapshot and each branch costs the size of the file system, and a snapshot
// holds disk contents only, like on every other driver.

func (b *wsl2Backend) snapshotFile(dir, name string) string {
	return filepath.Join(dir, "snapshots", name+".tar")
}

// requireOff refuses unless the distro is registered and not running.
func (b *wsl2Backend) requireOff(ctx context.Context, id string) error {
	registered, running, err := b.distroState(ctx, id)
	switch {
	case err != nil:
		return err
	case !registered:
		return fmt.Errorf(errWSL2Missing, id)
	case running:
		return fmt.Errorf("%w: %q is running and must be stopped first", ErrRunning, id)
	}
	return nil
}

// exportTo writes the distro to file, through a temporary name so a failed
// export leaves no partial archive.
func (b *wsl2Backend) exportTo(ctx context.Context, id, file string) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp := file + ".tmp"
	if err := b.ctl.Export(ctx, wsl.DistroName(id), tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, file)
}

// Snapshot exports the distro under name. The distro must be stopped.
func (b *wsl2Backend) Snapshot(ctx context.Context, id, name string) (Snapshot, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return Snapshot{}, err
	}
	if err := checkSnapshotName(name); err != nil {
		return Snapshot{}, err
	}
	if err := b.requireOff(ctx, id); err != nil {
		return Snapshot{}, err
	}
	if _, ok := rec.findSnapshot(name); ok {
		return Snapshot{}, fmt.Errorf("%w: %q", ErrSnapshotExists, name)
	}
	if err := b.exportTo(ctx, id, b.snapshotFile(dir, name)); err != nil {
		return Snapshot{}, err
	}
	s := wsl2Snapshot{Name: name, Created: time.Now().UTC(), Provisioned: rec.Provisioned, Copied: rec.Copied}
	rec.Snapshots = append(rec.Snapshots, s)
	if err := b.save(dir, rec); err != nil {
		_ = os.Remove(b.snapshotFile(dir, name))
		return Snapshot{}, err
	}
	return s.public(), nil
}

func (r *wsl2Record) findSnapshot(name string) (int, bool) {
	i := slices.IndexFunc(r.Snapshots, func(s wsl2Snapshot) bool { return s.Name == name })
	return i, i >= 0
}

func (s wsl2Snapshot) public() Snapshot {
	return Snapshot{ID: s.Name, Name: s.Name, Created: s.Created}
}

// Snapshots lists the VM's snapshots, oldest first.
func (b *wsl2Backend) Snapshots(_ context.Context, id string) ([]Snapshot, error) {
	rec, _, err := b.load(id)
	if err != nil {
		return nil, err
	}
	out := []Snapshot{}
	for _, s := range rec.Snapshots {
		out = append(out, s.public())
	}
	return out, nil
}

// Restore replaces the distro with the snapshot: it is unregistered and
// imported again from the archive, which is kept. The distro must be stopped.
// A distro that is already unregistered, such as after a failed import, is
// imported without the unregister step.
func (b *wsl2Backend) Restore(ctx context.Context, id, name string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	registered, running, err := b.distroState(ctx, id)
	if err != nil {
		return err
	}
	if running {
		return fmt.Errorf("%w: %q is running and must be stopped first", ErrRunning, id)
	}
	i, ok := rec.findSnapshot(name)
	if !ok {
		return fmt.Errorf("%w: %q", ErrSnapshotNotFound, name)
	}
	snap := rec.Snapshots[i]
	distro := wsl.DistroName(id)
	if registered {
		if err := b.ctl.Unregister(ctx, distro); err != nil {
			return err
		}
	}
	if err := b.importDistro(ctx, distro, filepath.Join(dir, "distro"), b.snapshotFile(dir, name)); err != nil {
		return fmt.Errorf("%w; the distro is gone, run restore again to import it", err)
	}
	rec.Provisioned, rec.Copied = snap.Provisioned, snap.Copied
	return b.save(dir, rec)
}

// DeleteSnapshot forgets snapshot name and deletes its archive.
func (b *wsl2Backend) DeleteSnapshot(_ context.Context, id, name string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	i, ok := rec.findSnapshot(name)
	if !ok {
		return fmt.Errorf("%w: %q", ErrSnapshotNotFound, name)
	}
	rec.Snapshots = slices.Delete(rec.Snapshots, i, i+1)
	if err := b.save(dir, rec); err != nil {
		return err
	}
	if err := os.Remove(b.snapshotFile(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Clone branches the VM: the source distro is exported and imported again as
// the distro name. The source must be stopped; the branch starts stopped.
func (b *wsl2Backend) Clone(ctx context.Context, id, name string) (VM, error) {
	rec, _, err := b.load(id)
	if err != nil {
		return VM{}, err
	}
	if !wsl2NamePattern.MatchString(name) {
		return VM{}, fmt.Errorf("invalid vm name %q", name)
	}
	if err := b.requireOff(ctx, id); err != nil {
		return VM{}, err
	}
	names, err := b.ctl.Names(ctx)
	if err != nil {
		return VM{}, err
	}
	distro := wsl.DistroName(name)
	if slices.Contains(names, distro) {
		return VM{}, fmt.Errorf("%w: %q", ErrExists, name)
	}
	childDir := b.vmDir(name)
	if err := os.Mkdir(childDir, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return VM{}, fmt.Errorf("%w: %q", ErrExists, name)
		}
		return VM{}, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(childDir)
		}
	}()
	tmp := filepath.Join(childDir, "branch.tar")
	if err := b.exportTo(ctx, id, tmp); err != nil {
		return VM{}, err
	}
	err = b.importDistro(ctx, distro, filepath.Join(childDir, "distro"), tmp)
	_ = os.Remove(tmp)
	if err != nil {
		return VM{}, err
	}
	child := *rec
	child.ID, child.Created, child.State = name, time.Now().UTC(), StateCreated
	child.Snapshots, child.Ports = nil, nil
	if err := b.save(childDir, &child); err != nil {
		_ = b.ctl.Unregister(context.WithoutCancel(ctx), distro)
		return VM{}, err
	}
	ok = true
	return VM{ID: name, Name: name}, nil
}
