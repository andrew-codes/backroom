package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/savedstate"
	"github.com/andrew-codes/backroom/internal/vzctl"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// vzDriverName is what a vz saved state records as its driver.
const vzDriverName = "vz"

// vzSavedDeps are the files a vz guest's memory depends on: its disk,
// firmware variables, auxiliary storage and identity, plus the Linux boot
// files. If any of them is written to after the state was saved, restoring the
// state would run the guest's old memory against a different disk.
func vzSavedDeps(sp vzstore.Spec) []string {
	names := []string{vzstore.DiskFile, vzstore.AuxFile, vzstore.EFIVarsFile, vzstore.HWModelFile, vzstore.MachineIDFile}
	for _, n := range []string{sp.Kernel, sp.Initrd} {
		if n != "" {
			names = append(names, n)
		}
	}
	return names
}

// vzMachineDigest identifies the machine the framework builds from sp. The
// framework refuses to restore a state into a differently configured machine,
// and this catches that before the host process is started. Port forwards are
// left out: the host process binds them on its own side and the guest does not
// see them.
func vzMachineDigest(sp vzstore.Spec) (string, error) {
	return savedstate.Digest(struct {
		CPUs                    uint
		Memory                  uint64
		Mounts                  []vzstore.Mount
		Network                 string
		Width, Height, PPI      int
		GuestOS, MAC            string
		Kernel, Initrd, Cmdline string
	}{sp.CPUs, sp.Memory, sp.Mounts, sp.Network, sp.Width, sp.Height, sp.PPI, sp.GuestOS, sp.MAC, sp.Kernel, sp.Initrd, sp.Cmdline})
}

func (v *vz) savedDir(id string) string { return vzstore.SavedPath(v.store.VMDir(id)) }

// SaveState pauses the guest, has the host process write its memory and device
// state to <vm>/saved/state and end, and records what that state depends on in
// the manifest. The manifest is written last, after the host process has
// exited and the disk is quiet, so a state without one is never used. A VM that
// is already saved is left alone.
func (v *vz) SaveState(ctx context.Context, id string) error {
	sp, err := v.load(id)
	if err != nil {
		return err
	}
	if !v.store.PIDAlive(id, v.sys.PIDAlive) {
		if savedstate.Has(v.savedDir(id)) {
			return nil
		}
		return fmt.Errorf("vm %q is not running; start it with `backroom up`", id)
	}
	dir := v.savedDir(id)
	if err := savedstate.Discard(dir); err != nil { // leftovers of an interrupted save
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	state := filepath.Join(dir, vzstore.SavedStateFile)
	resp, err := vzctl.CallWithin(filepath.Join(v.store.VMDir(id), vzstore.SockFile), vzctl.Request{Op: vzctl.OpSave, Path: state}, vzctl.SaveTimeout)
	if err == nil {
		err = resp.Err()
	}
	if err != nil {
		_ = savedstate.Discard(dir)
		return fmt.Errorf("save %s to disk: %w%s", sp.Name, err, vzSaveHint(err))
	}
	if err := v.waitGone(ctx, id); err != nil {
		_ = savedstate.Discard(dir)
		return err
	}
	if err := v.writeManifest(sp, dir); err != nil {
		_ = savedstate.Discard(dir)
		return fmt.Errorf("%s was stopped but its saved state could not be recorded, so it was discarded: %w", sp.Name, err)
	}
	return nil
}

func (v *vz) writeManifest(sp vzstore.Spec, dir string) error {
	digest, err := vzMachineDigest(sp)
	if err != nil {
		return err
	}
	files, err := savedstate.Fingerprint(v.store.VMDir(sp.ID), vzSavedDeps(sp))
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, vzstore.SavedStateFile)); err != nil {
		return err
	}
	return savedstate.Write(dir, savedstate.Manifest{
		Driver: vzDriverName, Created: time.Now().UTC(), Config: digest, Files: files, State: vzstore.SavedStateFile,
	})
}

// waitGone waits for the host process to exit after a save.
func (v *vz) waitGone(ctx context.Context, id string) error {
	deadline := time.Now().Add(v.timeouts.stop)
	for v.store.PIDAlive(id, v.sys.PIDAlive) {
		if time.Now().After(deadline) {
			return errors.New("timed out waiting for the host process to end after saving")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(v.timeouts.poll):
		}
	}
	return nil
}

// savedToRestore returns the saved state file Start should continue from, or ""
// to boot. A state that no longer matches the VM is ErrSavedStale and nothing
// is started: it is kept, not deleted, so the caller decides. A directory with
// no manifest is an interrupted save and is swept.
func (v *vz) savedToRestore(sp vzstore.Spec) (string, error) {
	dir := v.savedDir(sp.ID)
	m, ok, err := savedstate.Read(dir)
	if err != nil {
		return "", fmt.Errorf("%w: %q: %w; run `backroom up --fresh %s` to discard it", ErrSavedStale, sp.ID, err, sp.ID)
	}
	if !ok {
		return "", savedstate.Discard(dir)
	}
	digest, err := vzMachineDigest(sp)
	if err != nil {
		return "", err
	}
	why, err := m.Verify(vzDriverName, digest, v.store.VMDir(sp.ID))
	if err != nil {
		return "", err
	}
	if len(why) > 0 {
		return "", staleErr(sp.ID, why)
	}
	file := filepath.Join(dir, m.State)
	if fi, err := os.Stat(file); err != nil || !fi.Mode().IsRegular() {
		return "", staleErr(sp.ID, []string{"its state file is missing"})
	}
	return file, nil
}

// What the framework answers when it refuses to write or read a saved state.
//
// The key texts mean macOS withheld the Secure Enclave key the state is
// encrypted with, as it does while the screen is locked. The cause,
// errSecInteractionNotAllowed (-25308), reaches only the system log. Match the
// whole phrase: a folder that cannot be written also says "Permission denied",
// after "Creating the file failed", and a state that is damaged or from another
// machine says "invalid argument". The text is English on every Mac, because
// backroom-vzhost has no app bundle to localize for.
const (
	vzSaveKeyRefused    = "failed to save with error “permission denied”"
	vzRestoreRefused    = "failed to restore with error"
	vzRestoreKeyRefused = vzRestoreRefused + " “permission denied”"
)

const vzUnlockScreen = "\nThis Mac's screen must be unlocked: macOS withholds the key to a saved state while the screen is locked. "

// vzSaveHint is the advice after a failed save, or "" when the error says it all.
func vzSaveHint(err error) string {
	if !strings.Contains(err.Error(), vzSaveKeyRefused) {
		return ""
	}
	return vzUnlockScreen + "Unlock it, then save again. The VM was not stopped."
}

// vzRestoreHint is the advice after a failed start from saved state. A start
// can also fail before the framework reads the state, such as on a taken port,
// so only a refused state is put down to the screen or to another machine.
func vzRestoreHint(id, hostLog string) string {
	switch {
	case strings.Contains(hostLog, vzRestoreKeyRefused):
		return vzUnlockScreen + fmt.Sprintf("Unlock it, then run `backroom resume %s`. The saved state is kept; `backroom up --fresh %s` discards it and boots from the disk.", id, id)
	case strings.Contains(hostLog, vzRestoreRefused):
		return "\nThe saved state may come from another macOS version or machine setup." + restoreHint(id)
	default:
		return restoreHint(id)
	}
}
