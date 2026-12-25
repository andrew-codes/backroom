//go:build !windows

package backend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/savedstate"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// started returns a fixture VM that is created and running.
func started(t *testing.T, name string) (*vz, *fakeSys) {
	t.Helper()
	v, fs := fixture(t, true)
	ctx := context.Background()
	if _, err := v.Create(ctx, spec(name)); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, name); err != nil {
		t.Fatal(err)
	}
	return v, fs
}

func TestVZSaveStopsTheVMAndResumeContinuesIt(t *testing.T) {
	ctx := context.Background()
	v, fs := started(t, "s1")
	if err := v.SaveState(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	st, err := v.Status(ctx, "s1")
	if err != nil || st.State != StateSaved {
		t.Fatalf("status after save = %v, %v", st.State, err)
	}
	if v.store.PIDAlive("s1", v.sys.PIDAlive) {
		t.Error("the host process must be gone after a save")
	}
	m, ok, err := savedstate.Read(v.savedDir("s1"))
	if err != nil || !ok || m.Driver != "vz" || m.State != "state" || m.Files[vzstore.DiskFile].Size == 0 {
		t.Fatalf("manifest %+v %v %v", m, ok, err)
	}
	if b, err := os.ReadFile(filepath.Join(v.savedDir("s1"), "state")); err != nil || string(b) != "memory" {
		t.Errorf("state file %q %v", b, err)
	}

	// Saving again is a no-op.
	if err := v.SaveState(ctx, "s1"); err != nil {
		t.Errorf("second save: %v", err)
	}
	// Everything that needs a running guest says the VM is saved.
	if _, err := v.Exec(ctx, "s1", ExecRequest{Command: []string{"true"}}); !errors.Is(err, ErrSaved) || !strings.Contains(err.Error(), "backroom resume s1") {
		t.Errorf("exec on a saved vm: %v", err)
	}
	if err := v.Input(ctx, "s1", InputEvent{Kind: "key", Keys: "a"}); !errors.Is(err, ErrSaved) {
		t.Errorf("input on a saved vm: %v", err)
	}
	// Anything that changes the disk is refused, since the memory belongs to it.
	if _, err := v.Snapshot(ctx, "s1", "x"); !errors.Is(err, ErrSaved) {
		t.Errorf("snapshot: %v", err)
	}
	if err := v.Restore(ctx, "s1", "x"); !errors.Is(err, ErrSaved) {
		t.Errorf("restore: %v", err)
	}
	if _, err := v.Clone(ctx, "s1", "b1"); !errors.Is(err, ErrSaved) {
		t.Errorf("clone: %v", err)
	}

	if err := v.Start(ctx, "s1"); err != nil {
		t.Fatalf("start from saved state: %v", err)
	}
	if len(fs.restored) != 1 || fs.restored[0] != filepath.Join(v.savedDir("s1"), "state") {
		t.Errorf("host was asked to restore %v", fs.restored)
	}
	if st, _ := v.Status(ctx, "s1"); st.State != StateRunning {
		t.Errorf("state after restore = %s", st.State)
	}
	if savedstate.Has(v.savedDir("s1")) {
		t.Error("the saved state must be spent once the guest runs again")
	}
	if _, err := v.Exec(ctx, "s1", ExecRequest{Command: []string{"true"}}); err != nil {
		t.Errorf("exec after restore: %v", err)
	}
}

func TestVZSaveRefusals(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	if err := v.SaveState(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm: %v", err)
	}
	if _, err := v.Create(ctx, spec("s2")); err != nil {
		t.Fatal(err)
	}
	if err := v.SaveState(ctx, "s2"); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("stopped vm: %v", err)
	}
}

// vzSaveRefusal is the framework's error for a failed save, as read on macOS 27.
func vzSaveRefusal(reason string) error {
	return errors.New(`Error Domain=VZErrorDomain Code=11 Description="An error occurred while saving the virtual machine. ` + reason + `"`)
}

// A failed save keeps the VM running, and its advice fits the cause. On a locked
// Mac a save failed with Secure Enclave error -25308 and backroom said only
// "permission denied", which a folder that cannot be written says too.
func TestVZSaveFailureKeepsTheVMRunning(t *testing.T) {
	const unlock = "screen must be unlocked"
	for _, c := range []struct {
		name, reason string
		wantUnlock   bool
	}{
		{"screen locked", "The virtual machine failed to save with error “permission denied”.", true},
		{"folder not writable", "The save file could not be created at URL file:///vms/s3/saved/state.tmp. Creating the file failed with error “Permission denied”.", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			v, fs := fixture(t, true)
			fs.saveErr = vzSaveRefusal(c.reason)
			if _, err := v.Create(ctx, spec("s3")); err != nil {
				t.Fatal(err)
			}
			if err := v.Start(ctx, "s3"); err != nil {
				t.Fatal(err)
			}
			err := v.SaveState(ctx, "s3")
			if err == nil || !strings.Contains(err.Error(), c.reason) {
				t.Fatalf("save = %v, want the framework's reason", err)
			}
			if got := strings.Contains(err.Error(), unlock); got != c.wantUnlock {
				t.Errorf("message says %q: %v, want %v: %v", unlock, got, c.wantUnlock, err)
			}
			if st, _ := v.Status(ctx, "s3"); st.State != StateRunning {
				t.Errorf("state after a failed save = %s, want running", st.State)
			}
			if _, statErr := os.Stat(v.savedDir("s3")); !os.IsNotExist(statErr) {
				t.Errorf("the half-made saved state must be removed: %v", statErr)
			}
		})
	}
}

func TestVZStaleSavedStateIsRefused(t *testing.T) {
	ctx := context.Background()
	disk := func(v *vz) string { return filepath.Join(v.store.VMDir("s4"), vzstore.DiskFile) }
	cases := []struct {
		name   string
		change func(t *testing.T, v *vz)
		want   string
	}{
		{"disk written", func(t *testing.T, v *vz) {
			if err := os.WriteFile(disk(v), []byte("different"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "disk.img changed"},
		{"disk touched", func(t *testing.T, v *vz) {
			future := time.Now().Add(time.Hour)
			if err := os.Chtimes(disk(v), future, future); err != nil {
				t.Fatal(err)
			}
		}, "disk.img changed"},
		{"auxiliary storage gone", func(t *testing.T, v *vz) {
			if err := os.Remove(filepath.Join(v.store.VMDir("s4"), vzstore.AuxFile)); err != nil {
				t.Fatal(err)
			}
		}, "aux.img existed"},
		{"machine settings changed", func(t *testing.T, v *vz) {
			sp, _ := v.store.LoadSpec("s4")
			sp.CPUs++
			if err := vzstore.WriteJSON(filepath.Join(v.store.VMDir("s4"), vzstore.SpecFile), sp); err != nil {
				t.Fatal(err)
			}
		}, "machine settings"},
		{"memory changed", func(t *testing.T, v *vz) {
			sp, _ := v.store.LoadSpec("s4")
			sp.Memory *= 2
			if err := vzstore.WriteJSON(filepath.Join(v.store.VMDir("s4"), vzstore.SpecFile), sp); err != nil {
				t.Fatal(err)
			}
		}, "machine settings"},
		{"state file missing", func(t *testing.T, v *vz) {
			if err := os.Remove(filepath.Join(v.savedDir("s4"), "state")); err != nil {
				t.Fatal(err)
			}
		}, "state file is missing"},
		{"manifest damaged", func(t *testing.T, v *vz) {
			if err := os.WriteFile(filepath.Join(v.savedDir("s4"), savedstate.ManifestFile), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "unreadable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v, fs := started(t, "s4")
			if err := v.SaveState(ctx, "s4"); err != nil {
				t.Fatal(err)
			}
			c.change(t, v)
			err := v.Start(ctx, "s4")
			if !errors.Is(err, ErrSavedStale) || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "up --fresh") {
				t.Fatalf("start = %v, want ErrSavedStale mentioning %q", err, c.want)
			}
			if len(fs.restored) != 0 || v.store.PIDAlive("s4", v.sys.PIDAlive) {
				t.Error("nothing may be started from a stale state")
			}
			if _, statErr := os.Stat(v.savedDir("s4")); statErr != nil {
				t.Errorf("a stale state is kept for the caller to decide: %v", statErr)
			}
			// Stop is the discard: the VM then boots fresh.
			if err := v.Stop(ctx, "s4"); err != nil {
				t.Fatal(err)
			}
			if st, _ := v.Status(ctx, "s4"); st.State == StateSaved {
				t.Error("still saved after Stop")
			}
			if err := v.Start(ctx, "s4"); err != nil {
				t.Errorf("fresh start after discarding: %v", err)
			}
		})
	}
}

// vzRefusal is the host log of a restore the framework refused, as
// backroom-vzhost writes it on macOS 27.
func vzRefusal(reason string) string {
	return `backroom-vzhost: start: restore the saved state: Error Domain=VZErrorDomain Code=12 Description="An error occurred while restoring the virtual machine. The virtual machine failed to restore with error “` + reason + `”." UserInfo={
    NSLocalizedFailure = "An error occurred while restoring the virtual machine.";
    NSLocalizedFailureReason = "The virtual machine failed to restore with error \U201c` + reason + `\U201d.";
}
`
}

// A failed restore keeps the state, and its advice fits the cause. On a locked
// Mac a restore failed with Secure Enclave error -25308 and backroom said only
// to retry, which fails until the screen is unlocked.
func TestVZRestoreFailureKeepsTheStateAndReportsIt(t *testing.T) {
	const unlock, otherMac, retry = "screen must be unlocked", "another macOS version", "Retry `backroom resume s5`"
	for _, c := range []struct {
		name, hostLog string
		want, wantNot []string
	}{
		{"screen locked", vzRefusal("permission denied"), []string{unlock, "run `backroom resume s5`"}, []string{otherMac, retry}},
		{"state damaged or from another Mac", vzRefusal("invalid argument"), []string{otherMac, retry}, []string{unlock}},
		{"port taken", "backroom-vzhost: forward 127.0.0.1:18099 to guest port 80: listen tcp 127.0.0.1:18099: bind: address already in use\n", []string{retry}, []string{unlock, otherMac}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			v, fs := started(t, "s5")
			if err := v.SaveState(ctx, "s5"); err != nil {
				t.Fatal(err)
			}
			fs.restoreFail = c.hostLog
			err := v.Start(ctx, "s5")
			if err == nil {
				t.Fatal("start succeeded, want the restore failure")
			}
			for _, w := range append(c.want, "from its saved state", "up --fresh s5") {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("message lacks %q: %v", w, err)
				}
			}
			for _, w := range c.wantNot {
				if strings.Contains(err.Error(), w) {
					t.Errorf("message must not say %q: %v", w, err)
				}
			}
			if st, _ := v.Status(ctx, "s5"); st.State != StateSaved {
				t.Errorf("a failed restore must leave the VM saved, got %s", st.State)
			}
			fs.restoreFail = ""
			if err := v.Start(ctx, "s5"); err != nil {
				t.Errorf("start once the cause is gone: %v", err)
			}
		})
	}
}

func TestVZInterruptedSaveIsIgnoredAndSwept(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	if _, err := v.Create(ctx, spec("s6")); err != nil {
		t.Fatal(err)
	}
	// A state file without a manifest: the process died before the save finished.
	if err := os.MkdirAll(v.savedDir("s6"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v.savedDir("s6"), "state"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, _ := v.Status(ctx, "s6"); st.State == StateSaved {
		t.Fatal("a state without a manifest is not a saved VM")
	}
	if err := v.Start(ctx, "s6"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(v.savedDir("s6")); !os.IsNotExist(err) {
		t.Errorf("leftovers must be swept: %v", err)
	}
}

func TestVZSaveOfAPausedVM(t *testing.T) {
	ctx := context.Background()
	v, _ := started(t, "s7")
	if err := v.Pause(ctx, "s7"); err != nil {
		t.Fatal(err)
	}
	if err := v.SaveState(ctx, "s7"); err != nil {
		t.Fatal(err)
	}
	if st, _ := v.Status(ctx, "s7"); st.State != StateSaved {
		t.Errorf("state = %s", st.State)
	}
}

func TestVZDeleteRemovesSavedState(t *testing.T) {
	ctx := context.Background()
	v, _ := started(t, "s8")
	if err := v.SaveState(ctx, "s8"); err != nil {
		t.Fatal(err)
	}
	if err := v.Delete(ctx, "s8"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(v.store.VMDir("s8")); !os.IsNotExist(err) {
		t.Errorf("vm directory remains: %v", err)
	}
}

func TestVZSaveWaitFailures(t *testing.T) {
	ctx := context.Background()
	v, fs := started(t, "s9")
	fs.stuck = true // the host process never exits
	v.timeouts.stop = 20 * time.Millisecond
	err := v.SaveState(ctx, "s9")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("got %v", err)
	}
	if savedstate.Has(v.savedDir("s9")) {
		t.Error("no manifest may be written while the host process lives")
	}
}

func TestVZMachineDigestIgnoresPortsButNotHardware(t *testing.T) {
	base := vzstore.Spec{CPUs: 2, Memory: 1 << 30, Width: 100, Height: 100}
	a, _ := vzMachineDigest(base)
	withPorts := base
	withPorts.Ports = []vzstore.Forward{{Host: 1, Guest: 2}}
	if b, _ := vzMachineDigest(withPorts); a != b {
		t.Error("port forwards are host-side and must not invalidate a saved state")
	}
	for name, mod := range map[string]func(*vzstore.Spec){
		"cpus": func(s *vzstore.Spec) { s.CPUs = 4 },
		"mem":  func(s *vzstore.Spec) { s.Memory = 2 << 30 },
		"net":  func(s *vzstore.Spec) { s.Network = "none" },
		"disp": func(s *vzstore.Spec) { s.Width = 200 },
		"mnt":  func(s *vzstore.Spec) { s.Mounts = []vzstore.Mount{{Source: "/x"}} },
		"mac":  func(s *vzstore.Spec) { s.MAC = "aa" },
	} {
		c := base
		mod(&c)
		if b, _ := vzMachineDigest(c); a == b {
			t.Errorf("%s change must change the digest", name)
		}
	}
	if got := vzSavedDeps(vzstore.Spec{Kernel: "k", Initrd: "i"}); got[len(got)-2] != "k" || got[len(got)-1] != "i" {
		t.Errorf("boot files must be fingerprinted: %v", got)
	}
}

// A restored guest has its clock stepped; a plain boot does not, and a clock
// that cannot be set warns without failing the start.
func TestVZRestoreStepsTheGuestClock(t *testing.T) {
	ctx := context.Background()
	failingClockCommand(t)
	warns := clockWarnings(t)
	v, _ := started(t, "c1")
	if len(*warns) != 0 {
		t.Fatalf("a boot must not step the clock: %v", *warns)
	}
	if err := v.SaveState(ctx, "c1"); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "c1"); err != nil {
		t.Fatalf("a clock that cannot be set must not fail the start: %v", err)
	}
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "c1") || !strings.Contains((*warns)[0], "no permission") {
		t.Errorf("warnings = %v", *warns)
	}
	if st, _ := v.Status(ctx, "c1"); st.State != StateRunning {
		t.Errorf("state = %s", st.State)
	}
}

func TestVZRestoreWithAWorkingClockStepDoesNotWarn(t *testing.T) {
	ctx := context.Background()
	warns := clockWarnings(t)
	v, _ := started(t, "c2")
	if err := v.SaveState(ctx, "c2"); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "c2"); err != nil {
		t.Fatal(err)
	}
	if len(*warns) != 0 {
		t.Errorf("warnings = %v", *warns)
	}
}
