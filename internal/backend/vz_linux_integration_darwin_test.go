package backend

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/paths"
)

// vzLinuxSetup imports the image into a private state directory and returns the
// default driver, the image's reference and its directory. It skips the test
// when no image is given.
func vzLinuxSetup(t *testing.T) (context.Context, Backend, config.ImageRef, string) {
	t.Helper()
	archive := os.Getenv("BACKROOM_VZ_LINUX_IMAGE")
	if archive == "" {
		t.Skip("set BACKROOM_VZ_LINUX_IMAGE to an image bundle archive to boot real Linux guests")
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("Linux guests on vz need darwin/arm64")
	}
	// A private, short home: unix socket paths are limited to about 100 bytes.
	home, err := os.MkdirTemp("/tmp", "bkl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv(paths.EnvHome, home)

	ref := config.ImageRef{Name: "linux", Tag: "arm64"}
	store := image.Store{Root: paths.Images(home)}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	t.Cleanup(cancel)
	if _, err := store.ImportFile(ctx, archive, ref.Name, ref.Tag, ""); err != nil {
		t.Fatalf("import %s: %v", archive, err)
	}
	imgDir, err := store.Resolve(ref)
	if err != nil {
		t.Fatal(err)
	}

	b, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if o, ok := b.(ImageOwner); !ok || o.OwnsImages(config.Config{Image: ref}) {
		t.Fatal("an image in the bundle store must not be treated as a macOS image")
	}
	return ctx, b, ref, imgDir
}

// TestVZLinuxIntegration boots real arm64 Linux guests. It is skipped unless
// BACKROOM_VZ_LINUX_IMAGE names an image bundle archive (see
// images/linux-arm64/build.sh) on darwin/arm64, and needs a signed
// backroom-vzhost (BACKROOM_VZHOST). Run it with `make test-vz-linux-integration`
// on an Apple silicon Mac; CI cannot run it, so the pull request reports its result.
func TestVZLinuxIntegration(t *testing.T) {
	ctx, b, ref, imgDir := vzLinuxSetup(t)
	share := t.TempDir()
	if err := os.WriteFile(filepath.Join(share, "from-host"), []byte("host data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mk := func(name string) config.Config {
		return config.Config{
			Version: config.CurrentVersion, Name: name, Image: ref,
			Resources: config.Resources{CPUs: 2, Memory: config.GiB, Disk: config.GiB},
			Mounts:    []config.Mount{{Source: share, Target: "/mnt/share", ReadOnly: true}},
		}
	}
	names := []string{"vzlx-a", "vzlx-b", "vzlx-c"}
	t.Cleanup(func() {
		for _, n := range names {
			_ = b.Delete(context.Background(), n)
		}
	})
	up := func(name string) {
		t.Helper()
		vm, err := b.Create(ctx, CreateSpec{Config: mk(name), ImagePath: imgDir})
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if err := b.Start(ctx, vm.ID); err != nil {
			t.Fatalf("start %s: %v", name, err)
		}
	}

	up("vzlx-a")
	if s, err := b.Status(ctx, "vzlx-a"); err != nil || s.State != StateRunning {
		t.Fatalf("status: %+v %v", s, err)
	}
	res, err := b.Exec(ctx, "vzlx-a", ExecRequest{Command: []string{"uname", "-sm"}})
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(string(res.Stdout)) != "Linux aarch64" {
		t.Fatalf("exec uname: %+v %v", res, err)
	}
	if res, err = b.Exec(ctx, "vzlx-a", ExecRequest{Command: []string{"sh", "-c", "echo $X; echo oops >&2; exit 5"}, Env: map[string]string{"X": "v"}}); err != nil ||
		res.ExitCode != 5 || strings.TrimSpace(string(res.Stdout)) != "v" || strings.TrimSpace(string(res.Stderr)) != "oops" {
		t.Fatalf("exec exit code, env and stderr: %+v %v", res, err)
	}

	// The display shows the guest console: a screenshot is a PNG with text on it.
	png, err := b.Screenshot(ctx, "vzlx-a")
	if err != nil || !bytes.HasPrefix(png, []byte("\x89PNG")) || len(png) < 5000 {
		t.Fatalf("screenshot: %d bytes, %v", len(png), err)
	}

	// Keyboard input reaches the guest: type into the shell on the display.
	if err := b.Input(ctx, "vzlx-a", InputEvent{Kind: "type", Keys: "echo 'Typed-By>Backroom 42!' > /tmp/typed\n"}); err != nil {
		t.Fatalf("input: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		res, err = b.Exec(ctx, "vzlx-a", ExecRequest{Command: []string{"cat", "/tmp/typed"}})
		if err == nil && strings.TrimSpace(string(res.Stdout)) == "Typed-By>Backroom 42!" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("typed input never reached the guest: %+v %v", res, err)
		}
		time.Sleep(500 * time.Millisecond)
	}

	// Mounts appear under the virtio-fs tag.
	if res, err = b.Exec(ctx, "vzlx-a", ExecRequest{Command: []string{"sh", "-c",
		"mkdir -p /mnt/share && mount -t virtiofs backroom /mnt/share && cat /mnt/share/" + filepath.Base(share) + "/from-host"}}); err != nil || strings.TrimSpace(string(res.Stdout)) != "host data" {
		t.Fatalf("virtiofs mount: %+v %v", res, err)
	}

	// Pause to disk: memory (a tmpfs file, a running process) and the mounted
	// virtio-fs share survive a save and a restore in a new host process.
	if res, err = b.Exec(ctx, "vzlx-a", ExecRequest{Command: []string{"sh", "-c", "echo kept-in-memory > /tmp/saved-marker; (sleep 100000 >/dev/null 2>&1 &); sync"}}); err != nil || res.ExitCode != 0 {
		t.Fatalf("write the marker: %+v %v", res, err)
	}
	saver, ok := b.(StateSaver)
	if !ok {
		t.Fatal("the vz driver must implement StateSaver")
	}
	if err := saver.SaveState(ctx, "vzlx-a"); err != nil {
		t.Fatalf("save: %v", err)
	}
	if s, err := b.Status(ctx, "vzlx-a"); err != nil || s.State != StateSaved {
		t.Fatalf("status after save: %+v %v", s, err)
	}
	if _, err := b.Exec(ctx, "vzlx-a", ExecRequest{Command: []string{"true"}}); !errors.Is(err, ErrSaved) {
		t.Fatalf("exec on a saved VM: %v, want ErrSaved", err)
	}
	if err := b.Start(ctx, "vzlx-a"); err != nil {
		t.Fatalf("start from saved state: %v", err)
	}
	// A mounted virtio-fs share reports stale directory entries after a restore
	// (documented): the guest mounts it again, as it did the first time.
	if res, err = b.Exec(ctx, "vzlx-a", ExecRequest{Command: []string{"sh", "-c",
		"cat /tmp/saved-marker; ps | grep -c 'sleep 100000'; umount /mnt/share; mount -t virtiofs backroom /mnt/share && cat /mnt/share/" + filepath.Base(share) + "/from-host"}}); err != nil ||
		!strings.Contains(string(res.Stdout), "kept-in-memory") || !strings.Contains(string(res.Stdout), "host data") {
		t.Fatalf("after the restore: %+v %v", res, err)
	}

	// Linux guests do not count against Apple's two-macOS-guest limit.
	up("vzlx-b")
	up("vzlx-c")
	list, err := b.List(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("list: %+v %v", list, err)
	}
	for _, n := range names {
		if err := b.Stop(ctx, n); err != nil {
			t.Fatalf("stop %s: %v", n, err)
		}
		if err := b.Delete(ctx, n); err != nil {
			t.Fatalf("delete %s: %v", n, err)
		}
	}
	if list, err = b.List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("list after delete: %+v %v", list, err)
	}
}

// TestVZLinuxIntegrationBranchBesideSource runs a guest that forwards a port and
// its branch at the same time: the branch must not claim the source's host port
// or its address on the NAT network.
func TestVZLinuxIntegrationBranchBesideSource(t *testing.T) {
	ctx, b, ref, imgDir := vzLinuxSetup(t)
	const src, kid = "vzbr-src", "vzbr-kid"
	t.Cleanup(func() {
		for _, n := range []string{kid, src} {
			_ = b.Delete(context.Background(), n)
		}
	})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	c := config.Config{
		Version: config.CurrentVersion, Name: src, Image: ref,
		Resources: config.Resources{CPUs: 2, Memory: config.GiB, Disk: config.GiB},
		Ports:     []config.Port{{Host: config.PortRange{Start: host, End: host}, Guest: config.PortRange{Start: 80, End: 80}}},
	}
	if _, err := b.Create(ctx, CreateSpec{Config: c, ImagePath: imgDir}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := b.Clone(ctx, src, kid); err != nil {
		t.Fatalf("branch: %v", err)
	}
	for _, n := range []string{src, kid} {
		if err := b.Start(ctx, n); err != nil {
			t.Fatalf("start %s: %v", n, err)
		}
	}
	for _, n := range []string{src, kid} {
		if s, err := b.Status(ctx, n); err != nil || s.State != StateRunning {
			t.Fatalf("%s beside the other: %+v %v", n, s, err)
		}
	}
	// guestNet returns the guest's MAC and IPv4 address once DHCP has answered.
	guestNet := func(n string) (mac, ip string) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			res, err := b.Exec(ctx, n, ExecRequest{Command: []string{"sh", "-c",
				"ip addr show dev eth0 | awk '/link\\/ether/{m=$2} /inet /{i=$2} END{print m, i}'"}})
			if f := strings.Fields(string(res.Stdout)); err == nil && len(f) == 2 {
				return f[0], f[1]
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s got no address: %+v %v", n, res, err)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	srcMAC, srcIP := guestNet(src)
	kidMAC, kidIP := guestNet(kid)
	if srcMAC == kidMAC || srcIP == kidIP {
		t.Fatalf("source has %s %s, branch has %s %s; want both to differ", srcMAC, srcIP, kidMAC, kidIP)
	}
}
