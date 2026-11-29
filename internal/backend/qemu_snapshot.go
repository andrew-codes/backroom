//go:build linux || darwin

package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/paths"
	"github.com/andrew-codes/backroom/internal/qemu"
	"github.com/andrew-codes/backroom/internal/savedstate"
)

// Disk-level snapshots and branches of qemu VMs (decision 0017): the disk is a
// qcow2 overlay, frozen into the shared layer store by layers.go.

func (b *qemuBackend) layers() layerStore {
	return layerStore{dir: paths.Layers(b.home), ext: ".qcow2", overlay: qemuOverlay}
}

// qemuOverlay creates an empty qcow2 at path backed by the qcow2 at parent. It
// takes the parent's size, so a branch has the same disk as its source.
func qemuOverlay(ctx context.Context, path, parent string) error {
	qemuImg, err := exec.LookPath("qemu-img")
	if err != nil {
		return errors.New("qemu-img not found on PATH; install QEMU (for example the qemu-utils package)")
	}
	out, err := exec.CommandContext(ctx, qemuImg, "create", "-f", "qcow2", "-b", parent, "-F", "qcow2", path).CombinedOutput() //nolint:gosec // fixed binary, paths built by the driver
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// requireStopped refuses with ErrRunning while qemu runs the VM.
func (b *qemuBackend) requireStopped(id, dir string) error {
	if _, running := b.livePID(dir); running {
		return fmt.Errorf("%w: %q must be stopped first", ErrRunning, id)
	}
	if savedstate.Has(b.savedDir(dir)) {
		return savedErr(id)
	}
	return nil
}

// collectLayers removes layers no VM reaches any more. It is best effort: a
// layer that stays is only wasted space, and the next call retries.
func (b *qemuBackend) collectLayers() {
	var roots []string
	entries, err := os.ReadDir(paths.VMs(b.home))
	if err != nil {
		return // without the VM list, every layer might be in use
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		rec, _, err := b.load(e.Name())
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return // an unreadable record may hold layers
		}
		roots = append(roots, rec.roots()...)
	}
	_, _ = b.layers().collect(roots, time.Now())
}

// firmwareState are the small per-VM files next to the disk that a guest's
// state depends on: UEFI variables and TPM state (arm64 and Windows guests). A
// snapshot keeps a copy of each so a restore rewinds them with the disk.
var firmwareState = []string{uefiVarsFile, tpmStateDir}

func snapshotFirmwareDir(dir, name string) string { return filepath.Join(dir, "snapshots", name) }

// Snapshot freezes the VM's disk under name. The VM must be stopped.
func (b *qemuBackend) Snapshot(ctx context.Context, id, name string) (Snapshot, error) {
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
	b.collectLayers() // sweeps leaks of an earlier crash
	// Firmware first: once the disk is frozen the record must be saved.
	fw := snapshotFirmwareDir(dir, name)
	if err := os.RemoveAll(fw); err != nil {
		return Snapshot{}, err
	}
	if err := os.MkdirAll(fw, 0o700); err != nil {
		return Snapshot{}, err
	}
	for _, f := range firmwareState {
		if err := copyTree(filepath.Join(dir, f), filepath.Join(fw, f)); err != nil {
			_ = os.RemoveAll(fw)
			return Snapshot{}, err
		}
	}
	snap, err := b.layers().snapshot(ctx, &rec.diskChain, filepath.Join(dir, "disk.qcow2"), name, firstBoot{rec.Provisioned, rec.Copied}, time.Now().UTC())
	if err != nil {
		_ = os.RemoveAll(fw)
		return Snapshot{}, err
	}
	if err := b.save(dir, rec); err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

// Snapshots lists the VM's snapshots, oldest first.
func (b *qemuBackend) Snapshots(_ context.Context, id string) ([]Snapshot, error) {
	rec, _, err := b.load(id)
	if err != nil {
		return nil, err
	}
	return rec.list(), nil
}

// Restore resets the VM's disk to snapshot name. The VM must be stopped.
func (b *qemuBackend) Restore(ctx context.Context, id, name string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	if err := b.requireStopped(id, dir); err != nil {
		return err
	}
	snap, err := b.layers().restore(ctx, &rec.diskChain, filepath.Join(dir, "disk.qcow2"), name)
	if err != nil {
		return err
	}
	rec.Provisioned, rec.Copied = snap.Provisioned, snap.Copied
	if err := b.save(dir, rec); err != nil {
		return err
	}
	fw := snapshotFirmwareDir(dir, name)
	for _, f := range firmwareState {
		if err := replaceTree(filepath.Join(fw, f), filepath.Join(dir, f)); err != nil {
			return err
		}
	}
	b.collectLayers()
	return nil
}

// DeleteSnapshot forgets snapshot name and frees what only it held.
func (b *qemuBackend) DeleteSnapshot(_ context.Context, id, name string) error {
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
	_ = os.RemoveAll(snapshotFirmwareDir(dir, name))
	b.collectLayers()
	return nil
}

// Clone branches the VM: it freezes the disk of id and creates the VM name over
// the same frozen layer, with its own copy of the guest's firmware and TPM
// state. The source must be stopped. The branch starts stopped.
func (b *qemuBackend) Clone(ctx context.Context, id, name string) (VM, error) {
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
	if len(filepath.Join(childDir, "agent.sock")) > maxSocketPath {
		return VM{}, fmt.Errorf("state path %q is too long for unix sockets; set BACKROOM_HOME to a shorter directory", childDir)
	}
	if _, _, err := b.load(name); err == nil {
		return VM{}, fmt.Errorf("%w: %q", ErrExists, name)
	} else if !errors.Is(err, ErrNotFound) {
		return VM{}, err
	}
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
	layer, err := ls.freeze(ctx, filepath.Join(dir, "disk.qcow2"), rec.Base)
	if err != nil {
		return VM{}, err
	}
	rec.Base = layer
	if err := b.save(dir, rec); err != nil {
		return VM{}, err
	}
	if err := ls.replaceDisk(ctx, filepath.Join(childDir, "disk.qcow2"), layer); err != nil {
		return VM{}, err
	}
	for _, f := range []string{uefiVarsFile, tpmStateDir} {
		if err := copyTree(filepath.Join(dir, f), filepath.Join(childDir, f)); err != nil {
			return VM{}, err
		}
	}
	child := *rec
	child.ID, child.Created, child.State = name, time.Now().UTC(), StateCreated
	child.Snapshots = nil
	child.Ports = nil
	if err := b.save(childDir, &child); err != nil {
		return VM{}, err
	}
	ok = true
	return VM{ID: name, Name: name}, nil
}

// copyTree copies the file or directory src to dst; a missing src is not an error.
func copyTree(src, dst string) error {
	fi, err := os.Stat(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return qemu.CopyFile(src, dst)
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyTree(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// replaceTree makes dst a copy of src, or removes dst when src does not exist
// (the file was not there when the snapshot was taken).
func replaceTree(src, dst string) error {
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		return os.RemoveAll(dst)
	}
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	return copyTree(src, dst)
}
