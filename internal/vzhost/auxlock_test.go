//go:build !windows

package vzhost

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/vzstore"
)

// The intent behind these tests: a pulled image goes to ready without anyone
// retrying. The restore can still hold the lock on the auxiliary storage when
// the pull returns, and a start in that moment fails.

// lockAux locks the auxiliary storage of dir the way the restore does, and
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

func firstStartArgs(t *testing.T, command, dir string) []string {
	t.Helper()
	if command == "prepare" {
		return []string{"prepare", "--image", dir, "--share", t.TempDir()}
	}
	return provisionArgs(dir, "backroom", "Backroom Guest")
}

func TestAFirstStartWaitsForTheAuxiliaryStorageLock(t *testing.T) {
	for _, command := range []string{"provision", "prepare"} {
		env, _, errb, _, _ := testEnv()
		env.Getenv = func(string) string { return "s3cretpassw0rd" }
		dir := imageDir(t, "27.2.0")
		release := lockAux(t, dir)
		fw := &startSpy{fakeFW: &fakeFW{host: "27.3"}, t: t, err: errSpyStop}
		done := make(chan int)
		go func() { done <- Main(fw, env, firstStartArgs(t, command, dir)) }()

		select {
		case <-done:
			t.Fatalf("%s: gave up or started while the lock was held: %s", command, errb.String())
		case <-time.After(100 * time.Millisecond):
		}
		if booted(t, dir) {
			t.Errorf("%s: recorded as started while still waiting", command)
		}
		release()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: still waiting after the lock was released", command)
		}
		if !fw.recorded {
			t.Errorf("%s: the guest was not started: %s", command, errb.String())
		}
	}
}

func TestAFirstStartGivesUpOnALockThatStays(t *testing.T) {
	env, _, errb, _, _ := testEnv()
	env.Getenv = func(string) string { return "s3cretpassw0rd" }
	env.LockWait = 50 * time.Millisecond
	dir := imageDir(t, "27.2.0")
	lockAux(t, dir)
	fw := &fakeFW{host: "27.3"}

	code := Main(fw, env, firstStartArgs(t, "provision", dir))

	want := filepath.Join(dir, vzstore.AuxFile) + " is still locked after 50ms"
	if code != 1 || !strings.Contains(errb.String(), want) {
		t.Errorf("code %d, err %q", code, errb.String())
	}
	if fw.account != nil || booted(t, dir) {
		t.Error("the guest was started on a locked image")
	}
}

func TestASignalEndsTheWaitForTheLock(t *testing.T) {
	env, _, errb, sig, _ := testEnv()
	env.Getenv = func(string) string { return "s3cretpassw0rd" }
	dir := imageDir(t, "27.2.0")
	lockAux(t, dir)
	fw := &fakeFW{host: "27.3"}
	done := make(chan int)
	go func() { done <- Main(fw, env, firstStartArgs(t, "provision", dir)) }()

	sig <- os.Interrupt

	select {
	case code := <-done:
		if code != 1 || !strings.Contains(errb.String(), "interrupted while waiting") {
			t.Errorf("code %d, err %q", code, errb.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the signal did not end the wait")
	}
	if fw.account != nil || booted(t, dir) {
		t.Error("the guest was started after the signal")
	}
}
