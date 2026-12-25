//go:build !windows

package backend

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// smallDisk keeps the disk the fake Clone copies small; the real one is a clone.
func smallDisk(cs CreateSpec) CreateSpec {
	cs.Config.Resources.Disk = 1 << 20
	return cs
}

func vzFile(t *testing.T, v *vz, id, name string) string {
	t.Helper()
	return filepath.Join(v.store.VMDir(id), name)
}

func TestVZSnapshotRestoreDelete(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	if _, err := v.Create(ctx, smallDisk(spec("t1"))); err != nil {
		t.Fatal(err)
	}
	disk, aux := vzFile(t, v, "t1", vzstore.DiskFile), vzFile(t, v, "t1", vzstore.AuxFile)
	writeDisk(t, disk, "disk one")
	writeDisk(t, aux, "aux one")

	snap, err := v.Snapshot(ctx, "t1", "clean")
	if err != nil || snap.Name != "clean" || snap.Created.IsZero() {
		t.Fatalf("Snapshot = %+v, %v", snap, err)
	}
	if _, err := v.Snapshot(ctx, "t1", "clean"); !errors.Is(err, ErrSnapshotExists) {
		t.Errorf("duplicate: %v", err)
	}
	for _, bad := range []string{"../x", "", "a b"} {
		if _, err := v.Snapshot(ctx, "t1", bad); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	writeDisk(t, disk, "disk two")
	writeDisk(t, aux, "aux two")
	if _, err := v.Snapshot(ctx, "t1", "later"); err != nil {
		t.Fatal(err)
	}
	ss, err := v.Snapshots(ctx, "t1")
	if err != nil || len(ss) != 2 || ss[0].Name != "clean" || ss[1].Name != "later" {
		t.Fatalf("Snapshots = %+v, %v", ss, err)
	}

	writeDisk(t, disk, "scribbles")
	if err := v.Restore(ctx, "t1", "clean"); err != nil {
		t.Fatal(err)
	}
	if readFile(t, disk) != "disk one" || readFile(t, aux) != "aux one" {
		t.Errorf("restored disk %q aux %q", readFile(t, disk), readFile(t, aux))
	}
	if err := v.Restore(ctx, "t1", "later"); err != nil {
		t.Fatal(err)
	}
	if readFile(t, disk) != "disk two" {
		t.Error("snapshot was consumed by the first restore")
	}
	if err := v.Restore(ctx, "t1", "nope"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("restore unknown: %v", err)
	}
	if entries, _ := filepath.Glob(filepath.Join(v.store.VMDir("t1"), "*"+vzRestoreExt)); len(entries) != 0 {
		t.Errorf("staging files left: %v", entries)
	}

	if err := v.DeleteSnapshot(ctx, "t1", "clean"); err != nil {
		t.Fatal(err)
	}
	if err := v.DeleteSnapshot(ctx, "t1", "clean"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("delete twice: %v", err)
	}
	if err := v.DeleteSnapshot(ctx, "t1", "../x"); err == nil {
		t.Error("path in snapshot name accepted")
	}
	if ss, _ := v.Snapshots(ctx, "t1"); len(ss) != 1 || ss[0].Name != "later" {
		t.Errorf("after delete: %+v", ss)
	}
	// Deleting the VM takes its snapshots with it.
	if err := v.Delete(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(v.store.VMDir("t1")); !os.IsNotExist(err) {
		t.Error("VM directory left behind")
	}
}

func TestVZRestoreDropsFilesTheSnapshotLacks(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	dir := bundle(t, efiManifest, map[string]string{"root.img": "R"})
	if _, err := v.Create(ctx, smallDisk(linuxSpec("lx", dir))); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Snapshot(ctx, "lx", "fresh"); err != nil {
		t.Fatal(err)
	}
	efi := vzFile(t, v, "lx", vzstore.EFIVarsFile)
	writeDisk(t, efi, "vars after first boot")
	if _, err := v.Snapshot(ctx, "lx", "booted"); err != nil {
		t.Fatal(err)
	}
	if err := v.Restore(ctx, "lx", "fresh"); err != nil {
		t.Fatal(err)
	}
	if fileExists(efi) {
		t.Error("UEFI variables from after the snapshot survived the restore")
	}
	if err := v.Restore(ctx, "lx", "booted"); err != nil || readFile(t, efi) != "vars after first boot" {
		t.Errorf("restore booted: %v", err)
	}
}

func TestVZSnapshotRefusesRunningVM(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	if _, err := v.Create(ctx, smallDisk(spec("up"))); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Snapshot(ctx, "up", "s"); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "up"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Stop(ctx, "up") })
	if _, err := v.Snapshot(ctx, "up", "t"); !errors.Is(err, ErrRunning) {
		t.Errorf("Snapshot: %v", err)
	}
	if err := v.Restore(ctx, "up", "s"); !errors.Is(err, ErrRunning) {
		t.Errorf("Restore: %v", err)
	}
	if _, err := v.Clone(ctx, "up", "kid"); !errors.Is(err, ErrRunning) {
		t.Errorf("Clone: %v", err)
	}
	if err := v.DeleteSnapshot(ctx, "up", "s"); err != nil {
		t.Errorf("DeleteSnapshot on a running VM: %v", err)
	}
}

func TestVZSnapshotUnknownVM(t *testing.T) {
	v, _ := fixture(t, true)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"snapshot":  func() error { _, err := v.Snapshot(ctx, "nope", "s"); return err },
		"snapshots": func() error { _, err := v.Snapshots(ctx, "nope"); return err },
		"restore":   func() error { return v.Restore(ctx, "nope", "s") },
		"delete":    func() error { return v.DeleteSnapshot(ctx, "nope", "s") },
		"clone":     func() error { _, err := v.Clone(ctx, "nope", "kid"); return err },
	} {
		if err := call(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVZSnapshotSweepsLeaks(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	if _, err := v.Create(ctx, smallDisk(spec("t1"))); err != nil {
		t.Fatal(err)
	}
	leak := filepath.Join(v.snapshotsDir("t1"), vzTmpPrefix+"half")
	if err := os.MkdirAll(leak, 0o700); err != nil {
		t.Fatal(err)
	}
	if ss, err := v.Snapshots(ctx, "t1"); err != nil || len(ss) != 0 {
		t.Errorf("a half-made snapshot is listed: %v, %v", ss, err)
	}
	if _, err := v.Snapshot(ctx, "t1", "ok"); err != nil {
		t.Fatal(err)
	}
	if fileExists(leak) {
		t.Error("half-made snapshot was not swept")
	}
	// A directory without metadata is not ours and is not listed.
	if err := os.MkdirAll(filepath.Join(v.snapshotsDir("t1"), "stray"), 0o700); err != nil {
		t.Fatal(err)
	}
	if ss, _ := v.Snapshots(ctx, "t1"); len(ss) != 1 {
		t.Errorf("Snapshots = %+v", ss)
	}
	// No snapshots directory at all is an empty list.
	if _, err := v.Create(ctx, smallDisk(spec("t2"))); err != nil {
		t.Fatal(err)
	}
	if ss, err := v.Snapshots(ctx, "t2"); err != nil || ss == nil || len(ss) != 0 {
		t.Errorf("Snapshots = %v, %v", ss, err)
	}
}

func TestVZSnapshotCloneFailure(t *testing.T) {
	ctx := context.Background()
	v, fs := fixture(t, true)
	if _, err := v.Create(ctx, smallDisk(spec("t1"))); err != nil {
		t.Fatal(err)
	}
	fs.cloneErr = errors.New("no clonefile")
	if _, err := v.Snapshot(ctx, "t1", "s"); err == nil || !strings.Contains(err.Error(), "no clonefile") {
		t.Fatalf("Snapshot: %v", err)
	}
	if ss, _ := v.Snapshots(ctx, "t1"); len(ss) != 0 {
		t.Errorf("failed snapshot is listed: %v", ss)
	}
	fs.cloneErr = nil
	if _, err := v.Snapshot(ctx, "t1", "s"); err != nil {
		t.Fatal(err)
	}
	disk := vzFile(t, v, "t1", vzstore.DiskFile)
	writeDisk(t, disk, "keep me")
	fs.cloneErr = errors.New("no clonefile")
	if err := v.Restore(ctx, "t1", "s"); err == nil || !strings.Contains(err.Error(), "no clonefile") {
		t.Fatalf("Restore: %v", err)
	}
	if readFile(t, disk) != "keep me" {
		t.Error("failed restore changed the disk")
	}
	if _, err := v.Clone(ctx, "t1", "kid"); err == nil || !strings.Contains(err.Error(), "no clonefile") {
		t.Errorf("Clone: %v", err)
	}
	if fileExists(v.store.VMDir("kid")) {
		t.Error("failed branch left its directory")
	}
}

func TestVZBranchMacOS(t *testing.T) {
	ctx := context.Background()
	v, fs := fixture(t, true)
	if _, err := v.Create(ctx, smallDisk(spec("src"))); err != nil {
		t.Fatal(err)
	}
	writeDisk(t, vzFile(t, v, "src", vzstore.DiskFile), "prepared")
	if _, err := v.Snapshot(ctx, "src", "s"); err != nil {
		t.Fatal(err)
	}
	vm, err := v.Clone(ctx, "src", "kid")
	if err != nil || vm.ID != "kid" {
		t.Fatalf("Clone = %+v, %v", vm, err)
	}
	if readFile(t, vzFile(t, v, "kid", vzstore.DiskFile)) != "prepared" {
		t.Error("branch lost the source's disk")
	}
	for _, f := range []string{vzstore.AuxFile, vzstore.HWModelFile, vzstore.MachineIDFile} {
		if !fileExists(vzFile(t, v, "kid", f)) {
			t.Errorf("branch has no %s", f)
		}
	}
	sp, err := v.store.LoadSpec("kid")
	if err != nil || sp.ID != "kid" || sp.Name != "kid" || sp.CPUs != 2 {
		t.Errorf("spec = %+v, %v", sp, err)
	}
	if ss, _ := v.Snapshots(ctx, "kid"); len(ss) != 0 {
		t.Errorf("branch inherited snapshots: %v", ss)
	}
	// Writes on one side stay on that side.
	writeDisk(t, vzFile(t, v, "kid", vzstore.DiskFile), "kid only")
	if readFile(t, vzFile(t, v, "src", vzstore.DiskFile)) != "prepared" {
		t.Error("branch write leaked into the source")
	}

	if _, err := v.Clone(ctx, "src", "kid"); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate: %v", err)
	}
	if _, err := v.Clone(ctx, "src", "../x"); err == nil {
		t.Error("invalid name accepted")
	}
	fs.noHost = true
	if _, err := v.Clone(ctx, "src", "k2"); err == nil {
		t.Error("missing host binary should fail")
	}
	fs.noHost = false
	fs.failRun = errors.New("newid failed")
	if _, err := v.Clone(ctx, "src", "k2"); err == nil || !strings.Contains(err.Error(), "newid failed") {
		t.Errorf("machine id failure: %v", err)
	}
	if fileExists(v.store.VMDir("k2")) {
		t.Error("failed branch left its directory")
	}
}

func TestVZBranchLinux(t *testing.T) {
	ctx := context.Background()
	v, fs := fixture(t, true)
	dir := bundle(t, directManifest, map[string]string{"vmlinux": "K", "initrd.img": "I"})
	if _, err := v.Create(ctx, smallDisk(linuxSpec("lx", dir))); err != nil {
		t.Fatal(err)
	}
	fs.noHost = true // a Linux guest has no machine identifier, so it needs no host binary
	if _, err := v.Clone(ctx, "lx", "lx2"); err != nil {
		t.Fatal(err)
	}
	sp, err := v.store.LoadSpec("lx2")
	if err != nil || !sp.Linux() || sp.Kernel != vzstore.KernelFile {
		t.Errorf("spec = %+v, %v", sp, err)
	}
	for f, want := range map[string]string{vzstore.KernelFile: "K", vzstore.InitrdFile: "I"} {
		if readFile(t, vzFile(t, v, "lx2", f)) != want {
			t.Errorf("%s not cloned", f)
		}
	}
	if fileExists(vzFile(t, v, "lx2", vzstore.MachineIDFile)) {
		t.Error("a Linux branch got a machine id")
	}
}

func TestVZBranchGetsItsOwnNetworkIdentity(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	bundleDir := bundle(t, directManifest, map[string]string{"vmlinux": "K", "initrd.img": "I"})
	for src, cs := range map[string]CreateSpec{"mac": spec("mac"), "lx": linuxSpec("lx", bundleDir)} {
		cs = smallDisk(cs)
		cs.Config.Ports = []config.Port{{Host: config.PortRange{Start: 8000, End: 8000}, Guest: config.PortRange{Start: 80, End: 80}}}
		if _, err := v.Create(ctx, cs); err != nil {
			t.Fatal(err)
		}
		before, err := v.store.LoadSpec(src)
		if err != nil || len(before.Ports) != 1 {
			t.Fatalf("%s: source spec = %+v, %v", src, before, err)
		}
		seen := map[string]string{before.MAC: src}
		for _, kid := range []string{src + "-kid1", src + "-kid2"} {
			if _, err := v.Clone(ctx, src, kid); err != nil {
				t.Fatal(err)
			}
			sp, err := v.store.LoadSpec(kid)
			if err != nil {
				t.Fatal(err)
			}
			if len(sp.Ports) != 0 {
				t.Errorf("%s inherited port forwards: %+v", kid, sp.Ports)
			}
			if hw, err := net.ParseMAC(sp.MAC); err != nil || hw[0]&3 != 2 {
				t.Errorf("%s: mac %q is not locally administered unicast (%v)", kid, sp.MAC, err)
			}
			if other, dup := seen[sp.MAC]; dup {
				t.Errorf("%s has the MAC address of %s: %s", kid, other, sp.MAC)
			}
			seen[sp.MAC] = kid
		}
		if after, err := v.store.LoadSpec(src); err != nil || !reflect.DeepEqual(after, before) {
			t.Errorf("branching changed the source: %+v, want %+v (%v)", after, before, err)
		}
	}
}
