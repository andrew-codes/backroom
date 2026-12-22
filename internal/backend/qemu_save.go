//go:build linux || darwin

package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/qemu"
	"github.com/andrew-codes/backroom/internal/savedstate"
)

var _ StateSaver = (*qemuBackend)(nil)

// qemuDriverName is what a qemu saved state records as its driver.
const qemuDriverName = "qemu"

// qemuSavedDir is the directory of a VM's saved state inside its VM directory.
const qemuSavedDir = "saved"

// qemuStateFile is the migration stream inside the saved-state directory.
const qemuStateFile = "state"

// Timeouts of a save and a restore. Variables so tests can shorten them.
var (
	// qemuMigrateTimeout bounds writing the guest's memory to the file.
	qemuMigrateTimeout = 10 * time.Minute
	// qemuRestoreTimeout bounds loading it again.
	qemuRestoreTimeout = 5 * time.Minute
	// qemuMigratePoll is how often the migration is polled.
	qemuMigratePoll = 100 * time.Millisecond
)

// The two ways QEMU writes a migration stream to a file. "file:" (QEMU 8.2 and
// later) needs no helper process; "exec:" runs cat and works on every version.
const (
	migrateFile = "file"
	migrateExec = "exec"
)

func (b *qemuBackend) savedDir(dir string) string { return filepath.Join(dir, qemuSavedDir) }

// migrateURI is the -incoming and migrate URI of method for the file path.
func migrateURI(method, path string, incoming bool) (string, error) {
	switch method {
	case migrateFile:
		return "file:" + path, nil
	case migrateExec:
		if strings.ContainsAny(path, "'\n\\") {
			return "", fmt.Errorf("the state path %q has a character that cannot be passed to cat safely", path)
		}
		if incoming {
			return "exec:cat < '" + path + "'", nil
		}
		return "exec:cat > '" + path + "'", nil
	}
	return "", fmt.Errorf("unknown migration method %q", method)
}

// qemuVersion returns the first line of `bin --version`. A var so tests can
// avoid running a real qemu.
var qemuVersion = runQEMUVersion

func runQEMUVersion(bin string) (string, error) {
	out, err := exec.Command(bin, "--version").Output() //nolint:gosec // the qemu binary found on PATH
	if err != nil {
		return "", fmt.Errorf("%s --version: %w", bin, err)
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return line, nil
}

// qemuSavedDeps are the files a qemu guest's memory depends on: its overlay
// disk, the image files it reads (the backing disk, a direct-boot kernel and
// initramfs), the UEFI variable store and the TPM state. If any is written to
// after the state was saved, the old memory would run against a different disk.
func qemuSavedDeps(rec *vmRecord, dir string, manifest *image.Manifest) []string {
	names := []string{"disk.qcow2", uefiVarsFile}
	if manifest.Disk != "" {
		names = append(names, filepath.Join(rec.ImagePath, manifest.Disk))
	}
	if manifest.Kernel != "" {
		names = append(names, filepath.Join(rec.ImagePath, manifest.Kernel))
	}
	if manifest.Initrd != "" {
		names = append(names, filepath.Join(rec.ImagePath, manifest.Initrd))
	}
	if ents, err := os.ReadDir(filepath.Join(dir, tpmStateDir)); err == nil {
		for _, e := range ents {
			names = append(names, filepath.Join(dir, tpmStateDir, e.Name()))
		}
	}
	return names
}

// qemuMachineDigest identifies the machine a saved state belongs to: the whole
// qemu command line (CPUs, memory, every device, accelerator, firmware) and the
// qemu version. QEMU refuses to load a stream into a different machine, and
// across versions a machine type may change layout, so either difference
// counts as a different machine.
//
// earlier is the digest an earlier backroom recorded for the same machine, or
// "" if it recorded the same one. Before decision 0071 a Windows amd64 guest
// ran with -rtc base=localtime. A state saved then still loads: QEMU takes the
// RTC's time from the stream, and the clock step after a restore sets the
// guest's time anyway, so only the recorded digest differs.
func (b *qemuBackend) qemuMachineDigest(ctx context.Context, id string, rec *vmRecord, dir string, manifest *image.Manifest, bin string) (digest, earlier string, err error) {
	m, err := b.buildMachine(ctx, id, rec, dir, manifest, bin, false)
	if err != nil {
		return "", "", err
	}
	ver, err := qemuVersion(bin)
	if err != nil {
		return "", "", err
	}
	args := m.Args()
	if digest, err = qemuArgsDigest(args, ver); err != nil {
		return "", "", err
	}
	if i := slices.Index(args, "-rtc"); i >= 0 && i+1 < len(args) && args[i+1] == "base=utc" && m.OS == qemu.OSWindows {
		old := slices.Clone(args)
		old[i+1] = "base=localtime"
		if earlier, err = qemuArgsDigest(old, ver); err != nil {
			return "", "", err
		}
	}
	return digest, earlier, nil
}

// qemuArgsDigest is the digest a saved state records for its machine. Its
// shape is part of every saved state on disk: changing it makes them stale.
func qemuArgsDigest(args []string, ver string) (string, error) {
	return savedstate.Digest(struct {
		Args    []string
		Version string
	}{args, ver})
}

// SaveState freezes the guest, has qemu write its memory and device state to
// <vm>/saved/state with a migration to a file, ends qemu and records what the
// state depends on in the manifest. The manifest is written last, after qemu
// has exited and the disk is quiet. If anything fails before qemu is told to
// quit, the guest is continued and keeps running.
func (b *qemuBackend) SaveState(ctx context.Context, id string) error {
	rec, dir, err := b.load(id)
	if err != nil {
		return err
	}
	pid, running := b.livePID(dir)
	if !running {
		if savedstate.Has(b.savedDir(dir)) {
			return nil
		}
		return b.notRunning(id, dir)
	}
	manifest, err := image.LoadManifest(rec.ImagePath)
	if err != nil {
		return err
	}
	bin, err := exec.LookPath(qemu.BinaryFor(manifest.Arch))
	if err != nil {
		return fmt.Errorf("%s not found on PATH", qemu.BinaryFor(manifest.Arch))
	}
	digest, _, err := b.qemuMachineDigest(ctx, id, rec, dir, manifest, bin)
	if err != nil {
		return err
	}
	saved := b.savedDir(dir)
	if err := savedstate.Discard(saved); err != nil { // leftovers of an interrupted save
		return err
	}
	if err := os.MkdirAll(saved, 0o700); err != nil {
		return err
	}
	state := filepath.Join(saved, qemuStateFile)

	q, err := qemu.DialQMP(ctx, filepath.Join(dir, "qmp.sock"))
	if err != nil {
		_ = savedstate.Discard(saved)
		return err
	}
	defer func() { _ = q.Close() }()
	method, err := b.migrateToFile(ctx, q, state, rec.State != StatePaused)
	if err != nil {
		_ = savedstate.Discard(saved)
		return fmt.Errorf("save %s to disk: %w%s", id, err, migrationBlockedHint(err))
	}
	// The stream is complete. From here the guest must not run again, so qemu
	// is ended rather than continued.
	_, _ = q.Execute("quit", nil) // the connection drops as qemu exits
	_ = q.Close()
	if !waitGone(pid, dir, qemuStopGrace) {
		killPID(pid)
		if !waitGone(pid, dir, 5*time.Second) {
			_ = savedstate.Discard(saved)
			return fmt.Errorf("vm %q: qemu process %d did not exit after saving", id, pid)
		}
	}
	b.stopSwtpm(dir)
	b.cleanRuntimeFiles(dir)

	files, err := savedstate.Fingerprint(dir, qemuSavedDeps(rec, dir, manifest))
	if err == nil {
		err = savedstate.Write(saved, savedstate.Manifest{
			Driver: qemuDriverName, Created: time.Now().UTC(), Config: digest, Files: files,
			State: qemuStateFile, Extra: map[string]string{"method": method},
		})
	}
	if err != nil {
		_ = savedstate.Discard(saved)
		return fmt.Errorf("%s was stopped but its saved state could not be recorded, so it was discarded: %w", id, err)
	}
	rec.State = StateStopped
	return b.save(dir, rec)
}

// migrationBlockedHint explains the one blocker people hit: a host folder the
// guest has mounted over virtio-9p, which QEMU cannot migrate.
func migrationBlockedHint(err error) string {
	if strings.Contains(err.Error(), "VirtFS") {
		return "\nA shared folder (a mount in share mode) that the guest has mounted blocks saving on qemu. Use a copy mode mount, or `backroom pause` without --save."
	}
	return ""
}

// migrateToFile pauses the guest (if it runs), writes its state to path and
// waits for the migration to finish. On failure it continues a guest it paused
// itself, so a failed save costs nothing. It returns the method that worked.
func (b *qemuBackend) migrateToFile(ctx context.Context, q *qemu.QMP, path string, resume bool) (string, error) {
	if _, err := q.Execute("stop", nil); err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		if resume {
			_, _ = q.Execute("cont", nil)
		}
		return "", err
	}
	var lastErr error
	for _, method := range []string{migrateFile, migrateExec} {
		uri, err := migrateURI(method, path, false)
		if err != nil {
			return fail(err)
		}
		if _, err := q.Execute("migrate", map[string]any{"uri": uri}); err != nil {
			lastErr = err
			if method == migrateFile && unknownProtocol(err) {
				continue // QEMU older than 8.2: fall back to exec:cat
			}
			return fail(err)
		}
		if err := waitMigration(ctx, q); err != nil {
			return fail(err)
		}
		return method, nil
	}
	return fail(lastErr)
}

// unknownProtocol reports whether err says QEMU does not know a migration URI scheme.
func unknownProtocol(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "unknown migration protocol") || strings.Contains(m, "unsupported protocol")
}

// waitMigration polls query-migrate until the migration completes, and turns a
// failure into an error carrying QEMU's own description.
func waitMigration(ctx context.Context, q *qemu.QMP) error {
	deadline := time.Now().Add(qemuMigrateTimeout)
	for {
		raw, err := q.Execute("query-migrate", nil)
		if err != nil {
			return err
		}
		var st struct {
			Status    string `json:"status"`
			ErrorDesc string `json:"error-desc"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			return fmt.Errorf("read the migration status: %w", err)
		}
		switch st.Status {
		case "completed":
			return nil
		case "failed", "cancelled":
			if st.ErrorDesc != "" {
				return fmt.Errorf("the migration %s: %s", st.Status, st.ErrorDesc)
			}
			return fmt.Errorf("the migration %s", st.Status)
		}
		if time.Now().After(deadline) {
			_, _ = q.Execute("migrate_cancel", nil)
			return errors.New("timed out writing the guest's memory to disk")
		}
		select {
		case <-ctx.Done():
			_, _ = q.Execute("migrate_cancel", nil)
			return ctx.Err()
		case <-time.After(qemuMigratePoll):
		}
	}
}

// qemuRestore is a verified saved state Start loads with -incoming.
type qemuRestore struct {
	uri  string
	file string
}

// savedToRestore returns the saved state Start should continue from, or nil to
// boot. A state that no longer matches the VM is ErrSavedStale and nothing is
// started: it is kept, not deleted, so the caller decides. A directory with no
// manifest is an interrupted save and is swept.
func (b *qemuBackend) savedToRestore(ctx context.Context, id string, rec *vmRecord, dir string, manifest *image.Manifest, bin string) (*qemuRestore, error) {
	saved := b.savedDir(dir)
	m, ok, err := savedstate.Read(saved)
	if err != nil {
		return nil, fmt.Errorf("%w: %q: %w; run `backroom up --fresh %s` to discard it", ErrSavedStale, id, err, id)
	}
	if !ok {
		return nil, savedstate.Discard(saved)
	}
	digest, earlier, err := b.qemuMachineDigest(ctx, id, rec, dir, manifest, bin)
	if err != nil {
		return nil, err
	}
	if earlier != "" && m.Config == earlier {
		digest = earlier
	}
	why, err := m.Verify(qemuDriverName, digest, dir)
	if err != nil {
		return nil, err
	}
	file := filepath.Join(saved, m.State)
	if fi, err := os.Stat(file); err != nil || !fi.Mode().IsRegular() {
		why = append(why, "its state file is missing")
	}
	if len(why) > 0 {
		return nil, staleErr(id, why)
	}
	uri, err := migrateURI(m.Extra["method"], file, true)
	if err != nil {
		return nil, staleErr(id, []string{err.Error()})
	}
	return &qemuRestore{uri: uri, file: file}, nil
}

// continueRestored finishes a start from saved state: it waits for qemu to load
// the stream, invalidates the saved state while the guest is still frozen, and
// only then lets the guest run, because from then on it writes to its disk.
func (b *qemuBackend) continueRestored(ctx context.Context, dir string, pid int) error {
	q, err := b.dialAlive(ctx, dir, pid, 30*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = q.Close() }()
	deadline := time.Now().Add(qemuRestoreTimeout)
	for {
		raw, err := q.Execute("query-status", nil)
		if err != nil {
			return err
		}
		var st struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			return fmt.Errorf("read the run state: %w", err)
		}
		if st.Status == "paused" {
			break
		}
		if st.Status != "inmigrate" && st.Status != "prelaunch" {
			return fmt.Errorf("qemu is %s after loading the saved state", st.Status)
		}
		if !pidAlive(pid, dir) {
			return errors.New("qemu exited while loading the saved state")
		}
		if time.Now().After(deadline) {
			return errors.New("timed out loading the saved state")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(qemuMigratePoll):
		}
	}
	saved := b.savedDir(dir)
	if err := os.Remove(filepath.Join(saved, savedstate.ManifestFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("invalidate the saved state: %w", err)
	}
	if _, err := q.Execute("cont", nil); err != nil {
		return err
	}
	_ = os.RemoveAll(saved)
	return nil
}

// dialAlive connects to the QMP socket of the qemu process pid, retrying until
// it answers, the process dies or the wait runs out.
func (b *qemuBackend) dialAlive(ctx context.Context, dir string, pid int, wait time.Duration) (*qemu.QMP, error) {
	deadline := time.Now().Add(wait)
	for {
		q, err := qemu.DialQMP(ctx, filepath.Join(dir, "qmp.sock"))
		if err == nil {
			return q, nil
		}
		if !pidAlive(pid, dir) {
			return nil, errors.New("qemu exited while loading the saved state")
		}
		if time.Now().After(deadline) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(qemuMigratePoll):
		}
	}
}

// notRunning is the error for an operation that needs a running guest: the VM
// is saved to disk, or just not running.
func (b *qemuBackend) notRunning(id, dir string) error {
	if savedstate.Has(b.savedDir(dir)) {
		return savedErr(id)
	}
	return fmt.Errorf("vm %q is not running", id)
}
