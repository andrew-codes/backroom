//go:build linux || darwin

package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Snapshots and branches of a firecracker VM copy its raw disk (decision
// 0022): Firecracker attaches a raw file, which has no overlay format to
// layer, so each snapshot is a file of its own, a reflink where the
// filesystem has them and a sparse copy elsewhere. A snapshot lives in
// <vm>/snapshots/<name>/disk.img, so deleting the VM deletes its snapshots.

func (b *firecrackerBackend) snapshotDisk(dir, name string) string {
	return filepath.Join(dir, "snapshots", name, "disk.img")
}

func (rec *fcRecord) find(name string) (int, bool) {
	for i, s := range rec.Snapshots {
		if s.Name == name {
			return i, true
		}
	}
	return 0, false
}

// requireStopped refuses with ErrRunning while firecracker runs the VM.
func (b *firecrackerBackend) requireStopped(id, dir string) error {
	if _, running := b.livePID(dir); running {
		return fmt.Errorf("%w: %q must be stopped first", ErrRunning, id)
	}
	return nil
}

// hasDisk reports whether the VM has a disk; an initramfs-only guest has
// none, and a snapshot of it holds only its first-boot state.
func hasDisk(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "disk.img"))
	return err == nil
}

// Snapshot records the VM's current disk state under name.
func (b *firecrackerBackend) Snapshot(_ context.Context, id, name string) (Snapshot, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return Snapshot{}, err
	}
	if err := b.requireStopped(id, dir); err != nil {
		return Snapshot{}, err
	}
	if err := checkSnapshotName(name); err != nil {
		return Snapshot{}, err
	}
	if _, dup := rec.find(name); dup {
		return Snapshot{}, fmt.Errorf("%w: %q; delete it first or pick another name", ErrSnapshotExists, name)
	}
	snapDir := filepath.Dir(b.snapshotDisk(dir, name))
	if err := os.RemoveAll(snapDir); err != nil { // a leak of an earlier crash
		return Snapshot{}, err
	}
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		return Snapshot{}, err
	}
	if hasDisk(dir) {
		if err := cloneFile(filepath.Join(dir, "disk.img"), b.snapshotDisk(dir, name)); err != nil {
			_ = os.RemoveAll(snapDir)
			return Snapshot{}, fmt.Errorf("copy disk: %w", err)
		}
	}
	s := fcSnapshot{Name: name, Created: time.Now().UTC(), Provisioned: rec.Provisioned, Copied: rec.Copied}
	rec.Snapshots = append(rec.Snapshots, s)
	if err := b.save(dir, rec); err != nil {
		_ = os.RemoveAll(snapDir)
		return Snapshot{}, err
	}
	return Snapshot{ID: name, Name: name, Created: s.Created}, nil
}

// Snapshots lists the VM's snapshots, oldest first.
func (b *firecrackerBackend) Snapshots(_ context.Context, id string) ([]Snapshot, error) {
	rec, _, err := b.load(id)
	if err != nil {
		return nil, err
	}
	out := make([]Snapshot, len(rec.Snapshots))
	for i, s := range rec.Snapshots {
		out[i] = Snapshot{ID: s.Name, Name: s.Name, Created: s.Created}
	}
	return out, nil
}

// Restore returns the VM's disk to the named snapshot. The snapshot is kept.
func (b *firecrackerBackend) Restore(_ context.Context, id, name string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if err := b.requireStopped(id, dir); err != nil {
		return err
	}
	i, ok := rec.find(name)
	if !ok {
		return fmt.Errorf("%w: %q", ErrSnapshotNotFound, name)
	}
	s := rec.Snapshots[i]
	if _, err := os.Stat(b.snapshotDisk(dir, name)); err == nil {
		// cloneFile renames into place, so a failed copy keeps the old disk.
		if err := cloneFile(b.snapshotDisk(dir, name), filepath.Join(dir, "disk.img")); err != nil {
			return fmt.Errorf("restore disk: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	rec.Provisioned, rec.Copied = s.Provisioned, s.Copied
	return b.save(dir, rec)
}

// DeleteSnapshot removes a snapshot and the disk copy only it held.
func (b *firecrackerBackend) DeleteSnapshot(_ context.Context, id, name string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	i, ok := rec.find(name)
	if !ok {
		return fmt.Errorf("%w: %q", ErrSnapshotNotFound, name)
	}
	rec.Snapshots = append(rec.Snapshots[:i], rec.Snapshots[i+1:]...)
	if err := b.save(dir, rec); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Dir(b.snapshotDisk(dir, name)))
}

// Clone creates a new VM, name, from a copy of the disk of a stopped one. The
// two share nothing afterwards. It drops the port forwards, which the source
// holds on the host (decision 0017), and gets a subnet of its own.
func (b *firecrackerBackend) Clone(_ context.Context, id, name string) (VM, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return VM{}, err
	}
	if !vmIDPattern.MatchString(name) {
		return VM{}, fmt.Errorf("invalid vm name %q", name)
	}
	if err := b.requireStopped(id, dir); err != nil {
		return VM{}, err
	}
	childDir := b.vmDir(name)
	if len(filepath.Join(childDir, "vsock.sock")) > maxSocketPath {
		return VM{}, fmt.Errorf("state path %q is too long for unix sockets; set BACKROOM_HOME to a shorter directory", childDir)
	}
	if err := os.Mkdir(childDir, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return VM{}, fmt.Errorf("%w: %q", ErrExists, name)
		}
		return VM{}, err
	}
	ok := false
	netIndex := -1
	defer func() {
		if !ok {
			_ = os.RemoveAll(childDir)
			b.releaseNet(netIndex, name)
		}
	}()
	if hasDisk(dir) {
		if err := cloneFile(filepath.Join(dir, "disk.img"), filepath.Join(childDir, "disk.img")); err != nil {
			return VM{}, fmt.Errorf("copy disk: %w", err)
		}
	}
	child := *rec
	child.ID, child.Created, child.State = name, time.Now().UTC(), StateCreated
	child.Snapshots, child.Ports, child.NetIndex, child.BootMillis = nil, nil, nil, 0
	if rec.NetIndex != nil {
		if netIndex, err = b.allocNet(name); err != nil {
			return VM{}, err
		}
		child.NetIndex = &netIndex
	}
	if err := b.save(childDir, &child); err != nil {
		return VM{}, err
	}
	ok = true
	return VM{ID: name, Name: name}, nil
}
