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

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// bundle writes an image bundle with the given manifest and files (name to
// content) and returns its directory.
func bundle(t *testing.T, manifest string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, image.ManifestFile), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

const (
	directManifest = `{"schema":1,"arch":"arm64","kernel":"vmlinux","initrd":"initrd.img","cmdline":"console=hvc0 rdinit=/init -- -vsock-port 1024"}`
	efiManifest    = `{"schema":1,"arch":"arm64","disk":"root.img","disk_format":"raw"}`
)

func linuxSpec(name, dir string) CreateSpec {
	cs := spec(name)
	cs.Config.Image = config.ImageRef{Name: "debian", Tag: "arm64"}
	cs.Config.Mounts = nil
	cs.ImagePath = dir
	return cs
}

func TestVZCreateLinuxDirectBoot(t *testing.T) {
	v, _ := fixture(t, true)
	dir := bundle(t, directManifest, map[string]string{"vmlinux": "K", "initrd.img": "I"})
	vm, err := v.Create(context.Background(), linuxSpec("lx", dir))
	if err != nil || vm.ID != "lx" {
		t.Fatalf("create: %+v, %v", vm, err)
	}
	sp, err := v.store.LoadSpec("lx")
	if err != nil {
		t.Fatal(err)
	}
	if !sp.Linux() || sp.Kernel != vzstore.KernelFile || sp.Initrd != vzstore.InitrdFile || sp.Image != "debian:arm64" ||
		sp.Cmdline != "console=hvc0 rdinit=/init -- -vsock-port 1024" || sp.Width != linuxWidth || sp.Height != linuxHeight {
		t.Errorf("spec: %+v", sp)
	}
	vmDir := v.store.VMDir("lx")
	for name, want := range map[string]string{vzstore.KernelFile: "K", vzstore.InitrdFile: "I"} {
		if b, err := os.ReadFile(filepath.Join(vmDir, name)); err != nil || string(b) != want {
			t.Errorf("%s: %q, %v", name, b, err)
		}
	}
	for _, name := range []string{vzstore.DiskFile, vzstore.AuxFile, vzstore.HWModelFile, vzstore.MachineIDFile} {
		if fileExists(filepath.Join(vmDir, name)) {
			t.Errorf("a Linux guest has no %s", name)
		}
	}
}

func TestVZCreateLinuxDiskBootGrowsDisk(t *testing.T) {
	v, _ := fixture(t, true)
	dir := bundle(t, efiManifest, map[string]string{"root.img": "ROOT"})
	cs := linuxSpec("lx", dir)
	cs.Config.Resources.Disk = 1 << 20
	cs.Config.Mounts = []config.Mount{{Source: ".", Target: "/work", ReadOnly: true}}
	if _, err := v.Create(context.Background(), cs); err != nil {
		t.Fatal(err)
	}
	sp, _ := v.store.LoadSpec("lx")
	if sp.Kernel != "" || len(sp.Mounts) != 1 || !sp.Mounts[0].ReadOnly || !filepath.IsAbs(sp.Mounts[0].Source) {
		t.Errorf("spec: %+v", sp)
	}
	disk := filepath.Join(v.store.VMDir("lx"), vzstore.DiskFile)
	if fi, err := os.Stat(disk); err != nil || fi.Size() != 1<<20 {
		t.Fatalf("disk must grow to the configured size: %v, %v", fi, err)
	}
	// The base image is untouched.
	if fi, _ := os.Stat(filepath.Join(dir, "root.img")); fi.Size() != 4 {
		t.Errorf("base disk changed: %d", fi.Size())
	}

	// A configured size below the image's leaves the disk alone.
	cs = linuxSpec("small", dir)
	cs.Config.Resources.Disk = 2
	if _, err := v.Create(context.Background(), cs); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Join(v.store.VMDir("small"), vzstore.DiskFile)); fi.Size() != 4 {
		t.Errorf("a disk is never shrunk: %d", fi.Size())
	}
}

func TestVZCreateLinuxKernelWithDisk(t *testing.T) {
	v, _ := fixture(t, true)
	dir := bundle(t, `{"schema":1,"arch":"arm64","kernel":"vmlinux","disk":"root.img","disk_format":"raw"}`,
		map[string]string{"vmlinux": "K", "root.img": "ROOT"})
	if _, err := v.Create(context.Background(), linuxSpec("lx", dir)); err != nil {
		t.Fatal(err)
	}
	sp, _ := v.store.LoadSpec("lx")
	if sp.Kernel == "" || sp.Initrd != "" || !fileExists(filepath.Join(v.store.VMDir("lx"), vzstore.DiskFile)) {
		t.Errorf("spec: %+v", sp)
	}
}

func TestVZCreateLinuxRejects(t *testing.T) {
	v, fs := fixture(t, true)
	ctx := context.Background()
	files := map[string]string{"vmlinux": "K", "initrd.img": "I", "root.img": "R", "w.vhdx": "W", "w.qcow2": "Q"}
	cases := []struct {
		name, manifest, want string
	}{
		{"windows", `{"schema":1,"arch":"arm64","os":"windows","disk":"w.qcow2","disk_format":"qcow2"}`, "backend: qemu"},
		{"amd64", `{"schema":1,"arch":"amd64","kernel":"vmlinux"}`, "arm64 Linux guests"},
		{"qcow2", `{"schema":1,"arch":"arm64","disk":"w.qcow2","disk_format":"qcow2"}`, "raw disks only"},
		{"invalid", `{"schema":2}`, "invalid image manifest"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := v.Create(ctx, linuxSpec("rej", bundle(t, c.manifest, files)))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, err)
			}
			if _, serr := v.store.LoadSpec("rej"); serr == nil {
				t.Error("a rejected VM must not be left behind")
			}
		})
	}

	dir := bundle(t, directManifest, files)
	fs.cloneErr = errors.New("no space")
	if _, err := v.Create(ctx, linuxSpec("rej", dir)); err == nil || !strings.Contains(err.Error(), "clone vmlinux: no space") {
		t.Errorf("clone failure: %v", err)
	}
	fs.cloneErr = nil
	if _, err := os.Stat(v.store.VMDir("rej")); err == nil {
		t.Error("a failed create must remove its directory")
	}

	cs := linuxSpec("rej", dir)
	cs.Config.Mounts = []config.Mount{{Source: "."}}
	if _, err := v.Create(ctx, cs); err != nil {
		t.Fatalf("mounts are accepted: %v", err)
	}

	long := linuxSpec(strings.Repeat("n", 63), dir)
	v.store.Root = filepath.Join(v.store.Root, strings.Repeat("d", 40))
	if _, err := v.Create(ctx, long); err == nil || !strings.Contains(err.Error(), "socket path") {
		t.Errorf("long socket path: %v", err)
	}
}

func TestVZCreateLinuxDiskCloneFailure(t *testing.T) {
	v, fs := fixture(t, true)
	dir := bundle(t, efiManifest, map[string]string{"root.img": "R"})
	fs.cloneErr = errors.New("boom")
	if _, err := v.Create(context.Background(), linuxSpec("lx", dir)); err == nil || !strings.Contains(err.Error(), "clone root.img") {
		t.Errorf("%v", err)
	}
}

func TestVZCreateLinuxInitrdCloneFailure(t *testing.T) {
	v, _ := fixture(t, true)
	// The manifest names an initramfs; remove it after the manifest was written
	// so cloning it fails.
	dir := bundle(t, directManifest, map[string]string{"vmlinux": "K", "initrd.img": "I"})
	v.sys = &removingSys{fakeSys: v.sys.(*fakeSys), remove: filepath.Join(dir, "initrd.img")}
	if _, err := v.Create(context.Background(), linuxSpec("lx", dir)); err == nil || !strings.Contains(err.Error(), "clone initrd.img") {
		t.Errorf("%v", err)
	}
}

// removingSys deletes a file when the kernel is cloned, to fail the next clone.
type removingSys struct {
	*fakeSys
	remove string
}

func (r *removingSys) Clone(src, dst string) error {
	if filepath.Base(src) == "vmlinux" {
		_ = os.Remove(r.remove)
	}
	return r.fakeSys.Clone(src, dst)
}

func TestVZCreateLinuxMissingDiskFile(t *testing.T) {
	v, _ := fixture(t, true)
	dir := bundle(t, efiManifest, map[string]string{"root.img": "R"})
	if err := os.Remove(filepath.Join(dir, "root.img")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Create(context.Background(), linuxSpec("lx", dir)); err == nil {
		t.Error("a bundle missing its disk must not create a VM")
	}
	if _, serr := v.store.LoadSpec("lx"); serr == nil {
		t.Error("a rejected VM must not be left behind")
	}
}

func TestGrowDiskStatError(t *testing.T) {
	if err := growDisk(filepath.Join(t.TempDir(), "none"), 10); err == nil {
		t.Error("a missing disk is an error")
	}
}

func TestVZLinuxLifecycle(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	dir := bundle(t, directManifest, map[string]string{"vmlinux": "K", "initrd.img": "I"})
	if _, err := v.Create(ctx, linuxSpec("lx", dir)); err != nil {
		t.Fatal(err)
	}
	if st, err := v.Status(ctx, "lx"); err != nil || st.State != StateCreated {
		t.Fatalf("status before start: %+v, %v", st, err)
	}
	if err := v.Start(ctx, "lx"); err != nil {
		t.Fatal(err)
	}
	if st, err := v.Status(ctx, "lx"); err != nil || st.State != StateRunning {
		t.Fatalf("status: %+v, %v", st, err)
	}
	if res, err := v.Exec(ctx, "lx", ExecRequest{Command: []string{"sh", "-c", "exit 3"}}); err != nil || res.ExitCode != 3 {
		t.Fatalf("exec: %+v, %v", res, err)
	}
	if png, err := v.Screenshot(ctx, "lx"); err != nil || len(png) == 0 {
		t.Fatalf("screenshot: %v", err)
	}
	if err := v.Input(ctx, "lx", InputEvent{Kind: "type", Keys: "ls"}); err != nil {
		t.Fatal(err)
	}
	if err := v.Delete(ctx, "lx"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Status(ctx, "lx"); !errors.Is(err, ErrNotFound) {
		t.Errorf("after delete: %v", err)
	}
}

// Apple's two-guest limit is for macOS guests only: Linux guests neither
// count toward it nor are refused by it.
func TestVZLinuxGuestsAreNotLimited(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, false)
	dir := bundle(t, directManifest, map[string]string{"vmlinux": "K", "initrd.img": "I"})
	for _, n := range []string{"m1", "m2"} {
		if _, err := v.Create(ctx, spec(n)); err != nil {
			t.Fatal(err)
		}
		if err := v.Start(ctx, n); err != nil {
			t.Fatalf("start %s: %v", n, err)
		}
	}
	if _, err := v.Create(ctx, spec("m3")); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "m3"); !errors.Is(err, vzstore.ErrGuestLimit) {
		t.Fatalf("a third macOS guest: %v", err)
	}
	if !strings.Contains(v.Start(ctx, "m3").Error(), "m1, m2") {
		t.Error("the limit error lists the running macOS guests")
	}
	v.timeouts.agentReady = 50 * time.Millisecond
	for _, n := range []string{"l1", "l2", "l3"} {
		if _, err := v.Create(ctx, linuxSpec(n, dir)); err != nil {
			t.Fatal(err)
		}
		// The fake guest has no agent here; only the limit matters.
		if err := v.Start(ctx, n); err != nil && errors.Is(err, vzstore.ErrGuestLimit) {
			t.Fatalf("a Linux guest was refused by the macOS limit: %v", err)
		}
	}
	// Running Linux guests do not use up macOS slots either.
	if err := v.Stop(ctx, "m1"); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "m3"); err != nil {
		t.Fatalf("a macOS slot is free again: %v", err)
	}
	for _, n := range []string{"m2", "m3", "l1", "l2", "l3"} {
		_ = v.Stop(ctx, n)
	}
}

func TestVZLinuxAgentNeverAnswers(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, false)
	dir := bundle(t, directManifest, map[string]string{"vmlinux": "K", "initrd.img": "I"})
	if _, err := v.Create(ctx, linuxSpec("lx", dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v.store.VMDir("lx"), vzstore.ConsoleFile), []byte("kernel panic: no init\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := v.Start(ctx, "lx")
	if err == nil || !strings.Contains(err.Error(), "-vsock-port 1024") || !strings.Contains(err.Error(), "kernel panic: no init") || !strings.Contains(err.Error(), "backroom down lx") {
		t.Fatalf("a Linux guest that boots without an agent must say how to fix it and show its console: %v", err)
	}
	_ = v.Stop(ctx, "lx")
}

func TestVZConsoleTail(t *testing.T) {
	v, _ := fixture(t, true)
	if err := os.MkdirAll(v.store.VMDir("c"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := v.consoleTail("c"); got != "" {
		t.Errorf("no console yet: %q", got)
	}
	long := strings.Repeat("x", 3000) + "END"
	if err := os.WriteFile(filepath.Join(v.store.VMDir("c"), vzstore.ConsoleFile), []byte(long), 0o600); err != nil {
		t.Fatal(err)
	}
	got := v.consoleTail("c")
	if !strings.HasPrefix(got, "\nguest console:\n") || !strings.HasSuffix(got, "END") || len(got) > 2100 {
		t.Errorf("tail: %d bytes", len(got))
	}
}

func TestVZOwnsImagesWithBundleStore(t *testing.T) {
	v, _ := fixture(t, true)
	mac := config.Config{Image: config.ImageRef{Name: "macos", Tag: "latest"}}
	lin := config.Config{Image: config.ImageRef{Name: "debian", Tag: "arm64"}}
	v.hasBundle = func(ref config.ImageRef) bool { return ref.Name == "debian" }
	if !v.OwnsImages(mac) {
		t.Error("an image in the vz store is the driver's own")
	}
	if v.OwnsImages(lin) {
		t.Error("an image only in the bundle store is resolved by the CLI")
	}
	if !v.OwnsImages(config.Config{Image: config.ImageRef{Name: "nowhere", Tag: "x"}}) {
		t.Error("an unknown image stays with the driver, which explains where images come from")
	}
	if v.OwnsImages(config.Config{Image: config.ImageRef{Name: "localhost:5000/t/img", Tag: "1"}}) {
		t.Error("a registry image missing from the stores is pulled by the CLI")
	}
}

func TestVZCreateMissingImageExplainsBothSources(t *testing.T) {
	v, _ := fixture(t, true)
	cs := spec("x")
	cs.Config.Image = config.ImageRef{Name: "nowhere", Tag: "x"}
	_, err := v.Create(context.Background(), cs)
	if err == nil || !strings.Contains(err.Error(), "docs/backends/macos.md") || !strings.Contains(err.Error(), "linux-on-macos.md") {
		t.Errorf("%v", err)
	}
}

func TestVZCreateLinuxRecordsNetworkMode(t *testing.T) {
	v, _ := fixture(t, true)
	dir := bundle(t, directManifest, map[string]string{"vmlinux": "K", "initrd.img": "I"})
	cs := linuxSpec("lx", dir)
	cs.Config.Network.Mode = "none"
	if _, err := v.Create(context.Background(), cs); err != nil {
		t.Fatal(err)
	}
	if sp, err := v.store.LoadSpec("lx"); err != nil || sp.Network != "none" {
		t.Errorf("spec network = %q, %v", sp.Network, err)
	}
}
