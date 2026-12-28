package backend

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// vzIntegration returns the real driver, a context for the whole test and the
// definition of a guest by name. It skips unless BACKROOM_VZ_INTEGRATION=1 on
// darwin/arm64, and needs a prepared base image (BACKROOM_VZ_IMAGE, default
// macos:latest) and a signed backroom-vzhost (BACKROOM_VZHOST). Run the tests
// with `make test-vz-integration` on an Apple silicon Mac; CI cannot run them,
// so the pull request reports their result.
func vzIntegration(t *testing.T) (context.Context, Backend, func(name string) config.Config) {
	t.Helper()
	if os.Getenv("BACKROOM_VZ_INTEGRATION") != "1" {
		t.Skip("set BACKROOM_VZ_INTEGRATION=1 to boot real macOS guests")
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("macOS guests need darwin/arm64")
	}
	b, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	ref := os.Getenv("BACKROOM_VZ_IMAGE")
	if ref == "" {
		ref = "macos:latest"
	}
	imgName, imgTag, _ := strings.Cut(ref, ":")
	st, err := vzstore.Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Resolve(imgName, imgTag); err != nil {
		t.Skipf("no prepared base image: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	t.Cleanup(cancel)
	return ctx, b, func(name string) config.Config {
		return config.Config{
			Version: config.CurrentVersion, Name: name,
			Image:     config.ImageRef{Name: imgName, Tag: imgTag},
			Resources: config.Resources{CPUs: 2, Memory: 4 * config.GiB, Disk: 64 * config.GiB},
		}
	}
}

// TestVZIntegrationResumeRightAfterSave holds the ask behind decision 0081: a
// start right after a save works every time, although Apple's service can still
// hold the auxiliary storage. How long it does varies, mostly with the memory
// the guest uses, so the test takes the same lock itself and keeps it for a
// second.
func TestVZIntegrationResumeRightAfterSave(t *testing.T) {
	ctx, b, mk := vzIntegration(t)
	const name = "vzit-save"
	saver, ok := b.(StateSaver)
	if !ok {
		t.Fatal("the vz driver cannot save")
	}
	_ = b.Delete(ctx, name)
	t.Cleanup(func() { _ = b.Delete(context.Background(), name) })
	if _, err := b.Create(ctx, CreateSpec{Config: mk(name)}); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, name); err != nil {
		t.Fatal(err)
	}
	st, err := vzstore.Open()
	if err != nil {
		t.Fatal(err)
	}
	aux, err := os.Open(filepath.Join(st.VMDir(name), vzstore.AuxFile))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = aux.Close() }()
	lock := func() error { return syscall.Flock(int(aux.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) } //nolint:gosec // a file descriptor fits an int
	if err := lock(); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("locking the auxiliary storage of a running guest: %v; the wait before a start looks for a lock that is not there", err)
	}

	res, err := b.Exec(ctx, name, ExecRequest{Command: []string{"sh", "-c", "sleep 99999 >/dev/null 2>&1 & echo $!"}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("background process: %+v %v", res, err)
	}
	pid := strings.TrimSpace(string(res.Stdout))
	if err := saver.SaveState(ctx, name); err != nil {
		skipOnLockedScreen(t, err)
		t.Fatalf("save: %v", err)
	}
	for deadline := time.Now().Add(10 * time.Second); lock() != nil; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the auxiliary storage is still locked 10 s after the save")
		}
	}
	time.AfterFunc(time.Second, func() { _ = syscall.Flock(int(aux.Fd()), syscall.LOCK_UN) }) //nolint:gosec // a file descriptor fits an int
	if err := b.Start(ctx, name); err != nil {
		skipOnLockedScreen(t, err)
		t.Fatalf("start right after the save: %v", err)
	}
	// A guest that booted from its disk instead would not have the process.
	if res, err := b.Exec(ctx, name, ExecRequest{Command: []string{"kill", "-0", pid}}); err != nil || res.ExitCode != 0 {
		t.Errorf("the guest did not continue where it was saved: %+v %v", res, err)
	}
}

// skipOnLockedScreen skips when macOS withheld the key to a saved state, which
// it can do while the Mac's screen is locked.
func skipOnLockedScreen(t *testing.T, err error) {
	t.Helper()
	if strings.Contains(err.Error(), strings.TrimSpace(vzUnlockScreen)) {
		t.Skipf("saving a guest needs an unlocked screen: %v", err)
	}
}

// TestVZIntegration boots real macOS guests.
func TestVZIntegration(t *testing.T) {
	ctx, b, mk := vzIntegration(t)
	names := []string{"vzit-a", "vzit-b", "vzit-c"}
	for _, n := range names {
		_ = b.Stop(ctx, n)
		_ = b.Delete(ctx, n)
	}
	t.Cleanup(func() {
		for _, n := range names {
			_ = b.Stop(context.Background(), n)
			_ = b.Delete(context.Background(), n)
		}
	})

	up := func(name string) error {
		vm, err := b.Create(ctx, CreateSpec{Config: mk(name)})
		if err != nil {
			return err
		}
		return b.Start(ctx, vm.ID)
	}
	if err := up("vzit-a"); err != nil {
		t.Fatalf("up: %v", err)
	}
	if s, err := b.Status(ctx, "vzit-a"); err != nil || s.State != StateRunning {
		t.Fatalf("status: %+v %v", s, err)
	}
	res, err := b.Exec(ctx, "vzit-a", ExecRequest{Command: []string{"sw_vers", "-productName"}})
	if err != nil || res.ExitCode != 0 || !strings.Contains(string(res.Stdout), "macOS") {
		t.Fatalf("exec: %+v %v", res, err)
	}
	if res, err = b.Exec(ctx, "vzit-a", ExecRequest{Command: []string{"sh", "-c", "echo $X; exit 5"}, Env: map[string]string{"X": "v"}}); err != nil || res.ExitCode != 5 || strings.TrimSpace(string(res.Stdout)) != "v" {
		t.Fatalf("exec exit code and env: %+v %v", res, err)
	}
	checkDesktopScreenshot(ctx, t, b, "vzit-a")

	if err := up("vzit-b"); err != nil {
		t.Fatalf("second guest: %v", err)
	}
	if err := up("vzit-c"); !errors.Is(err, vzstore.ErrGuestLimit) {
		t.Fatalf("third guest: want ErrGuestLimit, got %v", err)
	}
	list, err := b.List(ctx)
	if err != nil || len(list) < 2 {
		t.Fatalf("list: %+v %v", list, err)
	}
	if err := b.Stop(ctx, "vzit-b"); err != nil {
		t.Fatalf("stop vzit-b: %v", err)
	}
	checkCleanStop(ctx, t, b, "vzit-a")
	for _, n := range []string{"vzit-b", "vzit-a"} {
		if err := b.Delete(ctx, n); err != nil {
			t.Fatalf("delete %s: %v", n, err)
		}
	}
}

// checkCleanStop stops a macOS guest that has been at its desktop for a while,
// starts it again and reads how the guest recorded the stop. The ask behind
// decision 0080: a few seconds and a shutdown, not a minute and a crash.
func checkCleanStop(ctx context.Context, t *testing.T, b Backend, id string) {
	t.Helper()
	start := time.Now()
	if err := b.Stop(ctx, id); err != nil {
		t.Fatalf("stop %s: %v", id, err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("stopping %s at its desktop took %s", id, took.Round(time.Second))
	}
	if err := b.Start(ctx, id); err != nil {
		t.Fatalf("start %s again: %v", id, err)
	}
	res, err := b.Exec(ctx, id, ExecRequest{Command: []string{"last"}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("last: %+v %v", res, err)
	}
	// The newest session comes first, such as
	// "backroom   console   Sun Dec 27 14:06 - shutdown  (00:00)".
	for line := range strings.Lines(string(res.Stdout)) {
		if !strings.Contains(line, " console ") || strings.Contains(line, "still logged in") {
			continue
		}
		if !strings.Contains(line, "- shutdown ") {
			t.Errorf("the guest did not record a shutdown: %s", line)
		}
		return
	}
	t.Errorf("the guest recorded no finished session:\n%s", res.Stdout)
}

// checkDesktopScreenshot checks that screenshots of a macOS guest show its
// desktop, the right way up, and follow it (decision 0078). The guest signs in
// by itself. Once its screen is lit and stands still, opening and closing the
// Apple menu, in the top left corner, has to change the top half each time.
func checkDesktopScreenshot(ctx context.Context, t *testing.T, b Backend, id string) {
	t.Helper()
	shoot := func() image.Image {
		t.Helper()
		shot, err := b.Screenshot(ctx, id)
		if err != nil {
			t.Fatalf("screenshot: %v", err)
		}
		img, err := png.Decode(bytes.NewReader(shot))
		if err != nil {
			t.Fatalf("screenshot is not a PNG: %v", err)
		}
		return img
	}
	// count returns how many pixels match, in the top and in the bottom half.
	count := func(img image.Image, match func(x, y int) bool) (top, bottom int) {
		r := img.Bounds()
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				switch {
				case !match(x, y):
				case y < (r.Min.Y+r.Max.Y)/2:
					top++
				default:
					bottom++
				}
			}
		}
		return top, bottom
	}
	changed := func(a, b image.Image) (top, bottom int) {
		return count(b, func(x, y int) bool { return a.At(x, y) != b.At(x, y) })
	}

	desktop := shoot()
	for deadline := time.Now().Add(2 * time.Minute); ; {
		time.Sleep(3 * time.Second)
		last := desktop
		desktop = shoot()
		top, bottom := count(desktop, func(x, y int) bool {
			r, g, bl, _ := desktop.At(x, y).RGBA()
			return r|g|bl != 0
		})
		lit, size := top+bottom, desktop.Bounds().Size()
		top, bottom = changed(last, desktop)
		// The boot screen, a logo on black, lights about one pixel in a hundred.
		if lit > size.X*size.Y/2 && top+bottom == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no desktop that stands still: %d of %d pixels are lit and %d still change", lit, size.X*size.Y, top+bottom)
		}
	}

	// One screenshot per step, never a retry: a display that lags behind
	// catches up a little with each screenshot, so a second look hides it.
	last := desktop
	for i, step := range []InputEvent{
		{Kind: "click", X: 50, Y: 27}, {Kind: "key", Keys: "escape"},
		{Kind: "click", X: 50, Y: 27}, {Kind: "key", Keys: "escape"},
	} {
		if err := b.Input(ctx, id, step); err != nil {
			t.Fatalf("step %d, %s: %v", i+1, step.Kind, err)
		}
		time.Sleep(3 * time.Second) // time for the guest to draw
		next := shoot()
		if top, bottom := changed(last, next); top < 10000 || top < 2*bottom {
			t.Fatalf("step %d, %s: the Apple menu changed %d pixels in the top half and %d in the bottom half", i+1, step.Kind, top, bottom)
		}
		last = next
	}
}
