package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/doctor"
	"github.com/andrew-codes/backroom/internal/hyperv"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// winHost is a Windows host for CLI tests; Hyper-V decides ready or not.
type winHost struct {
	doctor.SystemHost
	pf hyperv.Preflight
}

func (winHost) OS() string { return "windows" }
func (winHost) LookPath(name string) (string, error) {
	if name == "powershell.exe" {
		return name, nil
	}
	return "", errors.New("not found")
}
func (w winHost) HyperV(_ context.Context) (hyperv.Preflight, error) {
	return w.pf, nil
}

func TestDoctorReady(t *testing.T) {
	d := Deps{Host: winHost{pf: hyperv.Preflight{ServiceRunning: true, CanManage: true}}}
	code, out, _ := execWith(t, d, "doctor")
	if code != ExitOK || !strings.Contains(out, "hyperv (default): ready") || !strings.Contains(out, "at least one backend is ready") {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestDoctorNotReadyText(t *testing.T) {
	d := Deps{Host: winHost{}}
	code, out, errOut := execWith(t, d, "doctor")
	if code != ExitError || errOut != "" {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
	for _, want := range []string{"NOT READY", "FAIL hyper-v", "fix: Enable-WindowsOptionalFeature", "no backend is ready"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestDoctorJSON(t *testing.T) {
	d := Deps{Host: winHost{}}
	code, out, _ := execWith(t, d, "doctor", "-o", "json")
	var rep doctor.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err, out)
	}
	if code != ExitError || rep.Ready || len(rep.Backends) != 4 || rep.Backends[0].Name != "hyperv" || rep.Backends[0].Reason == "" || rep.Backends[1].Name != "wsl2" {
		t.Errorf("code=%d rep=%+v", code, rep)
	}
}

func TestDoctorUnsupportedHostText(t *testing.T) {
	code, out, _ := execWith(t, Deps{Host: otherHost{}}, "doctor")
	if code != ExitError || !strings.Contains(out, "no backend for plan9") {
		t.Errorf("code=%d out=%s", code, out)
	}
}

func TestDoctorRealHost(t *testing.T) {
	code, out, _ := execWith(t, Deps{}, "doctor", "-o", "json")
	var rep doctor.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err, out)
	}
	if (code == ExitOK) != rep.Ready {
		t.Errorf("exit %d disagrees with ready=%v", code, rep.Ready)
	}
}

func TestDoctorRejectsArgs(t *testing.T) {
	if code, _, _ := execWith(t, Deps{}, "doctor", "extra"); code != ExitError {
		t.Errorf("code=%d", code)
	}
}

type otherHost struct{ doctor.SystemHost }

func (otherHost) OS() string { return "plan9" }

// tuxHost is a Linux host whose tools the test chooses.
type tuxHost struct {
	doctor.SystemHost
	have   map[string]bool
	mac    bool
	arch   string
	uefi   bool
	kvmOK  bool
	ask    error
	macErr error
}

func (tuxHost) OS() string { return "linux" }
func (h tuxHost) Arch() string {
	if h.arch == "" {
		return "amd64"
	}
	return h.arch
}
func (h tuxHost) LookPath(n string) (string, error) {
	if h.have[n] {
		return "/usr/bin/" + n, nil
	}
	return "", errors.New("not found")
}
func (h tuxHost) OpenRW(string) error {
	if h.kvmOK {
		return nil
	}
	return os.ErrNotExist
}
func (h tuxHost) FindOVMF(string) (string, string, error) { return h.FindUEFI("") }
func (h tuxHost) FindUEFI(string) (string, string, error) {
	if h.uefi {
		return "/fw/code.fd", "/fw/vars.fd", nil
	}
	return "", "", errors.New("none")
}
func (h tuxHost) MacOSImage(config.ImageRef) (*vzstore.Image, error) {
	if h.mac {
		return &vzstore.Image{AgentReady: true}, nil
	}
	return nil, h.macErr
}
func (tuxHost) Home() (string, error)                                       { return "/br", nil }
func (h tuxHost) FindVM(context.Context, string) (bool, error)              { return false, h.ask }
func (tuxHost) PreflightStart(context.Context, config.Config, string) error { return nil }

// qcow2Header64G is the start of the file qemu-img 11.1.2 makes for a 64 GiB disk.
const qcow2Header64G = "QFI\xfb\x00\x00\x00\x03\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x10\x00\x00\x00\x10\x00\x00\x00\x00"

// bundleOf builds an image archive from a manifest and the files it names.
func bundleOf(t *testing.T, manifest string, files ...string) string {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	all := map[string]string{"manifest.json": manifest}
	for _, f := range files {
		all[f] = "x"
		if strings.HasSuffix(f, ".qcow2") {
			all[f] = qcow2Header64G
		}
	}
	for name, body := range all {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	p := filepath.Join(t.TempDir(), "img.tar")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func doctorStore(t *testing.T, archive string) func() (image.Store, error) {
	t.Helper()
	store := image.Store{Root: t.TempDir()}
	if archive != "" {
		if _, err := store.ImportFile(context.Background(), archive, "base", "latest", ""); err != nil {
			t.Fatal(err)
		}
	}
	return func() (image.Store, error) { return store, nil }
}

const winManifest = `{"schema":1,"arch":"arm64","os":"windows","disk":"d.qcow2","disk_format":"qcow2"}`

func TestDoctorConfigReady(t *testing.T) {
	h := tuxHost{have: map[string]bool{"qemu-system-x86_64": true, "qemu-img": true}}
	d := Deps{Host: h, Images: doctorStore(t, bundle(t))}
	cfg := writeConfig(t, validYAML)
	code, out, errOut := execWith(t, d, "doctor", "--config", cfg)
	if code != ExitOK || errOut != "" {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	for _, want := range []string{"definition: demo (backend qemu from default, image base:latest, linux/amd64 guest)", "ok   image-backend", "this definition can run on this host"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestDoctorConfigShortFlagAndRootPosition(t *testing.T) {
	h := tuxHost{have: map[string]bool{"qemu-system-x86_64": true, "qemu-img": true}}
	cfg := writeConfig(t, validYAML)
	for _, args := range [][]string{{"doctor", "-c", cfg}, {"-c", cfg, "doctor"}} {
		d := Deps{Host: h, Images: doctorStore(t, bundle(t))}
		if code, out, _ := execWith(t, d, args...); code != ExitOK || !strings.Contains(out, "definition: demo") {
			t.Errorf("%v: code=%d out=%s", args, code, out)
		}
	}
}

func TestDoctorConfigWindowsGuestMissingParts(t *testing.T) {
	h := tuxHost{arch: "arm64", have: map[string]bool{"qemu-system-aarch64": true, "qemu-img": true}}
	d := Deps{Host: h, Images: doctorStore(t, bundleOf(t, winManifest, "d.qcow2"))}
	cfg := writeConfig(t, validYAML)
	code, out, _ := execWith(t, d, "doctor", "-c", cfg)
	if code != ExitError {
		t.Fatalf("code=%d", code)
	}
	for _, want := range []string{"FAIL swtpm", "fix: sudo apt install swtpm", "FAIL uefi-firmware", "windows/arm64 guest", "this definition cannot run on this host"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestDoctorConfigJSON(t *testing.T) {
	h := tuxHost{have: map[string]bool{"qemu-system-x86_64": true, "qemu-img": true}}
	d := Deps{Host: h, Images: doctorStore(t, bundleOf(t, `{"schema":1,"arch":"arm64","os":"windows","disk":"d.vhdx","disk_format":"vhdx"}`, "d.vhdx"))}
	code, out, _ := execWith(t, d, "doctor", "-c", writeConfig(t, validYAML), "-o", "json")
	var rep doctor.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err, out)
	}
	if code != ExitError || rep.Ready || rep.Config == nil || rep.Config.Guest != "windows/arm64" || len(rep.Backends) != 1 {
		t.Fatalf("code=%d rep=%+v", code, rep)
	}
	var found bool
	for _, c := range rep.Backends[0].Checks {
		if c.Name == "image-backend" && c.Status == doctor.StatusFail && strings.Contains(c.Hint, "backend: hyperv") {
			found = true
		}
	}
	if !found {
		t.Errorf("no failing image-backend check: %+v", rep.Backends[0].Checks)
	}
}

func TestDoctorConfigImageNotImported(t *testing.T) {
	h := tuxHost{have: map[string]bool{"qemu-system-x86_64": true, "qemu-img": true}}
	d := Deps{Host: h, Images: doctorStore(t, "")}
	code, out, _ := execWith(t, d, "doctor", "-c", writeConfig(t, validYAML))
	if code != ExitError || !strings.Contains(out, "FAIL image: image not found") || !strings.Contains(out, "fix: backroom image import") {
		t.Errorf("code=%d out=%s", code, out)
	}
}

func TestDoctorConfigImageLookupErrors(t *testing.T) {
	h := tuxHost{have: map[string]bool{"qemu-system-x86_64": true, "qemu-img": true}}
	cfg := writeConfig(t, validYAML)
	d := Deps{Host: h, Images: func() (image.Store, error) { return image.Store{}, errors.New("no home") }}
	if code, out, _ := execWith(t, d, "doctor", "-c", cfg); code != ExitError || !strings.Contains(out, "no home") {
		t.Errorf("store error: code=%d out=%s", code, out)
	}
	store := image.Store{Root: t.TempDir()}
	if _, err := store.ImportFile(context.Background(), bundle(t), "base", "latest", ""); err != nil {
		t.Fatal(err)
	}
	dir, err := store.Resolve(config.ImageRef{Name: "base", Tag: "latest"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	d = Deps{Host: h, Images: func() (image.Store, error) { return store, nil }}
	if code, out, _ := execWith(t, d, "doctor", "-c", cfg); code != ExitError || !strings.Contains(out, "read image manifest") {
		t.Errorf("manifest error: code=%d out=%s", code, out)
	}
}

func TestDoctorConfigMacOSImage(t *testing.T) {
	h := tuxHost{mac: true, have: map[string]bool{"qemu-system-x86_64": true, "qemu-img": true}}
	d := Deps{Host: h, Images: doctorStore(t, "")}
	code, out, _ := execWith(t, d, "doctor", "-c", writeConfig(t, validYAML))
	if code != ExitError || !strings.Contains(out, "macOS base image") || !strings.Contains(out, "FAIL image-backend") {
		t.Errorf("code=%d out=%s", code, out)
	}
}

func TestDoctorConfigInvalidDefinition(t *testing.T) {
	code, _, errOut := execWith(t, Deps{Host: tuxHost{}}, "doctor", "-c", writeConfig(t, "version: 1\nname: \"\"\n"), "-o", "json")
	var body errorBody
	if code != ExitError || json.Unmarshal([]byte(errOut), &body) != nil || body.Error.Code != codeInvalidConfig {
		t.Errorf("code=%d err=%q", code, errOut)
	}
	code, _, errOut = execWith(t, Deps{Host: tuxHost{}}, "doctor", "-c", filepath.Join(t.TempDir(), "missing.yaml"))
	if code != ExitError || !strings.Contains(errOut, "read config") {
		t.Errorf("code=%d err=%q", code, errOut)
	}
}

func TestDoctorWithoutConfigFlagStaysHostWide(t *testing.T) {
	d := Deps{Host: winHost{pf: hyperv.Preflight{ServiceRunning: true, CanManage: true}}}
	_, out, _ := execWith(t, d, "doctor", "-o", "json")
	var rep doctor.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil || rep.Config != nil {
		t.Errorf("err=%v config=%+v", err, rep.Config)
	}
}

const winShareYAML = `version: 1
name: demo
image: {name: base, tag: latest}
mounts:
  - {source: /tmp, target: "C:/w"}
`

func TestDoctorConfigDefinitionRefusedByDriver(t *testing.T) {
	h := tuxHost{arch: "arm64", have: map[string]bool{"qemu-system-aarch64": true, "qemu-img": true, "swtpm": true}}
	d := Deps{Host: h, Images: doctorStore(t, bundleOf(t, winManifest, "d.qcow2"))}
	code, out, _ := execWith(t, d, "doctor", "-c", writeConfig(t, winShareYAML), "-o", "json")
	var rep doctor.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err, out)
	}
	var mounts *doctor.Check
	for i, c := range rep.Backends[0].Checks {
		if c.Name == "mounts" {
			mounts = &rep.Backends[0].Checks[i]
		}
	}
	if mounts == nil || mounts.Status != doctor.StatusFail || !strings.Contains(mounts.Detail, "share mount needs a Linux guest") {
		t.Fatalf("mounts check = %+v", mounts)
	}
	if code != ExitError || rep.Ready {
		t.Errorf("code=%d ready=%v", code, rep.Ready)
	}
}

func TestDoctorConfigDefinitionAccepted(t *testing.T) {
	h := tuxHost{have: map[string]bool{"qemu-system-x86_64": true, "qemu-img": true}}
	d := Deps{Host: h, Images: doctorStore(t, bundle(t))}
	_, out, _ := execWith(t, d, "doctor", "-c", writeConfig(t, validYAML))
	for _, want := range []string{"ok   mounts:", "ok   ports:", "ok   provision:"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

// up pulls an image that is only in a registry, so doctor must not refuse it,
// and must not pull it either.
func TestDoctorConfigRegistryImage(t *testing.T) {
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	src := newFake().deps(t, image.Store{Root: t.TempDir()})
	if code, _, e := execWith(t, src, "image", "import", bundle(t), "base:latest"); code != ExitOK {
		t.Fatal(e)
	}
	if code, _, e := execWith(t, src, "image", "push", "base", host+"/team/base:1.0"); code != ExitOK {
		t.Fatal(e)
	}

	h := tuxHost{have: map[string]bool{"qemu-system-x86_64": true, "qemu-img": true}}
	store := image.Store{Root: filepath.Join(t.TempDir(), "images")}
	d := newFake().deps(t, store)
	d.Host = h
	def := func(tag string) string {
		return writeConfig(t, "version: 1\nname: demo\nimage: {name: "+host+"/team/base, tag: \""+tag+"\"}\n")
	}
	code, out, errOut := execWith(t, d, "doctor", "-c", def("1.0"))
	if code != ExitOK || !strings.Contains(out, "`up` pulls it from "+host+"/team/base:1.0") || !strings.Contains(out, "linux/amd64 guest") {
		t.Errorf("code=%d out=%s err=%s", code, out, errOut)
	}
	if _, err := os.Stat(store.Root); !os.IsNotExist(err) {
		t.Errorf("doctor wrote to the image store: %v", err)
	}
	if code, out, _ = execWith(t, d, "doctor", "-c", def("9")); code != ExitError || !strings.Contains(out, "FAIL image: pull ") || !strings.Contains(out, "backroom image pull "+host+"/team/base:9") {
		t.Errorf("missing tag: code=%d out=%s", code, out)
	}
	srv.Close()
	if code, out, _ = execWith(t, d, "doctor", "-c", def("1.0")); code != ExitError || !strings.Contains(out, "FAIL image: pull ") {
		t.Errorf("registry down: code=%d out=%s", code, out)
	}
}

// A disk size that is too small for the image is refused before the image is
// downloaded, and an omitted one is shown as the size the guest will get.
func TestDoctorConfigComparesADiskInTheRegistry(t *testing.T) {
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer srv.Close()
	ref := strings.TrimPrefix(srv.URL, "http://") + "/team/base"
	src := newFake().deps(t, image.Store{Root: t.TempDir()})
	img := bundleOf(t, `{"schema":1,"arch":"amd64","disk":"d.qcow2","disk_format":"qcow2"}`, "d.qcow2")
	for _, args := range [][]string{{"image", "import", img, "base:latest"}, {"image", "push", "base", ref + ":1.0"}} {
		if code, _, e := execWith(t, src, args...); code != ExitOK {
			t.Fatal(e)
		}
	}
	store := image.Store{Root: filepath.Join(t.TempDir(), "images")}
	d := newFake().deps(t, store)
	d.Host = tuxHost{have: map[string]bool{"qemu-system-x86_64": true, "qemu-img": true}}
	for _, tc := range []struct {
		resources, want string
		code            int
	}{
		{"", "ok   resources: the qemu backend accepts 2 CPU(s), 2GiB of memory and a 64GiB disk (the image's own size)", ExitOK},
		{"resources: {disk: 20GiB}\n", "FAIL resources: resources.disk 20GiB is smaller than the image's disk (64GiB)", ExitError},
	} {
		cfg := writeConfig(t, "version: 1\nname: demo\nimage: {name: "+ref+", tag: \"1.0\"}\n"+tc.resources)
		if code, out, errOut := execWith(t, d, "doctor", "-c", cfg); code != tc.code || !strings.Contains(out, tc.want) {
			t.Errorf("%q: code=%d, want %d and %q in\n%s%s", tc.resources, code, tc.code, tc.want, out, errOut)
		}
	}
	if _, err := os.Stat(store.Root); !os.IsNotExist(err) {
		t.Errorf("doctor wrote to the image store: %v", err)
	}
}

// The container tool pulls its own images, so doctor asks no registry and no
// image store for them.
func TestLookupImageLeavesContainersAlone(t *testing.T) {
	d := Deps{Images: func() (image.Store, error) { return image.Store{}, errors.New("asked the image store") }}
	c := config.Config{Backend: config.BackendContainer, Image: config.ImageRef{Name: "localhost:1/x", Tag: "1"}}
	if info := lookupImage(context.Background(), d, tuxHost{mac: true}, c); info.Err != nil || info.Kind != "" {
		t.Errorf("info = %+v", info)
	}
}

// The image is looked up for the backend that will boot it: vz takes a macOS
// image first, and every other backend only reads bundles.
func TestLookupImageFollowsTheBackend(t *testing.T) {
	d := Deps{Images: doctorStore(t, bundle(t))}
	for _, tc := range []struct {
		backend, image, want string
	}{
		{"", "base", doctor.ImageMacOS},
		{config.BackendVZ, "base", doctor.ImageMacOS},
		{config.BackendQEMU, "base", doctor.ImageBundle},
		{config.BackendQEMU, "other", doctor.ImageMacOS},
	} {
		c := config.Config{Backend: tc.backend, Image: config.ImageRef{Name: tc.image, Tag: "latest"}}
		if info := lookupImage(context.Background(), d, tuxHost{mac: true}, c); info.Kind != tc.want {
			t.Errorf("%+v: %+v", tc, info)
		}
	}
	damaged := Deps{Images: doctorStore(t, bundle(t))}
	c := config.Config{Image: config.ImageRef{Name: "base", Tag: "latest"}}
	if info := lookupImage(context.Background(), damaged, tuxHost{macErr: errors.New("damaged image.json")}, c); info.Err == nil {
		t.Errorf("a damaged macOS image passed: %+v", info)
	}
}

func TestDoctorConfigBackendDoesNotAnswer(t *testing.T) {
	h := tuxHost{have: map[string]bool{"qemu-system-x86_64": true, "qemu-img": true}, ask: errors.New("proxmox is incomplete")}
	d := Deps{Host: h, Images: doctorStore(t, bundle(t))}
	code, out, _ := execWith(t, d, "doctor", "-c", writeConfig(t, validYAML))
	if code != ExitError || !strings.Contains(out, "FAIL up-preflight: proxmox is incomplete") {
		t.Errorf("code=%d out=%s", code, out)
	}
}
