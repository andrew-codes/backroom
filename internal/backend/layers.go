package backend

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Disk-level snapshots and branches for drivers whose disk is a backing-file
// overlay: qcow2 on qemu, differencing VHDX on Hyper-V (decision 0016).
//
// A VM's active disk <vm>/disk.<ext> is always a thin overlay. To snapshot or
// branch, the overlay is frozen: renamed into the shared layer store as an
// immutable, read-only layer, and a fresh empty overlay is created in its
// place with the layer as its backing file. A snapshot is a name for a layer;
// a branch is a second overlay over the same layer. Nothing is copied, so both
// cost one empty file, and neither VM can write to what the other sees.
//
// Layers are shared between VMs, so deleting a VM or a snapshot never breaks
// another VM. A layer file is deleted by collect once no VM reaches it through
// its snapshots, its active overlay or the backing chain of either.

// layerGrace keeps collect away from layer files young enough to belong to a
// snapshot or branch that has not saved its record yet.
const layerGrace = 10 * time.Minute

var snapshotNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

func checkSnapshotName(name string) error {
	if !snapshotNamePattern.MatchString(name) {
		return fmt.Errorf("invalid snapshot name %q: use letters, digits, '.', '_' and '-', starting with a letter or digit, at most 63 characters", name)
	}
	return nil
}

// snapshotRec is one snapshot in a VM record.
type snapshotRec struct {
	Name    string    `json:"name"`
	Layer   string    `json:"layer"`
	Created time.Time `json:"created"`
	// Provisioned and Copied are the VM's first-boot state at the time (the
	// provision steps ran, the copy mounts were made), restored with the disk.
	Provisioned bool `json:"provisioned,omitempty"`
	Copied      bool `json:"copied,omitempty"`
}

// diskChain is the layer state of one VM; drivers embed it in their record.
type diskChain struct {
	// Base is the layer the active overlay sits on; empty means the image's disk.
	Base      string        `json:"base_layer,omitempty"`
	Snapshots []snapshotRec `json:"snapshots,omitempty"`
}

func (c *diskChain) find(name string) (int, bool) {
	for i, s := range c.Snapshots {
		if s.Name == name {
			return i, true
		}
	}
	return 0, false
}

// roots are the layers this VM keeps alive.
func (c *diskChain) roots() []string {
	out := []string{}
	if c.Base != "" {
		out = append(out, c.Base)
	}
	for _, s := range c.Snapshots {
		out = append(out, s.Layer)
	}
	return out
}

func (c *diskChain) list() []Snapshot {
	out := make([]Snapshot, 0, len(c.Snapshots))
	for _, s := range c.Snapshots {
		out = append(out, Snapshot{ID: s.Name, Name: s.Name, Created: s.Created})
	}
	return out
}

// layerStore is the shared directory of frozen layers.
type layerStore struct {
	dir string // <home>/layers
	ext string // ".qcow2" or ".vhdx"
	// overlay creates an empty overlay at path whose backing file is parent.
	overlay func(ctx context.Context, path, parent string) error
}

type layerMeta struct {
	// Parent is the layer this one sits on; empty means the image's disk.
	Parent string `json:"parent,omitempty"`
}

func (s layerStore) file(id string) string { return filepath.Join(s.dir, id+s.ext) }
func (s layerStore) meta(id string) string { return filepath.Join(s.dir, id+".json") }

func newLayerID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "l" + hex.EncodeToString(b[:]), nil
}

// freeze turns the active overlay at disk, which sits on parent, into a new
// immutable layer and puts an empty overlay on top at the same path. The disk
// is hard-linked into the store first and only replaced once the new overlay
// exists, so on error it is untouched.
func (s layerStore) freeze(ctx context.Context, disk, parent string) (string, error) {
	id, err := newLayerID()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", err
	}
	layer := s.file(id)
	if err := os.Link(disk, layer); err != nil {
		return "", fmt.Errorf("freeze disk: %w", err)
	}
	undo := func() {
		_ = os.Remove(s.meta(id))
		_ = os.Remove(layer)
	}
	// The file keeps the disk's old modification time; collect measures its
	// grace period from now.
	now := time.Now()
	_ = os.Chtimes(layer, now, now)
	if err := writeLayerJSON(s.meta(id), layerMeta{Parent: parent}); err != nil {
		undo()
		return "", err
	}
	if err := s.replaceDisk(ctx, disk, id); err != nil {
		undo()
		return "", err
	}
	// Read-only is defence in depth: nothing opens a layer for writing.
	_ = os.Chmod(layer, 0o400)
	return id, nil
}

// replaceDisk atomically makes disk a fresh empty overlay on layer id.
func (s layerStore) replaceDisk(ctx context.Context, disk, id string) error {
	// Hyper-V insists on the .vhdx extension, so the suffix goes before it.
	tmp := strings.TrimSuffix(disk, s.ext) + ".new" + s.ext
	_ = os.Remove(tmp)
	if err := s.overlay(ctx, tmp, s.file(id)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("create overlay: %w", err)
	}
	if err := os.Rename(tmp, disk); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func writeLayerJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func (s layerStore) parentOf(id string) (string, error) {
	data, err := os.ReadFile(s.meta(id)) //nolint:gosec // id comes from a VM record
	if err != nil {
		return "", fmt.Errorf("layer %s: %w", id, err)
	}
	var m layerMeta
	if err := json.Unmarshal(data, &m); err != nil {
		return "", fmt.Errorf("layer %s: %w", id, err)
	}
	return m.Parent, nil
}

// firstBoot is the first-boot progress a driver keeps in its record and that
// belongs to the disk: a snapshot saves it and a restore sets it back.
type firstBoot struct{ Provisioned, Copied bool }

// snapshot records the current disk of the VM as snapshot name.
func (s layerStore) snapshot(ctx context.Context, c *diskChain, disk, name string, first firstBoot, now time.Time) (Snapshot, error) {
	if err := checkSnapshotName(name); err != nil {
		return Snapshot{}, err
	}
	if _, ok := c.find(name); ok {
		return Snapshot{}, fmt.Errorf("%w: %q; delete it first or pick another name", ErrSnapshotExists, name)
	}
	id, err := s.freeze(ctx, disk, c.Base)
	if err != nil {
		return Snapshot{}, err
	}
	c.Base = id
	c.Snapshots = append(c.Snapshots, snapshotRec{Name: name, Layer: id, Created: now, Provisioned: first.Provisioned, Copied: first.Copied})
	return Snapshot{ID: name, Name: name, Created: now}, nil
}

// restore points the VM at a fresh overlay on snapshot name and returns it.
func (s layerStore) restore(ctx context.Context, c *diskChain, disk, name string) (snapshotRec, error) {
	i, ok := c.find(name)
	if !ok {
		return snapshotRec{}, fmt.Errorf("%w: %q", ErrSnapshotNotFound, name)
	}
	rec := c.Snapshots[i]
	if _, err := os.Stat(s.file(rec.Layer)); err != nil {
		return snapshotRec{}, fmt.Errorf("snapshot %q: its layer is missing: %w", name, err)
	}
	if err := s.replaceDisk(ctx, disk, rec.Layer); err != nil {
		return snapshotRec{}, err
	}
	c.Base = rec.Layer
	return rec, nil
}

// remove drops snapshot name from the record; the layer is left to collect.
func (c *diskChain) remove(name string) error {
	i, ok := c.find(name)
	if !ok {
		return fmt.Errorf("%w: %q", ErrSnapshotNotFound, name)
	}
	c.Snapshots = append(c.Snapshots[:i], c.Snapshots[i+1:]...)
	return nil
}

// collect deletes every layer that no root reaches and that is older than
// layerGrace. roots are the layers named by every VM of the driver. It does
// nothing, and reports why, if a live layer's metadata cannot be read, since
// then the chain below it is unknown. It returns the ids it removed.
func (s layerStore) collect(roots []string, now time.Time) ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	live := map[string]bool{}
	for _, r := range roots {
		for id := r; id != "" && !live[id]; {
			live[id] = true
			if id, err = s.parentOf(id); err != nil {
				return nil, fmt.Errorf("keeping all layers: %w", err)
			}
		}
	}
	var removed []string
	for _, e := range entries {
		name := e.Name()
		id := strings.TrimSuffix(strings.TrimSuffix(name, s.ext), ".json")
		if e.IsDir() || live[id] || !strings.HasPrefix(id, "l") || (name != id+s.ext && name != id+".json") {
			continue
		}
		if info, err := e.Info(); err != nil || now.Sub(info.ModTime()) < layerGrace {
			continue
		}
		path := filepath.Join(s.dir, name)
		_ = os.Chmod(path, 0o600)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		if name == id+s.ext {
			removed = append(removed, id)
		}
	}
	return removed, nil
}
