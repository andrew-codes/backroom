// Package images tests the shell scripts that build image bundles.
// The tests skip without the tools their script needs.
package images

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/image"
)

func needTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"sh", "qemu-img", "tar", "gzip"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
}

// output runs script and returns everything it printed.
func output(t *testing.T, env []string, script string, args ...string) string {
	t.Helper()
	cmd := exec.Command("sh", append([]string{script}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", script, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// run returns the last line that script printed.
func run(t *testing.T, env []string, script string, args ...string) string {
	t.Helper()
	lines := strings.Split(output(t, env, script, args...), "\n")
	return lines[len(lines)-1]
}

// unpack extracts a tar.gz bundle into a new directory and returns it.
func unpack(t *testing.T, archive string) string {
	t.Helper()
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Name != filepath.Base(h.Name) {
			t.Fatalf("bundle entry %q is not a flat file name", h.Name)
		}
		w, err := os.Create(filepath.Join(dir, h.Name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(w, tr); err != nil { //nolint:gosec // a test disk a few MiB large
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func diskFormat(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command("qemu-img", "info", "--output=json", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		Format string `json:"format"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		t.Fatal(err)
	}
	return info.Format
}

func makeDisk(t *testing.T, format string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "disk."+format)
	if out, err := exec.Command("qemu-img", "create", "-f", format, p, "8M").CombinedOutput(); err != nil {
		t.Fatalf("qemu-img create: %v\n%s", err, out)
	}
	return p
}

// The hyperv backend boots only a bundle whose manifest says disk_format vhdx
// and whose disk really is a VHDX.
func TestWindowsAmd64HyperVBundle(t *testing.T) {
	needTools(t)
	out := filepath.Join(t.TempDir(), "win.tar.gz")
	digest := run(t, nil, "windows-amd64/make-hyperv-bundle.sh", makeDisk(t, "qcow2"), out)
	if !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("digest line = %q", digest)
	}
	dir := unpack(t, out)
	m, err := image.LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m.Arch != "amd64" || m.GuestOS() != image.OSWindows || m.DiskFormat != "vhdx" || m.Disk != "windows.vhdx" {
		t.Fatalf("manifest = %+v", m)
	}
	if got := diskFormat(t, filepath.Join(dir, m.Disk)); got != "vhdx" {
		t.Fatalf("disk format = %s, want vhdx", got)
	}
}

// The Proxmox and libvirt bundle keeps its qcow2 disk, and the arm64 bundle is unchanged.
func TestWindowsBundlesStayQcow2(t *testing.T) {
	needTools(t)
	for name, tc := range map[string]struct{ script, arch string }{
		"amd64": {"windows-amd64/make-bundle.sh", "amd64"},
		"arm64": {"windows-arm64/make-bundle.sh", "arm64"},
	} {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "win.tar.gz")
			run(t, nil, tc.script, makeDisk(t, "vhdx"), out)
			dir := unpack(t, out)
			m, err := image.LoadManifest(dir)
			if err != nil {
				t.Fatal(err)
			}
			if m.Arch != tc.arch || m.DiskFormat != "qcow2" || m.Disk != "windows.qcow2" {
				t.Fatalf("manifest = %+v", m)
			}
			if got := diskFormat(t, filepath.Join(dir, m.Disk)); got != "qcow2" {
				t.Fatalf("disk format = %s, want qcow2", got)
			}
		})
	}
}

func TestWindowsArm64RefusesVHDXBundle(t *testing.T) {
	needTools(t)
	cmd := exec.Command("sh", "windows-arm64/make-bundle.sh", makeDisk(t, "qcow2"), filepath.Join(t.TempDir(), "x.tar.gz"))
	cmd.Env = append(os.Environ(), "BACKROOM_BUNDLE_DISK_FORMAT=vhdx")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "amd64 only") {
		t.Fatalf("want a refusal, got err=%v out=%s", err, out)
	}
}

// writeLinuxBundle makes a bundle shaped like the output of linux-amd64-disk/build.sh.
func writeLinuxBundle(t *testing.T, manifest string) string {
	t.Helper()
	dir := t.TempDir()
	disk := filepath.Join(dir, "root.img")
	if out, err := exec.Command("qemu-img", "create", "-f", "raw", disk, "8M").CombinedOutput(); err != nil {
		t.Fatalf("qemu-img create: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "linux.tar.gz")
	if out, err := exec.Command("tar", "-C", dir, "-czf", archive, "manifest.json", "root.img").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	return archive
}

const linuxManifest = `{
  "schema": 1,
  "arch": "amd64",
  "os": "linux",
  "disk": "root.img",
  "disk_format": "raw"
}
`

func TestLinuxAmd64HyperVBundle(t *testing.T) {
	needTools(t)
	out := filepath.Join(t.TempDir(), "linux-hyperv.tar.gz")
	digest := run(t, nil, "linux-amd64-disk/make-hyperv-bundle.sh", writeLinuxBundle(t, linuxManifest), out)
	if !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("digest line = %q", digest)
	}
	dir := unpack(t, out)
	m, err := image.LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m.Arch != "amd64" || m.GuestOS() != image.OSLinux || m.DiskFormat != "vhdx" || m.Disk != "base.vhdx" || m.Kernel != "" {
		t.Fatalf("manifest = %+v", m)
	}
	if got := diskFormat(t, filepath.Join(dir, m.Disk)); got != "vhdx" {
		t.Fatalf("disk format = %s, want vhdx", got)
	}
}

func TestLinuxAmd64HyperVBundleRefusesOtherBundles(t *testing.T) {
	needTools(t)
	arm := strings.Replace(linuxManifest, `"amd64"`, `"arm64"`, 1)
	for name, archive := range map[string]string{
		"arm64 bundle": writeLinuxBundle(t, arm),
		"not a bundle": filepath.Join(t.TempDir(), "missing.tar.gz"),
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command("sh", "linux-amd64-disk/make-hyperv-bundle.sh", archive, filepath.Join(t.TempDir(), "x.tar.gz"))
			if out, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("want a refusal, got success: %s", out)
			}
		})
	}
}
