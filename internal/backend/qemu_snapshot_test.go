//go:build linux || darwin

package backend

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
)

// needQemuImg skips tests that run the real qemu-img, which is what proves the
// qcow2 chains are valid.
func needQemuImg(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("qemu-img")
	if err != nil {
		t.Skip("qemu-img not installed")
	}
	return p
}

// seedDisk makes VM id with a real qcow2 overlay over a raw-less qcow2 base and
// returns its directory and the base.
func seedDisk(t *testing.T, b *qemuBackend, id string) (dir, base string) {
	t.Helper()
	qi := needQemuImg(t)
	dir = seed(t, b, id, StateStopped)
	base = filepath.Join(t.TempDir(), "base.qcow2")
	for _, args := range [][]string{
		{"create", "-f", "qcow2", base, "16M"},
		{"create", "-f", "qcow2", "-b", base, "-F", "qcow2", filepath.Join(dir, "disk.qcow2")},
	} {
		if out, err := exec.Command(qi, args...).CombinedOutput(); err != nil { //nolint:gosec // test
			t.Fatalf("qemu-img %v: %v: %s", args, err, out)
		}
	}
	return dir, base
}

// writeSector writes a marker into the guest-visible disk of dir, at an offset.
func writeSector(t *testing.T, dir, text string, offset int) {
	t.Helper()
	qio, err := exec.LookPath("qemu-io")
	if err != nil {
		t.Skip("qemu-io not installed")
	}
	cmd := exec.Command(qio, "-f", "qcow2", "-c", "write -P "+strconv.Itoa(int(text[0]))+" "+strconv.Itoa(offset)+" 512", filepath.Join(dir, "disk.qcow2")) //nolint:gosec // test
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("qemu-io: %v: %s", err, out)
	}
}

// readByte reads one byte of the guest-visible disk of dir at offset.
func readByte(t *testing.T, dir string, offset int) byte {
	t.Helper()
	out, err := exec.Command("qemu-img", "convert", "-f", "qcow2", "-O", "raw", //nolint:gosec // test
		filepath.Join(dir, "disk.qcow2"), filepath.Join(dir, "view.raw")).CombinedOutput()
	if err != nil {
		t.Fatalf("convert: %v: %s", err, out)
	}
	defer func() { _ = os.Remove(filepath.Join(dir, "view.raw")) }()
	data, err := os.ReadFile(filepath.Join(dir, "view.raw"))
	if err != nil {
		t.Fatal(err)
	}
	return data[offset]
}

func layerFiles(t *testing.T, b *qemuBackend) []string {
	t.Helper()
	entries, _ := os.ReadDir(b.layers().dir)
	var out []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".qcow2") {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestQEMUSnapshotRestoreDelete(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	dir, _ := seedDisk(t, b, "vm1")

	writeSector(t, dir, "A", 0)
	snap, err := b.Snapshot(ctx, "vm1", "clean")
	if err != nil || snap.Name != "clean" || snap.Created.IsZero() {
		t.Fatalf("Snapshot = %+v, %v", snap, err)
	}
	writeSector(t, dir, "B", 4096)
	if _, err := b.Snapshot(ctx, "vm1", "clean"); !errors.Is(err, ErrSnapshotExists) {
		t.Errorf("duplicate: %v", err)
	}
	if _, err := b.Snapshot(ctx, "vm1", "later"); err != nil {
		t.Fatal(err)
	}
	writeSector(t, dir, "C", 8192)

	snaps, err := b.Snapshots(ctx, "vm1")
	if err != nil || len(snaps) != 2 || snaps[0].Name != "clean" || snaps[1].Name != "later" {
		t.Fatalf("Snapshots = %+v, %v", snaps, err)
	}

	if err := b.Restore(ctx, "vm1", "clean"); err != nil {
		t.Fatal(err)
	}
	if readByte(t, dir, 0) != 'A' || readByte(t, dir, 4096) != 0 || readByte(t, dir, 8192) != 0 {
		t.Error("restore did not bring back the snapshot's disk")
	}
	if err := b.Restore(ctx, "vm1", "later"); err != nil {
		t.Fatal(err)
	}
	if readByte(t, dir, 4096) != 'B' || readByte(t, dir, 8192) != 0 {
		t.Error("restore to a later snapshot lost data")
	}
	if err := b.Restore(ctx, "vm1", "nope"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("restore unknown: %v", err)
	}

	// Deleting snapshots frees layers once nothing reaches them (after the grace).
	if err := b.DeleteSnapshot(ctx, "vm1", "clean"); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteSnapshot(ctx, "vm1", "clean"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("delete twice: %v", err)
	}
	if got := readByte(t, dir, 0); got != 'A' {
		t.Errorf("disk lost data after deleting a snapshot: %q", got)
	}
}

func TestQEMUBranch(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	dir, _ := seedDisk(t, b, "src")
	writeSector(t, dir, "A", 0)

	vm, err := b.Clone(ctx, "src", "kid")
	if err != nil || vm.ID != "kid" {
		t.Fatalf("Clone = %+v, %v", vm, err)
	}
	kidDir := b.vmDir("kid")
	if readByte(t, kidDir, 0) != 'A' {
		t.Error("branch lost the source's data")
	}
	// The two diverge without affecting each other.
	writeSector(t, kidDir, "K", 4096)
	writeSector(t, dir, "S", 8192)
	if readByte(t, dir, 4096) != 0 || readByte(t, kidDir, 8192) != 0 {
		t.Error("writes leaked between source and branch")
	}
	st, err := b.Status(ctx, "kid")
	if err != nil || st.State != StateCreated {
		t.Errorf("branch status = %+v, %v", st, err)
	}
	if ss, _ := b.Snapshots(ctx, "kid"); len(ss) != 0 {
		t.Errorf("branch inherited snapshots: %v", ss)
	}

	// Branching again and branching a branch both work, and a name in use does not.
	if _, err := b.Clone(ctx, "kid", "grandkid"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Clone(ctx, "src", "kid"); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate branch: %v", err)
	}
	if _, err := b.Clone(ctx, "src", "BAD NAME"); err == nil {
		t.Error("invalid branch name accepted")
	}
	if _, err := b.Clone(ctx, "nope", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown source: %v", err)
	}

	// Deleting the source leaves the branches intact: their layers are shared.
	if err := b.Delete(ctx, "src"); err != nil {
		t.Fatal(err)
	}
	if readByte(t, kidDir, 0) != 'A' || readByte(t, b.vmDir("grandkid"), 0) != 'A' {
		t.Error("deleting the source broke a branch")
	}
}

func TestQEMULayersCollected(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	seedDisk(t, b, "gc")
	if _, err := b.Snapshot(ctx, "gc", "s"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Clone(ctx, "gc", "gckid"); err != nil {
		t.Fatal(err)
	}
	if n := len(layerFiles(t, b)); n != 2 {
		t.Fatalf("layers = %v", layerFiles(t, b))
	}
	age := func() {
		old := time.Now().Add(-2 * layerGrace)
		for _, f := range layerFiles(t, b) {
			_ = os.Chtimes(filepath.Join(b.layers().dir, f), old, old)
		}
		metas, _ := filepath.Glob(filepath.Join(b.layers().dir, "*.json"))
		for _, m := range metas {
			_ = os.Chtimes(m, old, old)
		}
	}
	age()
	// A leaked layer no record names goes at the next operation.
	leak := filepath.Join(b.layers().dir, "ldeadbeef00000000.qcow2")
	if err := os.WriteFile(leak, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * layerGrace)
	_ = os.Chtimes(leak, old, old)
	if err := b.DeleteSnapshot(ctx, "gc", "s"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(leak); !os.IsNotExist(err) {
		t.Error("leaked layer survived")
	}
	// The snapshot's layer is still the base of both VMs, so it stays.
	if n := len(layerFiles(t, b)); n != 2 {
		t.Errorf("layers after deleting the snapshot = %v", layerFiles(t, b))
	}
	if err := b.Delete(ctx, "gc"); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(ctx, "gckid"); err != nil {
		t.Fatal(err)
	}
	age()
	b.collectLayers()
	if n := len(layerFiles(t, b)); n != 0 {
		t.Errorf("layers after deleting every VM = %v", layerFiles(t, b))
	}
}

func TestQEMUSnapshotRefusesRunningVM(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	dir, _ := seedDisk(t, b, "up")
	if _, err := b.Snapshot(ctx, "up", "s"); err != nil {
		t.Fatal(err)
	}
	proc := exec.Command("sh", "-c", "sleep 60; true", dir)
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	waitCmdlineNames(t, proc.Process.Pid, dir)
	t.Cleanup(func() { _ = proc.Process.Kill(); _ = proc.Wait() })
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(proc.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // let sh exec so its command line names the vm dir
	if _, err := b.Snapshot(ctx, "up", "t"); !errors.Is(err, ErrRunning) {
		t.Errorf("Snapshot: %v", err)
	}
	if err := b.Restore(ctx, "up", "s"); !errors.Is(err, ErrRunning) {
		t.Errorf("Restore: %v", err)
	}
	if _, err := b.Clone(ctx, "up", "kid"); !errors.Is(err, ErrRunning) {
		t.Errorf("Clone: %v", err)
	}
	if _, err := os.Stat(b.vmDir("kid")); !os.IsNotExist(err) {
		t.Error("refused branch left a directory")
	}
	// Listing and deleting a snapshot need no stop.
	if ss, err := b.Snapshots(ctx, "up"); err != nil || len(ss) != 1 {
		t.Errorf("Snapshots = %v, %v", ss, err)
	}
	if err := b.DeleteSnapshot(ctx, "up", "s"); err != nil {
		t.Error(err)
	}
}

func TestQEMUSnapshotUnknownVM(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"snapshot":  func() error { _, err := b.Snapshot(ctx, "nope", "s"); return err },
		"snapshots": func() error { _, err := b.Snapshots(ctx, "nope"); return err },
		"restore":   func() error { return b.Restore(ctx, "nope", "s") },
		"delete":    func() error { return b.DeleteSnapshot(ctx, "nope", "s") },
	} {
		if err := call(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestQEMUBranchCopiesFirmwareAndTPM(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	dir, _ := seedDisk(t, b, "win")
	if err := os.WriteFile(filepath.Join(dir, uefiVarsFile), []byte("vars"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, tpmStateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, tpmStateDir, "tpm2-00.permall"), []byte("tpm"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Clone(ctx, "win", "win2"); err != nil {
		t.Fatal(err)
	}
	kid := b.vmDir("win2")
	for f, want := range map[string]string{uefiVarsFile: "vars", filepath.Join(tpmStateDir, "tpm2-00.permall"): "tpm"} {
		if got, err := os.ReadFile(filepath.Join(kid, f)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", f, got, err)
		}
	}
}

func TestQEMUSnapshotRewindsFirmwareState(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	dir, _ := seedDisk(t, b, "win")
	vars := filepath.Join(dir, uefiVarsFile)
	tpm := filepath.Join(dir, tpmStateDir, "tpm2-00.permall")
	if err := os.WriteFile(vars, []byte("vars 1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(tpm), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tpm, []byte("tpm 1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx, "win", "s"); err != nil {
		t.Fatal(err)
	}
	for p, v := range map[string]string{vars: "vars 2", tpm: "tpm 2"} {
		if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Restore(ctx, "win", "s"); err != nil {
		t.Fatal(err)
	}
	if readFile(t, vars) != "vars 1" || readFile(t, tpm) != "tpm 1" {
		t.Errorf("after restore vars %q tpm %q", readFile(t, vars), readFile(t, tpm))
	}
	if err := b.DeleteSnapshot(ctx, "win", "s"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(snapshotFirmwareDir(dir, "s")); !os.IsNotExist(err) {
		t.Error("snapshot's firmware copy left behind")
	}
	// A file that did not exist at snapshot time is gone after a restore.
	if _, err := b.Snapshot(ctx, "win", "bare"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, tpmStateDir)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx, "win", "notpm"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, tpmStateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := b.Restore(ctx, "win", "notpm"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, tpmStateDir)); !os.IsNotExist(err) {
		t.Error("TPM state from after the snapshot survived the restore")
	}
}

func TestQEMUOverlayErrors(t *testing.T) {
	bin := needQemuImg(t)
	t.Setenv("PATH", t.TempDir())
	if err := qemuOverlay(context.Background(), "x", "y"); err == nil || !strings.Contains(err.Error(), "qemu-img not found") {
		t.Errorf("err = %v", err)
	}
	t.Setenv("PATH", filepath.Dir(bin))
	if err := qemuOverlay(context.Background(), filepath.Join(t.TempDir(), "o.qcow2"), "/nonexistent/parent.qcow2"); err == nil {
		t.Error("overlay on a missing parent should fail")
	}
}

func TestCopyTree(t *testing.T) {
	src := t.TempDir()
	if err := copyTree(filepath.Join(src, "missing"), filepath.Join(t.TempDir(), "x")); err != nil {
		t.Errorf("missing source: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(src, "a", "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a", "b", "f"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "out")
	if err := copyTree(filepath.Join(src, "a"), dst); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dst, "b", "f")); string(got) != "1" {
		t.Errorf("copied = %q", got)
	}
}

func TestQEMURestoreRewindsFirstBootState(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	dir, _ := seedDisk(t, b, "boot")
	setFlags := func(done bool) {
		rec, _, err := b.load("boot")
		if err != nil {
			t.Fatal(err)
		}
		rec.Provisioned, rec.Copied = done, done
		if err := b.save(dir, rec); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.Snapshot(ctx, "boot", "before"); err != nil {
		t.Fatal(err)
	}
	setFlags(true)
	if _, err := b.Snapshot(ctx, "boot", "after"); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"before": false, "after": true} {
		if err := b.Restore(ctx, "boot", name); err != nil {
			t.Fatal(err)
		}
		if rec, _, _ := b.load("boot"); rec.Provisioned != want || rec.Copied != want {
			t.Errorf("after restoring %s: provisioned %v copied %v", name, rec.Provisioned, rec.Copied)
		}
	}
}

func TestQEMUBranchDropsPortForwards(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	dir, _ := seedDisk(t, b, "src")
	rec, _, err := b.load("src")
	if err != nil {
		t.Fatal(err)
	}
	rec.Ports = []config.Port{{Host: config.PortRange{Start: 8080, End: 8080}, Guest: config.PortRange{Start: 80, End: 80}}}
	if err := b.save(dir, rec); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kid1", "kid2"} {
		if _, err := b.Clone(ctx, "src", name); err != nil {
			t.Fatal(err)
		}
		kid, _, err := b.load(name)
		if err != nil {
			t.Fatal(err)
		}
		if len(kid.Ports) != 0 {
			t.Errorf("%s inherited port forwards: %v", name, kid.Ports)
		}
	}
	if src, _, _ := b.load("src"); len(src.Ports) != 1 {
		t.Errorf("source lost its port forwards: %v", src.Ports)
	}
}

func TestQEMURestoreFailureKeepsRecordInStep(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs permission checks")
	}
	ctx := context.Background()
	b := newTestBackend(t)
	dir, _ := seedDisk(t, b, "vm")
	if err := os.WriteFile(filepath.Join(dir, uefiVarsFile), []byte("vars"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx, "vm", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Clone(ctx, "vm", "other"); err != nil { // moves vm onto a newer layer
		t.Fatal(err)
	}
	saved := filepath.Join(snapshotFirmwareDir(dir, "s1"), uefiVarsFile)
	if err := os.Chmod(saved, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(saved, 0o600) })

	if err := b.Restore(ctx, "vm", "s1"); err == nil {
		t.Fatal("Restore succeeded despite an unreadable firmware copy")
	}
	rec, _, err := b.load("vm")
	if err != nil {
		t.Fatal(err)
	}
	snap, _ := rec.find("s1")
	if rec.Base != rec.Snapshots[snap].Layer {
		t.Errorf("record base %q is stale; disk sits on %q", rec.Base, rec.Snapshots[snap].Layer)
	}
}
