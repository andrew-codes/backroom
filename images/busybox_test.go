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

// The busybox-static package keeps its binary in usr/bin from Debian 13 and
// Ubuntu 24.04, and in bin before them. Debian's package also ships a text file
// named busybox, an initramfs-tools setting.
const (
	busyboxBinary    = "usr/bin/busybox"
	oldBusyboxBinary = "bin/busybox"
	busyboxSetting   = "usr/share/initramfs-tools/conf-hooks.d/busybox"
	settingText      = "BUSYBOXDIR=/bin\n"
	elfBinary        = "\x7fELF\x02\x01\x01 stand-in busybox"
)

func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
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
	return out.Bytes()
}

// deb packs files into a Debian package that dpkg-deb accepts.
func deb(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	out.WriteString("!<arch>\n")
	member := func(name string, body []byte) {
		fmt.Fprintf(&out, "%-16s%-12d%-6d%-6d%-8s%-10d`\n", name, 0, 0, 0, "100644", len(body))
		out.Write(body)
		if len(body)%2 == 1 { // ar members start on even offsets
			out.WriteByte('\n')
		}
	}
	member("debian-binary", []byte("2.0\n"))
	member("control.tar.gz", tarGz(t, map[string]string{
		"control": "Package: stand-in\nVersion: 1\nArchitecture: all\nMaintainer: backroom tests\nDescription: stand-in package\n",
	}))
	member("data.tar.gz", tarGz(t, files))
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

// debianMirror serves a Debian stable archive for arch. Its Packages index
// starts with index, then has a stanza for each package in debs, which holds
// the given files.
func debianMirror(t *testing.T, arch, index string, debs map[string]map[string]string) string {
	t.Helper()
	files := map[string][]byte{}
	packages := index
	for pkg, contents := range debs {
		body := deb(t, contents)
		files["/pool/"+pkg+".deb"] = body
		packages += fmt.Sprintf("Package: %s\nFilename: pool/%s.deb\nSHA256: %x\n\n", pkg, pkg, sha256.Sum256(body))
	}
	files["/dists/stable/main/binary-"+arch+"/Packages.xz"] = xz(t, packages)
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

func needScriptTools(t *testing.T, tools ...string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the image scripts build on macOS and Linux")
	}
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
}

func standIn(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("stand-in "+name), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func runScript(t *testing.T, script string, env ...string) (bundle, output string, err error) {
	t.Helper()
	bundle = filepath.Join(t.TempDir(), "image.tar.gz")
	cmd := exec.Command("sh", script, bundle)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return bundle, string(out), err
}

type buildFunc func(t *testing.T, busybox map[string]string) (bundle, output string, err error)

// buildLinuxArm64 runs the arm64 image script against a mirror serving that
// busybox package and a stand-in kernel.
func buildLinuxArm64(t *testing.T, busybox map[string]string) (bundle, output string, err error) {
	t.Helper()
	needScriptTools(t, "sh", "curl", "ar", "tar", "xz", "cpio", "gzip", "awk", "od")
	const kdir = "usr/lib/modules/6-arm64/kernel/"
	module := string(xz(t, "depends=\x00"))
	kernel := map[string]string{"boot/vmlinuz-6-arm64": "stand-in kernel"}
	for _, m := range []string{
		"vsock", "vmw_vsock_virtio_transport_common", "vmw_vsock_virtio_transport", "virtio_blk", "virtio_net",
		"virtio-gpu", "xhci-pci", "usbhid", "hid-generic", "9pnet_virtio", "9p",
	} {
		kernel[kdir+m+".ko.xz"] = module
	}
	mirror := debianMirror(t, "arm64", "Package: linux-image-arm64\nDepends: linux-image-6-arm64 (= 6)\n\n",
		map[string]map[string]string{"linux-image-6-arm64": kernel, "busybox-static": busybox})
	return runScript(t, "linux-arm64/build.sh", "AGENT="+standIn(t, "agent"), "DEBIAN_SUITE=stable", "DEBIAN_MIRROR="+mirror)
}

// buildFirecracker runs the Firecracker image script for arch against a mirror
// serving that busybox package, with a stand-in kernel.
func buildFirecracker(arch string) buildFunc {
	return func(t *testing.T, busybox map[string]string) (bundle, output string, err error) {
		t.Helper()
		needScriptTools(t, "sh", "curl", "ar", "tar", "xz", "cpio", "gzip", "awk", "od")
		mirror := debianMirror(t, arch, "", map[string]map[string]string{"busybox-static": busybox})
		return runScript(t, "firecracker/build.sh", "ARCH="+arch, "KERNEL="+standIn(t, "kernel"),
			"AGENT="+standIn(t, "agent"), "DEBIAN_SUITE=stable", "DEBIAN_MIRROR="+mirror)
	}
}

// buildMinimal runs the minimal image script with a stand-in apt-get that hands
// it that busybox package, and a stand-in kernel. The real dpkg-deb unpacks it.
func buildMinimal(t *testing.T, busybox map[string]string) (bundle, output string, err error) {
	t.Helper()
	needScriptTools(t, "sh", "dpkg-deb", "cpio", "gzip", "tar", "od")
	if out, err := exec.Command("uname", "-m").Output(); err != nil || strings.TrimSpace(string(out)) != "x86_64" {
		t.Skip("the script fetches busybox only on an x86-64 host")
	}
	dir := t.TempDir()
	pkg := filepath.Join(dir, "busybox-static.deb")
	if err := os.WriteFile(pkg, deb(t, busybox), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	// apt-get download <package> saves the package in the current directory.
	aptGet := "#!/bin/sh\n[ \"$1\" = download ] && cp '" + pkg + "' \"./$2.deb\"\n"
	if err := os.WriteFile(filepath.Join(bin, "apt-get"), []byte(aptGet), 0o700); err != nil {
		t.Fatal(err)
	}
	return runScript(t, "minimal/build.sh", "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"KERNEL="+standIn(t, "kernel"), "AGENT="+standIn(t, "agent"))
}

// initramfsBusybox returns the bundle's bin/busybox, the program /init runs under.
func initramfsBusybox(t *testing.T, bundle string) string {
	t.Helper()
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
	return string(got)
}

// A guest whose bin/busybox is not the real binary cannot run /init, and the
// kernel panics at boot.
func testPacksBusyboxBinary(t *testing.T, build buildFunc, path string) {
	t.Helper()
	bundle, out, err := build(t, map[string]string{path: elfBinary, busyboxSetting: settingText})
	if err != nil {
		t.Fatalf("build.sh: %v\n%s", err, out)
	}
	if got := initramfsBusybox(t, bundle); got != elfBinary {
		t.Fatalf("bin/busybox = %q, want the package's %s", got, path)
	}
}

func testRefusesPackageWithoutBusyboxBinary(t *testing.T, build buildFunc) {
	t.Helper()
	for name, files := range map[string]map[string]string{
		"only the setting":         {busyboxSetting: settingText},
		"a script at usr/bin":      {busyboxBinary: "#!/bin/sh\n", busyboxSetting: settingText},
		"a script at the old path": {oldBusyboxBinary: "#!/bin/sh\n", busyboxSetting: settingText},
	} {
		t.Run(name, func(t *testing.T) {
			bundle, out, err := build(t, files)
			if err == nil || !strings.Contains(out, "no ELF binary at usr/bin/busybox") {
				t.Fatalf("want a refusal that names the missing binary, got err=%v out=%s", err, out)
			}
			if _, err := os.Stat(bundle); !os.IsNotExist(err) {
				t.Fatalf("a refused build left a bundle: %v", err)
			}
		})
	}
}

func TestLinuxArm64InitramfsHasBusyboxBinary(t *testing.T) {
	testPacksBusyboxBinary(t, buildLinuxArm64, busyboxBinary)
}

func TestLinuxArm64RefusesPackageWithoutBusyboxBinary(t *testing.T) {
	testRefusesPackageWithoutBusyboxBinary(t, buildLinuxArm64)
}

func TestFirecrackerInitramfsHasBusyboxBinary(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		for _, path := range []string{busyboxBinary, oldBusyboxBinary} {
			t.Run(arch+" "+path, func(t *testing.T) {
				testPacksBusyboxBinary(t, buildFirecracker(arch), path)
			})
		}
	}
}

func TestFirecrackerRefusesPackageWithoutBusyboxBinary(t *testing.T) {
	testRefusesPackageWithoutBusyboxBinary(t, buildFirecracker("amd64"))
}

func TestMinimalInitramfsHasBusyboxBinary(t *testing.T) {
	for _, path := range []string{busyboxBinary, oldBusyboxBinary} {
		t.Run(path, func(t *testing.T) {
			testPacksBusyboxBinary(t, buildMinimal, path)
		})
	}
}

func TestMinimalRefusesPackageWithoutBusyboxBinary(t *testing.T) {
	testRefusesPackageWithoutBusyboxBinary(t, buildMinimal)
}
