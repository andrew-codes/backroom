package images

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/image"
)

const (
	busyboxBinary  = "usr/bin/busybox"
	busyboxSetting = "usr/share/initramfs-tools/conf-hooks.d/busybox"
	settingText    = "BUSYBOXDIR=/bin\n"
	elfBinary      = "\x7fELF\x02\x01\x01 stand-in busybox"
)

// deb packs files into a Debian package holding only its data archive, the one
// member the script unpacks.
func deb(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var data bytes.Buffer
	gz := gzip.NewWriter(&data)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: "./" + name, Mode: 0o755, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "!<arch>\n%-16s%-12d%-6d%-6d%-8s%-10d`\n", "data.tar.gz", 0, 0, 0, "100644", data.Len())
	out.Write(data.Bytes())
	if data.Len()%2 == 1 { // ar members start on even offsets
		out.WriteByte('\n')
	}
	return out.Bytes()
}

func xz(t *testing.T, body string) []byte {
	t.Helper()
	cmd := exec.Command("xz", "-c")
	cmd.Stdin = strings.NewReader(body)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("xz: %v", err)
	}
	return out
}

// debianMirror serves an arm64 Debian archive with a stand-in kernel package
// and a busybox-static package made of the given files.
func debianMirror(t *testing.T, busybox map[string]string) string {
	t.Helper()
	const kdir = "usr/lib/modules/6-arm64/kernel/"
	module := string(xz(t, "depends=\x00"))
	kernel := map[string]string{"boot/vmlinuz-6-arm64": "stand-in kernel"}
	for _, m := range []string{
		"vsock", "vmw_vsock_virtio_transport_common", "vmw_vsock_virtio_transport", "virtio_blk", "virtio_net",
		"virtio-gpu", "xhci-pci", "usbhid", "hid-generic", "9pnet_virtio", "9p",
	} {
		kernel[kdir+m+".ko.xz"] = module
	}
	files := map[string][]byte{}
	packages := "Package: linux-image-arm64\nDepends: linux-image-6-arm64 (= 6)\n\n"
	for pkg, body := range map[string][]byte{
		"linux-image-6-arm64": deb(t, kernel),
		"busybox-static":      deb(t, busybox),
	} {
		files["/pool/"+pkg+".deb"] = body
		packages += fmt.Sprintf("Package: %s\nFilename: pool/%s.deb\nSHA256: %x\n\n", pkg, pkg, sha256.Sum256(body))
	}
	files["/dists/stable/main/binary-arm64/Packages.xz"] = xz(t, packages)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// buildLinuxArm64 runs the script against a mirror serving that busybox package.
func buildLinuxArm64(t *testing.T, busybox map[string]string) (bundle, output string, err error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the script builds on macOS and Linux")
	}
	for _, tool := range []string{"sh", "curl", "ar", "tar", "xz", "cpio", "gzip", "awk", "od"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	agent := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(agent, []byte("stand-in agent"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle = filepath.Join(t.TempDir(), "linux.tar.gz")
	cmd := exec.Command("sh", "linux-arm64/build.sh", bundle)
	cmd.Env = append(os.Environ(), "AGENT="+agent, "DEBIAN_SUITE=stable", "DEBIAN_MIRROR="+debianMirror(t, busybox))
	out, err := cmd.CombinedOutput()
	return bundle, string(out), err
}

// /init runs under bin/busybox, so a guest whose bin/busybox is not the real
// binary panics at boot.
func TestLinuxArm64InitramfsHasBusyboxBinary(t *testing.T) {
	bundle, out, err := buildLinuxArm64(t, map[string]string{busyboxBinary: elfBinary, busyboxSetting: settingText})
	if err != nil {
		t.Fatalf("build.sh: %v\n%s", err, out)
	}
	dir := unpack(t, bundle)
	m, err := image.LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	cmd := exec.Command("sh", "-c", `gzip -dc "$1" | cpio -id`, "sh", filepath.Join(dir, m.Initrd))
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("unpack the initramfs: %v\n%s", err, out)
	}
	got, err := os.ReadFile(filepath.Join(root, "bin", "busybox"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != elfBinary {
		t.Fatalf("bin/busybox = %q, want the package's %s", got, busyboxBinary)
	}
}

func TestLinuxArm64RefusesPackageWithoutBusyboxBinary(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"only the setting": {busyboxSetting: settingText},
		"not a binary":     {busyboxBinary: "#!/bin/sh\n", busyboxSetting: settingText},
	} {
		t.Run(name, func(t *testing.T) {
			bundle, out, err := buildLinuxArm64(t, files)
			if err == nil || !strings.Contains(out, "no ELF binary at usr/bin/busybox") {
				t.Fatalf("want a refusal that names the missing binary, got err=%v out=%s", err, out)
			}
			if _, err := os.Stat(bundle); !os.IsNotExist(err) {
				t.Fatalf("a refused build left a bundle: %v", err)
			}
		})
	}
}
