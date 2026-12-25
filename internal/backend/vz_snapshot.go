package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/savedstate"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// Disk-level snapshots and branches of vz VMs (decision 0017). The guest's
// mutable files are APFS clones (vzSys.Clone), which cost no space until
// either side writes. A snapshot is a directory of clones inside the VM
// directory, so deleting the VM deletes its snapshots; a branch is a second
// VM directory of clones.

const (
	vzSnapshotsDir = "snapshots"
	vzSnapshotMeta = "snapshot.json"
	vzTmpPrefix    = ".tmp-"
	vzRestoreExt   = ".restore"
)

// vzStateFiles are the files of a VM directory that the guest changes: the
// disk, the macOS auxiliary storage (NVRAM) and a Linux guest's UEFI variables.
var vzStateFiles = []string{vzstore.DiskFile, vzstore.AuxFile, vzstore.EFIVarsFile}

type vzSnapshotInfo struct {
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
}

func (v *vz) snapshotsDir(id string) string {
	return filepath.Join(v.store.VMDir(id), vzSnapshotsDir)
}

// requireStopped refuses with ErrRunning while the VM's host process lives.
func (v *vz) requireStopped(id string) error {
	if v.store.PIDAlive(id, v.sys.PIDAlive) {
		return fmt.Errorf("%w: %q must be stopped first", ErrRunning, id)
	}
	if savedstate.Has(vzstore.SavedPath(v.store.VMDir(id))) {
		return savedErr(id)
	}
	return nil
}

// sweepSnapshots removes the half-made snapshot directories an interrupted
// Snapshot left behind.
func (v *vz) sweepSnapshots(id string) {
	entries, err := os.ReadDir(v.snapshotsDir(id))
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), vzTmpPrefix) {
			_ = os.RemoveAll(filepath.Join(v.snapshotsDir(id), e.Name()))
		}
	}
}

// Snapshot clones the VM's disk state into snapshots/<name>. The VM must be stopped.
func (v *vz) Snapshot(_ context.Context, id, name string) (Snapshot, error) {
	if _, err := v.load(id); err != nil {
		return Snapshot{}, err
	}
	if err := checkSnapshotName(name); err != nil {
		return Snapshot{}, err
	}
	if err := v.requireStopped(id); err != nil {
		return Snapshot{}, err
	}
	v.sweepSnapshots(id)
	final := filepath.Join(v.snapshotsDir(id), name)
	if _, err := os.Stat(final); err == nil {
		return Snapshot{}, fmt.Errorf("%w: %q; delete it first or pick another name", ErrSnapshotExists, name)
	}
	tmp := filepath.Join(v.snapshotsDir(id), vzTmpPrefix+name)
	if err := os.RemoveAll(tmp); err != nil {
		return Snapshot{}, err
	}
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return Snapshot{}, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(tmp)
		}
	}()
	for _, f := range vzStateFiles {
		src := filepath.Join(v.store.VMDir(id), f)
		if !fileExists(src) {
			continue
		}
		if err := v.sys.Clone(src, filepath.Join(tmp, f)); err != nil {
			return Snapshot{}, fmt.Errorf("clone %s: %w", f, err)
		}
	}
	meta := vzSnapshotInfo{Name: name, Created: time.Now().UTC()}
	if err := vzstore.WriteJSON(filepath.Join(tmp, vzSnapshotMeta), meta); err != nil {
		return Snapshot{}, err
	}
	if err := os.Rename(tmp, final); err != nil {
		return Snapshot{}, err
	}
	ok = true
	return Snapshot{ID: name, Name: name, Created: meta.Created}, nil
}

// Snapshots lists the VM's snapshots, oldest first.
func (v *vz) Snapshots(_ context.Context, id string) ([]Snapshot, error) {
	if _, err := v.load(id); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(v.snapshotsDir(id))
	if errors.Is(err, os.ErrNotExist) {
		return []Snapshot{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Snapshot{}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), vzTmpPrefix) {
			continue
		}
		var m vzSnapshotInfo
		if err := vzstore.ReadJSON(filepath.Join(v.snapshotsDir(id), e.Name(), vzSnapshotMeta), &m); err != nil {
			continue // not a snapshot of ours
		}
		out = append(out, Snapshot{ID: e.Name(), Name: e.Name(), Created: m.Created})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Created.Equal(out[j].Created) {
			return out[i].Created.Before(out[j].Created)
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (v *vz) snapshotDir(id, name string) (string, error) {
	if err := checkSnapshotName(name); err != nil {
		return "", err
	}
	dir := filepath.Join(v.snapshotsDir(id), name)
	if !fileExists(filepath.Join(dir, vzSnapshotMeta)) {
		return "", fmt.Errorf("%w: %q", ErrSnapshotNotFound, name)
	}
	return dir, nil
}

// Restore puts the VM's disk state back to snapshot name. The VM must be
// stopped. Every snapshot file is cloned next to its target first and only
// then moved into place, so a failure leaves the VM as it was.
func (v *vz) Restore(_ context.Context, id, name string) error {
	if _, err := v.load(id); err != nil {
		return err
	}
	if err := v.requireStopped(id); err != nil {
		return err
	}
	snap, err := v.snapshotDir(id, name)
	if err != nil {
		return err
	}
	vm := v.store.VMDir(id)
	var staged, stale []string
	cleanup := func() {
		for _, f := range staged {
			_ = os.Remove(filepath.Join(vm, f+vzRestoreExt))
		}
	}
	for _, f := range vzStateFiles {
		src := filepath.Join(snap, f)
		if !fileExists(src) {
			stale = append(stale, f)
			continue
		}
		dst := filepath.Join(vm, f+vzRestoreExt)
		_ = os.Remove(dst)
		if err := v.sys.Clone(src, dst); err != nil {
			cleanup()
			return fmt.Errorf("clone %s: %w", f, err)
		}
		staged = append(staged, f)
	}
	for _, f := range staged {
		if err := os.Rename(filepath.Join(vm, f+vzRestoreExt), filepath.Join(vm, f)); err != nil {
			cleanup()
			return err
		}
	}
	// A file the snapshot lacks did not exist then (a Linux guest's UEFI
	// variables before its first boot), so the guest starts without it again.
	for _, f := range stale {
		if err := os.Remove(filepath.Join(vm, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// DeleteSnapshot removes snapshot name and its clones.
func (v *vz) DeleteSnapshot(_ context.Context, id, name string) error {
	if _, err := v.load(id); err != nil {
		return err
	}
	dir, err := v.snapshotDir(id, name)
	if err != nil {
		return err
	}
	v.sweepSnapshots(id)
	return os.RemoveAll(dir)
}

// Clone branches the VM: the new VM name gets APFS clones of the disk state and
// boot files of id, the hardware model, and for a macOS guest a fresh machine
// identifier. The source must be stopped. Snapshots are not carried over, and
// neither is what only one running VM can hold: the source's port forwards,
// which the host process binds, and its MAC address, which decides the address
// the NAT network leases to the guest.
func (v *vz) Clone(ctx context.Context, id, name string) (VM, error) {
	sp, err := v.load(id)
	if err != nil {
		return VM{}, err
	}
	newID, err := v.id(name)
	if err != nil {
		return VM{}, err
	}
	if err := v.requireStopped(id); err != nil {
		return VM{}, err
	}
	if _, err := v.store.LoadSpec(newID); err == nil {
		return VM{}, fmt.Errorf("%w: %q; remove it with `backroom down %s`", ErrExists, newID, newID)
	}
	dir, done, err := v.newVMDir(newID)
	if err != nil {
		return VM{}, err
	}
	ok := false
	defer func() { done(ok) }()

	src := v.store.VMDir(id)
	for _, f := range append(append([]string{}, vzStateFiles...), vzstore.KernelFile, vzstore.InitrdFile) {
		if !fileExists(filepath.Join(src, f)) {
			continue
		}
		if err := v.sys.Clone(filepath.Join(src, f), filepath.Join(dir, f)); err != nil {
			return VM{}, fmt.Errorf("clone %s: %w", f, err)
		}
	}
	if fileExists(filepath.Join(src, vzstore.HWModelFile)) {
		if err := copyFile(filepath.Join(src, vzstore.HWModelFile), filepath.Join(dir, vzstore.HWModelFile)); err != nil {
			return VM{}, err
		}
	}
	if !sp.Linux() {
		host, err := v.sys.HostBinary()
		if err != nil {
			return VM{}, err
		}
		if _, err := v.sys.Run(ctx, host, []string{"newid", "--out", filepath.Join(dir, vzstore.MachineIDFile)}, nil); err != nil {
			return VM{}, fmt.Errorf("new machine identifier: %w", err)
		}
	}
	mac, err := newMAC()
	if err != nil {
		return VM{}, err
	}
	sp.ID, sp.Name, sp.MAC, sp.Ports = newID, name, mac, nil
	if err := vzstore.WriteJSON(filepath.Join(dir, vzstore.SpecFile), sp); err != nil {
		return VM{}, err
	}
	ok = true
	return VM{ID: newID, Name: name}, nil
}
