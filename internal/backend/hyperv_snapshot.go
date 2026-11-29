package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/andrew-codes/backroom/internal/hyperv"
	"github.com/andrew-codes/backroom/internal/paths"
)

// Disk-level snapshots and branches of Hyper-V VMs (decision 0017): the disk
// is a differencing VHDX, frozen into the shared layer store by layers.go.
// Hyper-V checkpoints are not used: deleting one merges its differencing disk
// into its parent, which would change a disk a branch is built on.

func (b *hypervBackend) layers() layerStore {
	return layerStore{dir: paths.Layers(b.home), ext: ".vhdx", overlay: func(ctx context.Context, path, parent string) error {
		return b.ctl.NewDisk(ctx, hyperv.DiskSpec{Path: path, Parent: parent})
	}}
}

// requireOff refuses unless Hyper-V reports the VM as Off. A saved or paused
// VM holds memory that a changed disk would invalidate.
func (b *hypervBackend) requireOff(ctx context.Context, id string) error {
	state, err := b.hostState(ctx, id)
	if err != nil {
		return err
	}
	switch state {
	case "Off":
		return nil
	case "":
		return fmt.Errorf("vm %q is missing from Hyper-V; delete it with `backroom down` and run `backroom up` again", id)
	case hypervSaved:
		return savedErr(id)
	}
	return fmt.Errorf("%w: %q is %s and must be stopped first", ErrRunning, id, state)
}

// collectLayers removes layers no VM reaches any more; best effort, see
// qemuBackend.collectLayers.
func (b *hypervBackend) collectLayers() {
	entries, err := os.ReadDir(paths.VMs(b.home))
	if err != nil {
		return
	}
	var roots []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		rec, _, err := b.load(e.Name())
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return
		}
		roots = append(roots, rec.roots()...)
	}
	_, _ = b.layers().collect(roots, time.Now())
}

// Snapshot freezes the VM's disk under name. The VM must be off.
func (b *hypervBackend) Snapshot(ctx context.Context, id, name string) (Snapshot, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return Snapshot{}, err
	}
	if err := b.requireOff(ctx, id); err != nil {
		return Snapshot{}, err
	}
	b.collectLayers() // sweeps leaks of an earlier crash
	snap, err := b.layers().snapshot(ctx, &rec.diskChain, filepath.Join(dir, "disk.vhdx"), name, firstBoot{}, time.Now().UTC())
	if err != nil {
		return Snapshot{}, err
	}
	if err := b.save(dir, rec); err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

// Snapshots lists the VM's snapshots, oldest first.
func (b *hypervBackend) Snapshots(_ context.Context, id string) ([]Snapshot, error) {
	rec, _, err := b.load(id)
	if err != nil {
		return nil, err
	}
	return rec.list(), nil
}

// Restore resets the VM's disk to snapshot name. The VM must be off.
func (b *hypervBackend) Restore(ctx context.Context, id, name string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if err := b.requireOff(ctx, id); err != nil {
		return err
	}
	if _, err := b.layers().restore(ctx, &rec.diskChain, filepath.Join(dir, "disk.vhdx"), name); err != nil {
		return err
	}
	if err := b.save(dir, rec); err != nil {
		return err
	}
	b.collectLayers()
	return nil
}

// DeleteSnapshot forgets snapshot name and frees what only it held.
func (b *hypervBackend) DeleteSnapshot(_ context.Context, id, name string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if err := rec.remove(name); err != nil {
		return err
	}
	if err := b.save(dir, rec); err != nil {
		return err
	}
	b.collectLayers()
	return nil
}

// Clone branches the VM: it freezes the disk of id and creates the Hyper-V VM
// name with a differencing disk over the same frozen layer. The source must be
// off. The branch starts off.
func (b *hypervBackend) Clone(ctx context.Context, id, name string) (VM, error) {
	rec, dir, err := b.load(id)
	if err != nil {
		return VM{}, err
	}
	if !hypervNamePattern.MatchString(name) {
		return VM{}, fmt.Errorf("invalid vm name %q", name)
	}
	if err := b.requireOff(ctx, id); err != nil {
		return VM{}, err
	}
	states, err := b.ctl.VMStates(ctx)
	if err != nil {
		return VM{}, err
	}
	if _, taken := states[name]; taken {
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

	ls := b.layers()
	layer, err := ls.freeze(ctx, filepath.Join(dir, "disk.vhdx"), rec.Base)
	if err != nil {
		return VM{}, err
	}
	rec.Base = layer
	if err := b.save(dir, rec); err != nil {
		return VM{}, err
	}
	disk := filepath.Join(childDir, "disk.vhdx")
	if err := ls.replaceDisk(ctx, disk, layer); err != nil {
		return VM{}, err
	}
	spec := hyperv.VMSpec{
		Name: name, Dir: filepath.Join(childDir, "hv"), DiskPath: disk, CPUs: rec.CPUs,
		MemoryBytes: rec.MemoryMiB << 20, Switch: b.vmSwitch,
		Width: rec.Display.Width, Height: rec.Display.Height,
	}
	if err := b.ctl.CreateVM(ctx, spec); err != nil {
		return VM{}, fmt.Errorf("create vm: %w", err)
	}
	child := *rec
	child.ID, child.Created, child.State = name, time.Now().UTC(), StateCreated
	child.Snapshots = nil
	child.Ports = nil
	if err := b.save(childDir, &child); err != nil {
		_ = b.ctl.RemoveVM(context.WithoutCancel(ctx), name)
		return VM{}, err
	}
	ok = true
	return VM{ID: name, Name: name}, nil
}
