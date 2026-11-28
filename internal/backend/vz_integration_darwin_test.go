package backend

import (
	"bytes"
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// TestVZIntegration boots real macOS guests. It is skipped unless
// BACKROOM_VZ_INTEGRATION=1 on darwin/arm64, and needs a prepared base image
// (BACKROOM_VZ_IMAGE, default macos:latest) and a signed backroom-vzhost
// (BACKROOM_VZHOST). Run it with `make test-vz-integration`. The self-hosted
// Mac runner runs it from .github/workflows/vz-integration.yml; it must never
// run for fork pull requests.
func TestVZIntegration(t *testing.T) {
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
	defer cancel()
	mk := func(name string) config.Config {
		return config.Config{
			Version: config.CurrentVersion, Name: name,
			Image:     config.ImageRef{Name: imgName, Tag: imgTag},
			Resources: config.Resources{CPUs: 2, Memory: 4 * config.GiB, Disk: 64 * config.GiB},
		}
	}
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
	png, err := b.Screenshot(ctx, "vzit-a")
	if err != nil || !bytes.HasPrefix(png, []byte("\x89PNG")) {
		t.Fatalf("screenshot: %d bytes, %v", len(png), err)
	}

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
	for _, n := range []string{"vzit-b", "vzit-a"} {
		if err := b.Stop(ctx, n); err != nil {
			t.Fatalf("stop %s: %v", n, err)
		}
		if err := b.Delete(ctx, n); err != nil {
			t.Fatalf("delete %s: %v", n, err)
		}
	}
}
