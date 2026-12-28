//go:build !windows

package vzhost

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/savedstate"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// The intent behind these tests: a pulled image goes to ready without anyone
// retrying, and `resume` right after `pause --save` starts the VM every time
// (decision 0081). Apple's service can still hold the lock on the auxiliary
// storage when the pull or the save returns, and a start in that moment fails.
// Each test runs every way a macOS guest starts.

var macStarts = []string{"provision", "prepare", "run", "run --restore"}

// startArgs makes dir ready for the start and returns its arguments.
func startArgs(t *testing.T, start, dir string) []string {
	t.Helper()
	switch start {
	case "provision":
		return provisionArgs(dir, "backroom", "Backroom Guest")
	case "prepare":
		return []string{"prepare", "--image", dir, "--share", t.TempDir()}
	}
	args := []string{"run", "--dir", dir}
	if start == "run --restore" {
		saved := vzstore.SavedPath(dir)
		if err := savedstate.Write(saved, savedstate.Manifest{Driver: "vz", State: vzstore.SavedStateFile}); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--restore", filepath.Join(saved, vzstore.SavedStateFile))
	}
	return args
}

// lockAux locks the auxiliary storage of dir the way Apple's service does, and
// returns the release.
func lockAux(t *testing.T, dir string) func() {
	t.Helper()
	f, err := os.Create(filepath.Join(dir, vzstore.AuxFile)) //nolint:gosec // under the test's image dir
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { //nolint:gosec // a file descriptor fits an int
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return func() { _ = f.Close() }
}

// lockingFW fails a start on a locked auxiliary storage, as the framework does,
// and otherwise counts it and stops there.
type lockingFW struct {
	*fakeFW
	started int
}

func (l *lockingFW) Boot(dir string, _ vzstore.Spec, _ string, _ func() error) (Machine, error) {
	f, err := os.Open(filepath.Join(dir, vzstore.AuxFile)) //nolint:gosec // under the test's image dir
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { //nolint:gosec // a file descriptor fits an int
		return nil, errors.New("Failed to lock auxiliary storage.") //nolint:revive,staticcheck // Apple's words
	}
	l.started++
	return nil, errSpyStop
}

func (l *lockingFW) BootProvisioned(dir string, sp vzstore.Spec, _ Account) (Machine, error) {
	return l.Boot(dir, sp, "", nil)
}

// checkNotStarted checks that a start that was given up left everything for the
// next one: no guest, the image's only first start, and the saved state.
func checkNotStarted(t *testing.T, fw *lockingFW, start, dir string) {
	t.Helper()
	if fw.started != 0 || booted(t, dir) {
		t.Errorf("guest started %d times, image recorded as started: %v", fw.started, booted(t, dir))
	}
	if start == "run --restore" && !savedstate.Has(vzstore.SavedPath(dir)) {
		t.Error("the saved state is gone")
	}
}

func TestEveryStartWaitsForTheAuxiliaryStorageLock(t *testing.T) {
	for _, start := range macStarts {
		t.Run(start, func(t *testing.T) {
			env, _, errb, _, _ := testEnv()
			env.Getenv = func(string) string { return "s3cretpassw0rd" }
			dir := imageDir(t, "27.2.0")
			release := lockAux(t, dir)
			fw := &lockingFW{fakeFW: &fakeFW{host: "27.3"}}
			args := startArgs(t, start, dir)
			done := make(chan int)
			go func() { done <- Main(fw, env, args) }()

			select {
			case <-done:
				t.Fatalf("gave up or started while the lock was held: %s", errb.String())
			case <-time.After(100 * time.Millisecond):
			}
			if booted(t, dir) {
				t.Error("recorded as started while still waiting")
			}
			release()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("still waiting after the lock was released")
			}
			if fw.started != 1 {
				t.Errorf("guest started %d times: %s", fw.started, errb.String())
			}
		})
	}
}

func TestEveryStartGivesUpOnALockThatStays(t *testing.T) {
	for _, start := range macStarts {
		t.Run(start, func(t *testing.T) {
			env, _, errb, _, _ := testEnv()
			env.Getenv = func(string) string { return "s3cretpassw0rd" }
			env.LockWait = 50 * time.Millisecond
			dir := imageDir(t, "27.2.0")
			lockAux(t, dir)
			fw := &lockingFW{fakeFW: &fakeFW{host: "27.3"}}

			code := Main(fw, env, startArgs(t, start, dir))

			want := filepath.Join(dir, vzstore.AuxFile) + " is still locked after 50ms"
			if code != 1 || !strings.Contains(errb.String(), want) {
				t.Errorf("code %d, err %q", code, errb.String())
			}
			checkNotStarted(t, fw, start, dir)
		})
	}
}

func TestASignalEndsTheWaitForTheLock(t *testing.T) {
	for _, start := range macStarts {
		t.Run(start, func(t *testing.T) {
			env, _, errb, sig, _ := testEnv()
			env.Getenv = func(string) string { return "s3cretpassw0rd" }
			dir := imageDir(t, "27.2.0")
			lockAux(t, dir)
			fw := &lockingFW{fakeFW: &fakeFW{host: "27.3"}}
			args := startArgs(t, start, dir)
			done := make(chan int)
			go func() { done <- Main(fw, env, args) }()

			sig <- os.Interrupt

			select {
			case code := <-done:
				if code != 1 || !strings.Contains(errb.String(), "interrupted while waiting") {
					t.Errorf("code %d, err %q", code, errb.String())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the signal did not end the wait")
			}
			checkNotStarted(t, fw, start, dir)
		})
	}
}
