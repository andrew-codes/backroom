package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

func cfgFor(backend string) config.Config {
	return config.Config{Name: "box", Backend: backend, Image: config.ImageRef{Name: "win", Tag: "11"},
		Resources: config.Resources{CPUs: 2, Memory: 4 * config.GiB, Disk: config.DefaultDisk}}
}

func bundle(os, arch, format string, kernel bool) ImageInfo {
	m := &image.Manifest{Schema: 1, Arch: arch, OS: os, Disk: "d", DiskFormat: format}
	if kernel {
		m.Kernel = "k"
	}
	return ImageInfo{Kind: ImageBundle, Manifest: m}
}

func TestConfigWindowsGuestOnMac(t *testing.T) {
	h := darwinHost()
	r := RunConfig(context.Background(), h, cfgFor("qemu"), bundle("windows", "arm64", "qcow2", false))
	if !r.Ready || len(r.Backends) != 1 || r.Backends[0].Name != "qemu" || r.Config.Guest != "windows/arm64" || r.Config.BackendFrom != "config" {
		t.Fatalf("%+v", r)
	}
	b := r.Backends[0]
	for _, n := range []string{"uefi-firmware", "qemu-system-aarch64", "qemu-img", "image", "image-backend"} {
		if c := find(t, b, n); c.Status != StatusOK || !c.Required {
			t.Errorf("%s = %+v", n, c)
		}
	}
	for _, c := range b.Checks {
		if c.Name == "swtpm" {
			t.Error("hvf attaches no TPM, so a Mac does not need swtpm")
		}
		if c.Name == "packer" || c.Name == "rosetta" {
			t.Errorf("host-wide extra %s leaked into the config report", c.Name)
		}
	}
}

func TestConfigAMD64WindowsGuestNeedsSwtpmAndOVMF(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	r := RunConfig(context.Background(), h, cfgFor("qemu"), bundle("windows", "amd64", "qcow2", false))
	b := r.Backends[0]
	if r.Ready || b.Ready {
		t.Fatalf("a Windows amd64 guest without swtpm and OVMF is not ready: %+v", r)
	}
	if c := find(t, b, "swtpm"); c.Status != StatusFail || !strings.Contains(c.Hint, "swtpm") {
		t.Errorf("swtpm = %+v", c)
	}
	if c := find(t, b, "uefi-firmware"); c.Status != StatusFail || !strings.Contains(c.Hint, "OVMF") || !strings.Contains(c.Hint, "BACKROOM_OVMF_CODE") {
		t.Errorf("uefi-firmware = %+v", c)
	}

	h.tools = tools("qemu-system-x86_64", "qemu-img", "swtpm")
	h.uefi = true
	r = RunConfig(context.Background(), h, cfgFor("qemu"), bundle("windows", "amd64", "qcow2", false))
	if c := find(t, r.Backends[0], "uefi-firmware"); c.Status != StatusOK || c.Detail != "/fw/OVMF_CODE.fd" {
		t.Errorf("uefi-firmware = %+v, want the OVMF code path", c)
	}
}

func TestConfigAMD64LinuxGuestNeedsNoFirmware(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	r := RunConfig(context.Background(), h, cfgFor("qemu"), bundle("linux", "amd64", "qcow2", false))
	for _, c := range r.Backends[0].Checks {
		if c.Name == "swtpm" || c.Name == "uefi-firmware" {
			t.Errorf("amd64 Linux guest does not need %s", c.Name)
		}
	}
}

func TestConfigAMD64WindowsTPMFalseNeedsNoSwtpm(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img"), uefi: true}
	no := false
	img := bundle("windows", "amd64", "qcow2", false)
	img.Manifest.TPM = &no
	r := RunConfig(context.Background(), h, cfgFor("qemu"), img)
	for _, c := range r.Backends[0].Checks {
		if c.Name == "swtpm" {
			t.Error("tpm: false must not require swtpm")
		}
	}
}

func TestConfigWindowsGuestNeedsSwtpmAndUEFI(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "arm64", tools: tools("qemu-system-aarch64", "qemu-img")}
	r := RunConfig(context.Background(), h, cfgFor("qemu"), bundle("windows", "arm64", "qcow2", false))
	b := r.Backends[0]
	if r.Ready || b.Ready {
		t.Fatalf("ready: %+v", r)
	}
	if c := find(t, b, "swtpm"); c.Status != StatusFail || !strings.Contains(c.Hint, "install swtpm") {
		t.Errorf("swtpm = %+v", c)
	}
	if c := find(t, b, "uefi-firmware"); c.Status != StatusFail {
		t.Errorf("uefi = %+v", c)
	}
}

func TestConfigLinuxUEFIHint(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "arm64", tools: tools("qemu-system-aarch64", "qemu-img", "swtpm")}
	r := RunConfig(context.Background(), h, cfgFor(""), bundle("windows", "arm64", "qcow2", false))
	if c := find(t, r.Backends[0], "uefi-firmware"); !strings.Contains(c.Hint, "apt install qemu-efi-aarch64") {
		t.Errorf("uefi = %+v", c)
	}
}

func TestConfigLinuxGuestNeedsNoWindowsParts(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	r := RunConfig(context.Background(), h, cfgFor(""), bundle("", "amd64", "qcow2", true))
	if !r.Ready || r.Config.BackendFrom != "default" || r.Config.Backend != "qemu" || !r.Backends[0].Default {
		t.Fatalf("%+v", r)
	}
	for _, c := range r.Backends[0].Checks {
		if c.Name == "swtpm" || c.Name == "uefi-firmware" {
			t.Errorf("unneeded check %s", c.Name)
		}
	}
}

func TestConfigArm64LinuxDiskBootNeedsUEFIOnly(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "arm64", tools: tools("qemu-system-aarch64", "qemu-img"), uefi: true}
	r := RunConfig(context.Background(), h, cfgFor(""), bundle("", "arm64", "qcow2", false))
	b := r.Backends[0]
	if !r.Ready {
		t.Fatalf("%+v", r)
	}
	find(t, b, "uefi-firmware")
	for _, c := range b.Checks {
		if c.Name == "swtpm" {
			t.Error("swtpm is Windows only")
		}
	}
}

func TestConfigGuestArchPicksQEMUBinary(t *testing.T) {
	// An amd64 guest on an arm64 Mac needs the x86 binary, which is absent.
	h := darwinHost()
	r := RunConfig(context.Background(), h, cfgFor("qemu"), bundle("", "amd64", "qcow2", true))
	if r.Ready || find(t, r.Backends[0], "qemu-system-x86_64").Status != StatusFail {
		t.Fatalf("%+v", r)
	}
}

func TestConfigVhdxNeedsHyperV(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	r := RunConfig(context.Background(), h, cfgFor(""), bundle("windows", "arm64", "vhdx", false))
	c := find(t, r.Backends[0], "image-backend")
	if r.Ready || c.Status != StatusFail || !strings.Contains(c.Detail, "Hyper-V") || !strings.Contains(c.Hint, "backend: hyperv") {
		t.Fatalf("%+v %+v", r, c)
	}
}

func TestConfigHyperV(t *testing.T) {
	h := &fakeHost{os: "windows", arch: "amd64", tools: tools("powershell.exe")}
	h.hv.ServiceRunning, h.hv.CanManage = true, true
	r := RunConfig(context.Background(), h, cfgFor(""), bundle("windows", "arm64", "vhdx", false))
	if !r.Ready {
		t.Fatalf("%+v", r)
	}
	r = RunConfig(context.Background(), h, cfgFor(""), bundle("", "amd64", "qcow2", true))
	if c := find(t, r.Backends[0], "image-backend"); r.Ready || c.Status != StatusFail || !strings.Contains(c.Detail, "qcow2") || !strings.Contains(c.Hint, "backend: qemu") {
		t.Fatalf("%+v", c)
	}
	m := bundle("", "amd64", "", true)
	m.Manifest.Disk = ""
	if c := find(t, RunConfig(context.Background(), h, cfgFor(""), m).Backends[0], "image-backend"); !strings.Contains(c.Detail, "no disk") {
		t.Fatalf("%+v", c)
	}
}

func TestConfigVZ(t *testing.T) {
	h := darwinHost()
	if r := RunConfig(context.Background(), h, cfgFor(""), bundle("", "arm64", "raw", false)); !r.Ready || r.Config.Backend != "vz" {
		t.Fatalf("%+v", r)
	}
	if r := RunConfig(context.Background(), h, cfgFor(""), ImageInfo{Kind: ImageMacOS}); !r.Ready || r.Config.Guest != "macos/arm64" {
		t.Fatalf("%+v", r)
	}
	for name, img := range map[string]ImageInfo{
		"windows": bundle("windows", "arm64", "qcow2", false),
		"qcow2":   bundle("", "arm64", "qcow2", false),
		"amd64":   bundle("", "amd64", "raw", false),
	} {
		r := RunConfig(context.Background(), h, cfgFor(""), img)
		if c := find(t, r.Backends[0], "image-backend"); r.Ready || c.Status != StatusFail || c.Hint == "" {
			t.Errorf("%s: %+v", name, c)
		}
	}
	if c := find(t, RunConfig(context.Background(), h, cfgFor("qemu"), ImageInfo{Kind: ImageMacOS}).Backends[0], "image-backend"); c.Status != StatusFail {
		t.Errorf("macOS image on qemu: %+v", c)
	}
}

func TestConfigVZNeedsOnlyVZ(t *testing.T) {
	h := darwinHost()
	h.tools = tools()
	if r := RunConfig(context.Background(), h, cfgFor(""), ImageInfo{Kind: ImageMacOS}); !r.Ready {
		t.Fatalf("qemu tools are not a vz need: %+v", r)
	}
}

func TestConfigImageMissing(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	r := RunConfig(context.Background(), h, cfgFor(""), ImageInfo{Err: errors.New("image not found: win:11")})
	c := find(t, r.Backends[0], "image")
	if r.Ready || c.Status != StatusFail || c.Detail != "image not found: win:11" || !strings.Contains(c.Hint, "backroom image import") || !strings.Contains(c.Hint, "win:11") {
		t.Fatalf("%+v", c)
	}
	// Without a reason, and the vz hint.
	r = RunConfig(context.Background(), darwinHost(), cfgFor(""), ImageInfo{})
	c = find(t, r.Backends[0], "image")
	if !strings.Contains(c.Detail, "not in an image store") || !strings.Contains(c.Hint, "image pull") {
		t.Fatalf("%+v", c)
	}
}

func TestConfigBackendNotOnThisHost(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	r := RunConfig(context.Background(), h, cfgFor("hyperv"), bundle("windows", "arm64", "vhdx", false))
	b := r.Backends[0]
	if r.Ready || b.Name != "hyperv" || find(t, b, "backend-available").Hint != "remove backend from backroom.yaml or set it to one of: qemu, firecracker, virtualbox, vmware" {
		t.Fatalf("%+v", r)
	}
	r = RunConfig(context.Background(), &fakeHost{os: "plan9"}, cfgFor(""), ImageInfo{})
	if r.Ready || r.Config.Backend != "none" || !strings.Contains(r.Backends[0].Checks[0].Hint, "no backend for plan9") {
		t.Fatalf("%+v", r)
	}
}

func TestConfigImageRefLabel(t *testing.T) {
	h := &fakeHost{os: "plan9"}
	c := cfgFor("")
	c.Image = config.ImageRef{Name: "win", Digest: "sha256:abc"}
	if got := RunConfig(context.Background(), h, c, ImageInfo{}).Config.Image; got != "win@sha256:abc" {
		t.Errorf("label = %q", got)
	}
	c.Image = config.ImageRef{Name: "win"}
	if got := RunConfig(context.Background(), h, c, ImageInfo{}).Config.Image; got != "win:latest" {
		t.Errorf("label = %q", got)
	}
}

func TestConfigQEMUWithoutManifest(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	r := RunConfig(context.Background(), h, cfgFor(""), ImageInfo{Err: errors.New("x")})
	if r.Ready {
		t.Fatal("missing image must not be ready")
	}
	if c := find(t, r.Backends[0], "qemu-system-x86_64"); c.Status != StatusOK {
		t.Errorf("%+v", c)
	}
}

func TestSystemHostMacOSImage(t *testing.T) {
	t.Setenv("BACKROOM_HOME", t.TempDir())
	ref := config.ImageRef{Name: "mac", Tag: "1"}
	h := SystemHost{}
	if img, err := h.MacOSImage(ref); img != nil || err != nil {
		t.Errorf("empty store: %+v, %v", img, err)
	}
	if runtime.GOOS != "darwin" {
		return
	}
	st, err := vzstore.Open()
	if err != nil {
		t.Fatal(err)
	}
	dir := st.ImageDir("mac", "1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{vzstore.DiskFile, vzstore.AuxFile, vzstore.HWModelFile, vzstore.MachineIDFile} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if img, err := h.MacOSImage(ref); err != nil || img == nil || img.AgentReady {
		t.Errorf("an image without image.json has no agent, as in the vz driver: %+v, %v", img, err)
	}
	meta := filepath.Join(dir, vzstore.ImageFile)
	if err := vzstore.WriteJSON(meta, vzstore.Image{AgentReady: true, MinCPUs: 4}); err != nil {
		t.Fatal(err)
	}
	if img, err := h.MacOSImage(ref); err != nil || img == nil || !img.AgentReady || img.MinCPUs != 4 {
		t.Errorf("recorded image: %+v, %v", img, err)
	}
	if err := os.WriteFile(meta, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.MacOSImage(ref); err == nil {
		t.Error("the vz driver refuses a damaged image.json, so doctor must too")
	}
}

func TestConfigWSL2(t *testing.T) {
	h := wslHost()
	h.arch = "amd64"
	r := RunConfig(context.Background(), h, cfgFor("wsl2"), bundle("", "amd64", "rootfs", false))
	if !r.Ready || r.Config.Backend != "wsl2" || r.Config.BackendFrom != "config" || r.Config.Guest != "linux/amd64" {
		t.Fatalf("%+v", r)
	}
	if c := find(t, r.Backends[0], "image-backend"); c.Status != StatusOK {
		t.Errorf("%+v", c)
	}
	if r.Backends[0].Default {
		t.Error("wsl2 reported as the Windows default")
	}
	for name, tc := range map[string]struct {
		img  ImageInfo
		want string
	}{
		"qcow2":   {bundle("", "amd64", "qcow2", false), "root file system archive"},
		"kernel":  {bundle("", "amd64", "", true), "no disk"},
		"windows": {bundle("windows", "arm64", "raw", false), "Linux guests"},
		"arch":    {bundle("", "arm64", "rootfs", false), "host kernel"},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.img.Manifest.Kernel != "" {
				tc.img.Manifest.Disk = ""
			}
			r := RunConfig(context.Background(), h, cfgFor("wsl2"), tc.img)
			c := find(t, r.Backends[0], "image-backend")
			if r.Ready || c.Status != StatusFail || !strings.Contains(c.Detail, tc.want) || !strings.Contains(c.Hint, "rootfs") {
				t.Errorf("%+v", c)
			}
		})
	}
	// wsl2 is a Windows backend.
	lin := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	if r := RunConfig(context.Background(), lin, cfgFor("wsl2"), bundle("", "amd64", "rootfs", false)); r.Ready || !strings.Contains(find(t, r.Backends[0], "backend-available").Detail, "wsl2") {
		t.Errorf("%+v", r)
	}
	// Other backends refuse a rootfs image, and Windows offers wsl2 as an alternative.
	if c := find(t, RunConfig(context.Background(), lin, cfgFor(""), bundle("", "amd64", "rootfs", false)).Backends[0], "image-backend"); c.Status != StatusFail || !strings.Contains(c.Detail, "wsl2") {
		t.Errorf("%+v", c)
	}
	hv := windowsHost()
	if c := find(t, RunConfig(context.Background(), hv, cfgFor(""), bundle("", "amd64", "rootfs", false)).Backends[0], "image-backend"); c.Status != StatusFail || !strings.Contains(c.Hint, "wsl2") {
		t.Errorf("%+v", c)
	}
}

func utmHost() *fakeHost {
	h := darwinHost()
	h.tools["osascript"] = "/usr/bin/osascript"
	h.paths["/Applications/UTM.app"] = true
	h.outputs["defaults"] = "5.0.1\n"
	return h
}

func TestUTMHostWide(t *testing.T) {
	r := Run(context.Background(), utmHost())
	b := backendNamed(t, r, "utm")
	if !b.Ready || b.Default {
		t.Fatalf("%+v", b)
	}
	if c := find(t, b, "utm"); c.Status != StatusOK || !strings.Contains(c.Detail, "UTM 5.0.1") {
		t.Errorf("utm check = %+v", c)
	}
	// A Mac without UTM still has vz, so the host is ready; utm is not.
	bare := darwinHost()
	r = Run(context.Background(), bare)
	b = backendNamed(t, r, "utm")
	if !r.Ready || b.Ready {
		t.Fatalf("ready %v, utm %+v", r.Ready, b)
	}
	if c := find(t, b, "utm"); c.Status != StatusFail || !strings.Contains(c.Hint, "brew install --cask utm") {
		t.Errorf("utm check = %+v", c)
	}
	if c := find(t, b, "osascript"); c.Status != StatusFail {
		t.Errorf("osascript check = %+v", c)
	}
}

func TestUTMVersionChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		out  string
		err  error
		want string
	}{
		"old":        {out: "4.7.5\n", want: "too old"},
		"garbled":    {out: "abc\n", want: "no readable version"},
		"unreadable": {err: errors.New("no plist"), want: "no readable version"},
	} {
		h := utmHost()
		h.outputs["defaults"], h.outErr = tc.out, map[string]error{"defaults": tc.err}
		b := backendNamed(t, Run(context.Background(), h), "utm")
		c := find(t, b, "utm")
		if b.Ready || c.Status != StatusFail || !strings.Contains(c.Detail, tc.want) {
			t.Errorf("%s: %+v", name, c)
		}
	}
	// UTM in the user's own Applications folder counts.
	h := utmHost()
	delete(h.paths, "/Applications/UTM.app")
	h.env = map[string]string{"HOME": "/Users/me"}
	h.paths[filepath.Join("/Users/me", "Applications", "UTM.app")] = true
	if b := backendNamed(t, Run(context.Background(), h), "utm"); !b.Ready {
		t.Errorf("per-user UTM not found: %+v", b)
	}
}

func TestConfigUTM(t *testing.T) {
	ctx := context.Background()
	r := RunConfig(ctx, utmHost(), cfgFor("utm"), bundle("", "arm64", "qcow2", false))
	if !r.Ready || r.Backends[0].Name != "utm" || r.Config.BackendFrom != "config" {
		t.Fatalf("%+v", r)
	}
	for _, n := range []string{"osascript", "utm", "image", "image-backend"} {
		if c := find(t, r.Backends[0], n); c.Status != StatusOK {
			t.Errorf("%s = %+v", n, c)
		}
	}
	for name, img := range map[string]ImageInfo{
		"windows": bundle("windows", "arm64", "qcow2", false),
		"kernel":  bundle("", "arm64", "qcow2", true),
		"vhdx":    bundle("", "arm64", "vhdx", false),
	} {
		r := RunConfig(ctx, utmHost(), cfgFor("utm"), img)
		c := find(t, r.Backends[0], "image-backend")
		if r.Ready || c.Status != StatusFail || !strings.Contains(c.Hint, "qemu") && name != "vhdx" {
			t.Errorf("%s: %+v", name, c)
		}
		if name == "vhdx" && !strings.Contains(c.Hint, "qcow2 or raw") {
			t.Errorf("vhdx hint: %+v", c)
		}
	}
	// A macOS image never runs on utm.
	r = RunConfig(ctx, utmHost(), cfgFor("utm"), ImageInfo{Kind: ImageMacOS})
	if r.Ready {
		t.Errorf("macOS image on utm: %+v", r)
	}
	// Linux has no utm backend.
	r = RunConfig(ctx, &fakeHost{os: "linux", arch: "amd64"}, cfgFor("utm"), bundle("", "amd64", "qcow2", false))
	if r.Ready || find(t, r.Backends[0], "backend-available").Status != StatusFail {
		t.Errorf("%+v", r)
	}
}

func TestConfigWindowsGuestWithoutTPMNeedsNoSwtpm(t *testing.T) {
	no := false
	h := &fakeHost{os: "linux", arch: "arm64", tools: tools("qemu-system-aarch64", "qemu-img"), uefi: true}
	img := bundle("windows", "arm64", "qcow2", false)
	img.Manifest.TPM = &no
	r := RunConfig(context.Background(), h, cfgFor("qemu"), img)
	for _, c := range r.Backends[0].Checks {
		if c.Name == "swtpm" {
			t.Error("tpm: false must not require swtpm")
		}
	}
}
