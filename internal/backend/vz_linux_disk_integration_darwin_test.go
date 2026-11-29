package backend

import (
	"bytes"
	"context"
	"image/png"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/paths"
)

// TestVZLinuxDiskIntegration boots the disk-backed arm64 Linux image built by
// images/linux-arm64-disk/build.sh on vz and checks what the initramfs image
// cannot: guest files survive snapshot, restore and branch, and an X session
// renders on the display. It is skipped unless BACKROOM_VZ_LINUX_DISK_IMAGE
// names the bundle archive, on darwin/arm64, and needs a signed backroom-vzhost
// (BACKROOM_VZHOST). Run it with `make test-vz-linux-disk-integration`.
func TestVZLinuxDiskIntegration(t *testing.T) {
	archive := os.Getenv("BACKROOM_VZ_LINUX_DISK_IMAGE")
	if archive == "" {
		t.Skip("set BACKROOM_VZ_LINUX_DISK_IMAGE to the disk-backed image bundle archive")
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("Linux guests on vz need darwin/arm64")
	}
	home, err := os.MkdirTemp("/tmp", "bkd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv(paths.EnvHome, home)

	ref := config.ImageRef{Name: "linuxdisk", Tag: "arm64"}
	store := image.Store{Root: paths.Images(home)}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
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

	names := []string{"vzdk-a", "vzdk-b"}
	t.Cleanup(func() {
		for _, n := range names {
			_ = b.Stop(context.Background(), n)
			_ = b.Delete(context.Background(), n)
		}
	})
	vm, err := b.Create(ctx, CreateSpec{ImagePath: imgDir, Config: config.Config{
		Version: config.CurrentVersion, Name: names[0], Image: ref,
		Resources: config.Resources{CPUs: 2, Memory: 2 * config.GiB, Disk: 6 * config.GiB},
	}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := b.Start(ctx, vm.ID); err != nil {
		t.Fatalf("start: %v", err)
	}
	sh := func(id, script string) string {
		t.Helper()
		res, err := b.Exec(ctx, id, ExecRequest{Command: []string{"sh", "-c", script}})
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("exec %q on %s: %+v %v", script, id, res, err)
		}
		return strings.TrimSpace(string(res.Stdout))
	}

	// A real disk: root is an ext4 partition on a virtio disk, grown to the VM's 6 GiB.
	if got := sh(names[0], "findmnt -n -o FSTYPE,SOURCE /"); got != "ext4 /dev/vda2" {
		t.Fatalf("root filesystem = %q", got)
	}
	if got := sh(names[0], "df -BG --output=size / | tail -n 1"); got != "6G" && got != "5G" {
		t.Fatalf("root size after growroot = %q, want about 6G", got)
	}

	// The display stack: Xorg and the session's xterm come up, and the
	// screenshot shows the session's background colour (#2d4a6b), which the
	// text console never draws.
	deadline := time.Now().Add(60 * time.Second)
	for sh(names[0], "pgrep -x Xorg >/dev/null && pgrep -x xterm >/dev/null && echo up || echo down") != "up" {
		if time.Now().After(deadline) {
			t.Fatal("Xorg and xterm did not start")
		}
		time.Sleep(time.Second)
	}
	time.Sleep(2 * time.Second)
	shot, err := b.Screenshot(ctx, names[0])
	if err != nil {
		t.Fatalf("screenshot: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(shot))
	if err != nil {
		t.Fatalf("screenshot is not a PNG: %v", err)
	}
	r, g, bl, _ := img.At(img.Bounds().Dx()-40, img.Bounds().Dy()-40).RGBA()
	if r>>8 != 0x2d || g>>8 != 0x4a || bl>>8 != 0x6b {
		t.Fatalf("screenshot corner = #%02x%02x%02x, want the X session background #2d4a6b", r>>8, g>>8, bl>>8)
	}

	// State across snapshot, restore and branch.
	sh(names[0], "echo before-snapshot > /root/state.txt; sync")
	if err := b.Stop(ctx, names[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx, names[0], "s1"); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if err := b.Start(ctx, vm.ID); err != nil {
		t.Fatal(err)
	}
	sh(names[0], "echo changed > /root/state.txt; echo late > /root/late.txt; sync")
	if err := b.Stop(ctx, names[0]); err != nil {
		t.Fatal(err)
	}
	if err := b.Restore(ctx, names[0], "s1"); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if err := b.Start(ctx, vm.ID); err != nil {
		t.Fatal(err)
	}
	if got := sh(names[0], "cat /root/state.txt; test -e /root/late.txt && echo LATE-PRESENT || true"); got != "before-snapshot" {
		t.Fatalf("after restore: %q, want the snapshot's file and no post-snapshot write", got)
	}
	if err := b.Stop(ctx, names[0]); err != nil {
		t.Fatal(err)
	}
	br, err := b.Clone(ctx, names[0], names[1])
	if err != nil {
		t.Fatalf("branch: %v", err)
	}
	if err := b.Start(ctx, br.ID); err != nil {
		t.Fatal(err)
	}
	if got := sh(names[1], "cat /root/state.txt"); got != "before-snapshot" {
		t.Fatalf("branch state = %q, want before-snapshot", got)
	}
}
