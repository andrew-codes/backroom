package backend

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/savedstate"
)

var _ StateSaver = (*hypervBackend)(nil)

// hypervSaved is the state Hyper-V reports after Save-VM.
const hypervSaved = "Saved"

// hypervDriverName is what a hyperv saved state records as its driver.
const hypervDriverName = "hyperv"

// hypervSavedDir is the manifest directory of a VM. Hyper-V keeps the state
// itself with the VM; backroom only records what it depends on.
func (b *hypervBackend) savedDir(dir string) string { return filepath.Join(dir, "saved") }

// hypervSavedDeps are the files a Hyper-V guest's memory depends on: its
// differencing disk, the layer it sits on after a snapshot or branch, and the
// image's base disk. Hyper-V only checks that the VM's configuration is the
// same, not that the disk was left alone.
func (b *hypervBackend) hypervSavedDeps(rec *hypervRecord, dir string) ([]string, error) {
	names := []string{filepath.Join(dir, "disk.vhdx")}
	if rec.Base != "" {
		names = append(names, b.layers().file(rec.Base))
	}
	manifest, err := image.LoadManifest(rec.ImagePath)
	if err != nil {
		return nil, err
	}
	if manifest.Disk != "" {
		names = append(names, filepath.Join(rec.ImagePath, manifest.Disk))
	}
	return names, nil
}

// hypervMachineDigest identifies the machine Hyper-V holds the state of. The
// VM's own configuration cannot change after create, so this guards against a
// record that was edited or a VM recreated under the same name.
func (b *hypervBackend) hypervMachineDigest(rec *hypervRecord) (string, error) {
	return savedstate.Digest(struct {
		CPUs      int
		MemoryMiB uint64
		Switch    string
		Width     int
		Height    int
	}{rec.CPUs, rec.MemoryMiB, b.vmSwitch, rec.Display.Width, rec.Display.Height})
}

// SaveState writes the guest's memory to disk with Save-VM, which leaves the VM
// in Hyper-V's Saved state, removes the host side of its port forwards and
// records what the state depends on. A VM with shared folders cannot be saved:
// the guest mounted them with a throwaway password that backroom never keeps,
// so after a restore the mounts would be dead.
func (b *hypervBackend) SaveState(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	state, err := b.hostState(ctx, id)
	if err != nil {
		return err
	}
	switch state {
	case hypervSaved:
		return nil
	case "Running", hypervPaused:
	case "":
		return fmt.Errorf("vm %q is missing from Hyper-V; delete it with `backroom down` and run `backroom up` again", id)
	default:
		return fmt.Errorf("vm %q is not running", id)
	}
	if shares, _ := rec.shares(); len(shares) > 0 {
		return fmt.Errorf("pause --save: %q has shared folders, which a hyperv guest mounts with a throwaway password that is not kept, so they would not work after a restore; use copy mode (a mount with a target and mode copy) or pause without --save: %w", id, ErrNotSupported)
	}
	digest, err := b.hypervMachineDigest(rec)
	if err != nil {
		return err
	}
	deps, err := b.hypervSavedDeps(rec, dir)
	if err != nil {
		return err
	}
	if err := b.ctl.SaveVM(ctx, id); err != nil {
		return fmt.Errorf("save vm to disk: %w", err)
	}
	// The VM is Off in all but name now; its guest cannot reach the forwards.
	var errs []error
	if err := b.teardown(ctx, rec); err != nil {
		errs = append(errs, err)
	}
	files, err := savedstate.Fingerprint("", deps)
	if err == nil {
		err = savedstate.Write(b.savedDir(dir), savedstate.Manifest{
			Driver: hypervDriverName, Created: time.Now().UTC(), Config: digest, Files: files,
		})
	}
	if err != nil {
		// Without a manifest nothing could vouch for the state, so discard it
		// rather than leave a Saved VM that cannot be started.
		_ = b.ctl.DiscardSavedState(context.WithoutCancel(ctx), id)
		return fmt.Errorf("%s was saved but the state could not be recorded, so it was discarded: %w", id, err)
	}
	rec.State = StateSaved
	if err := b.save(dir, rec); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// checkSaved refuses to start a Saved VM whose state backroom cannot vouch for:
// no manifest (Hyper-V's own Save-VM, or a manifest that was removed), or a
// disk, base image or machine that changed since.
func (b *hypervBackend) checkSaved(id string, rec *hypervRecord, dir string) error {
	m, ok, err := savedstate.Read(b.savedDir(dir))
	if err != nil {
		return fmt.Errorf("%w: %q: %w; run `backroom up --fresh %s` to discard it", ErrSavedStale, id, err, id)
	}
	if !ok {
		return staleErr(id, []string{"it was not saved by `backroom pause --save`, so backroom cannot tell that the disk is unchanged"})
	}
	digest, err := b.hypervMachineDigest(rec)
	if err != nil {
		return err
	}
	why, err := m.Verify(hypervDriverName, digest, dir)
	if err != nil {
		return err
	}
	if len(why) > 0 {
		return staleErr(id, why)
	}
	return nil
}

// restoreForwards makes the host side of the port forwards again after a VM was
// restored from saved state. The guest kept its address in memory, so it is the
// one it reports once its integration services answer.
func (b *hypervBackend) restoreForwards(ctx context.Context, rec *hypervRecord, id string) error {
	fwds := rec.forwards()
	if len(fwds) == 0 {
		return nil
	}
	guest, err := b.waitGuestAddr(ctx, id)
	if err != nil {
		return err
	}
	if err := b.ctl.Forward(ctx, guest, fwds); err != nil {
		return fmt.Errorf("forward ports: %w", err)
	}
	return nil
}
