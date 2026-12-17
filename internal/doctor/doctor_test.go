package doctor

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/hyperv"
	"github.com/andrew-codes/backroom/internal/remote"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// fakeHost describes a machine: which tools exist, which paths exist and what
// the few commands print.
type fakeHost struct {
	os, arch string
	env      map[string]string
	exe      string
	tools    map[string]string // name -> path
	paths    map[string]bool
	kvm      error
	outputs  map[string]string // command name -> output
	outErr   map[string]error
	uefi     bool
	hv       hyperv.Preflight
	hvErr    error
	remotes  map[string]RemoteProbe
	// guestErr is what RemoteGuest answers, by kind.
	guestErr map[string]error
	home     string // default /br
	homeErr  error
	diskSize uint64
	diskErr  error
	// found and findErr are what FindVM answers, preErr what PreflightStart does.
	// finds and preflights are the VM names and images they were given.
	found             bool
	findErr, preErr   error
	finds, preflights []string
}

func (f *fakeHost) Remote(_ context.Context, kind string) RemoteProbe { return f.remotes[kind] }

func (f *fakeHost) RemoteGuest(_ context.Context, kind, _, _ string) error { return f.guestErr[kind] }

func (f *fakeHost) OS() string                  { return f.os }
func (f *fakeHost) Arch() string                { return f.arch }
func (f *fakeHost) Getenv(k string) string      { return f.env[k] }
func (f *fakeHost) Executable() (string, error) { return f.exe, nil }
func (f *fakeHost) LookPath(n string) (string, error) {
	if p, ok := f.tools[n]; ok {
		return p, nil
	}
	return "", exec.ErrNotFound
}
func (f *fakeHost) Exists(p string) bool { return f.paths[p] }
func (f *fakeHost) OpenRW(string) error  { return f.kvm }
func (f *fakeHost) Output(_ context.Context, name string, _ ...string) (string, error) {
	return f.outputs[name], f.outErr[name]
}
func (f *fakeHost) FindUEFI(string) (string, string, error) {
	if f.uefi {
		return "/fw/code.fd", "/fw/vars.fd", nil
	}
	return "", "", errors.New("none")
}
func (f *fakeHost) FindOVMF(string) (string, string, error) {
	if f.uefi {
		return "/fw/OVMF_CODE.fd", "/fw/OVMF_VARS.fd", nil
	}
	return "", "", errors.New("none")
}
func (f *fakeHost) MacOSImage(config.ImageRef) (*vzstore.Image, error) { return nil, nil }
func (f *fakeHost) Home() (string, error) {
	if f.home == "" {
		return "/br", f.homeErr
	}
	return f.home, f.homeErr
}
func (f *fakeHost) DiskSize(context.Context, string, string) (uint64, error) {
	return f.diskSize, f.diskErr
}
func (f *fakeHost) FindVM(_ context.Context, name string) (bool, error) {
	f.finds = append(f.finds, name)
	return f.found, f.findErr
}
func (f *fakeHost) PreflightStart(_ context.Context, _ config.Config, image string) error {
	f.preflights = append(f.preflights, image)
	return f.preErr
}
func (f *fakeHost) HyperV(context.Context) (hyperv.Preflight, error) { return f.hv, f.hvErr }

func tools(names ...string) map[string]string {
	m := map[string]string{}
	for _, n := range names {
		m[n] = "/usr/bin/" + n
	}
	return m
}

func find(t *testing.T, b Backend, name string) Check {
	t.Helper()
	for _, c := range b.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no check %q in %+v", name, b.Checks)
	return Check{}
}

func backendNamed(t *testing.T, r Report, name string) Backend {
	t.Helper()
	for _, b := range r.Backends {
		if b.Name == name {
			return b
		}
	}
	t.Fatalf("no backend %q", name)
	return Backend{}
}

func TestLinuxReady(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	r := Run(context.Background(), h)
	b := backendNamed(t, r, "qemu")
	if !r.Ready || !b.Ready || !b.Default || b.Reason != "" {
		t.Fatalf("not ready: %+v", r)
	}
	if c := find(t, b, "kvm"); c.Status != StatusOK {
		t.Errorf("kvm = %+v", c)
	}
	if c := find(t, b, "qemu-system-aarch64"); c.Status != StatusWarn || c.Required || c.Hint == "" {
		t.Errorf("aarch64 = %+v", c)
	}
	if c := find(t, b, "swtpm"); c.Status != StatusWarn || c.For == "" {
		t.Errorf("swtpm = %+v", c)
	}
}

func TestLinuxMissingQEMU(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools()}
	r := Run(context.Background(), h)
	b := backendNamed(t, r, "qemu")
	if r.Ready || b.Ready {
		t.Fatalf("ready without qemu: %+v", r)
	}
	if !strings.Contains(b.Reason, "qemu-system-x86_64") || !strings.Contains(b.Reason, "qemu-img") {
		t.Errorf("reason = %q", b.Reason)
	}
	if c := find(t, b, "qemu-system-x86_64"); !strings.Contains(c.Hint, "sudo apt install qemu-system-x86") {
		t.Errorf("hint = %q", c.Hint)
	}
}

func TestLinuxArm64WantsAarch64(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "arm64", tools: tools("qemu-system-aarch64", "qemu-img")}
	b := backendNamed(t, Run(context.Background(), h), "qemu")
	if !b.Ready {
		t.Fatalf("not ready: %+v", b)
	}
	if c := find(t, b, "qemu-system-x86_64"); c.Required || c.For != forX86 {
		t.Errorf("x86 = %+v", c)
	}
}

func TestKVM(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
		hint string
	}{
		{"missing", &fs.PathError{Op: "open", Path: "/dev/kvm", Err: fs.ErrNotExist}, "does not exist", "modprobe"},
		{"denied", &fs.PathError{Op: "open", Path: "/dev/kvm", Err: os.ErrPermission}, "not accessible", "usermod -aG kvm"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img"), kvm: tc.err}
			b := backendNamed(t, Run(context.Background(), h), "qemu")
			c := find(t, b, "kvm")
			if !b.Ready {
				t.Error("KVM is optional, backend must stay ready")
			}
			if c.Status != StatusWarn || !strings.Contains(c.Detail, tc.want) || !strings.Contains(c.Hint, tc.hint) {
				t.Errorf("kvm = %+v", c)
			}
		})
	}
}

func darwinHost() *fakeHost {
	return &fakeHost{
		os: "darwin", arch: "arm64", exe: "/opt/bk/backroom",
		tools:   tools("qemu-system-aarch64", "qemu-img", "swtpm", "packer"),
		paths:   map[string]bool{filepath.Join("/opt/bk", "backroom-vzhost"): true, rosettaRuntime: true},
		outputs: map[string]string{"sw_vers": "15.1\n", "codesign": "<key>" + vzEntKey + "</key>"},
		uefi:    true,
	}
}

func TestDarwinAllReady(t *testing.T) {
	r := Run(context.Background(), darwinHost())
	if !r.Ready {
		t.Fatalf("%+v", r)
	}
	for _, name := range []string{"vz", "qemu"} {
		if b := backendNamed(t, r, name); !b.Ready {
			t.Errorf("%s not ready: %s", name, b.Reason)
		}
	}
	if !backendNamed(t, r, "vz").Default || backendNamed(t, r, "qemu").Default {
		t.Error("default flag wrong")
	}
	for _, c := range backendNamed(t, r, "qemu").Checks {
		if c.Status != StatusOK {
			t.Errorf("%+v", c)
		}
	}
}

func TestDarwinVZFailures(t *testing.T) {
	t.Run("intel", func(t *testing.T) {
		h := darwinHost()
		h.arch = "amd64"
		b := backendNamed(t, Run(context.Background(), h), "vz")
		if b.Ready || find(t, b, "apple-silicon").Status != StatusFail {
			t.Errorf("%+v", b)
		}
	})
	t.Run("old macOS", func(t *testing.T) {
		h := darwinHost()
		h.outputs["sw_vers"] = "12.6.1"
		c := find(t, backendNamed(t, Run(context.Background(), h), "vz"), "macos-version")
		if c.Status != StatusFail || !strings.Contains(c.Detail, "too old") {
			t.Errorf("%+v", c)
		}
	})
	t.Run("sw_vers fails", func(t *testing.T) {
		h := darwinHost()
		h.outputs["sw_vers"] = ""
		h.outErr = map[string]error{"sw_vers": errors.New("x")}
		if c := find(t, backendNamed(t, Run(context.Background(), h), "vz"), "macos-version"); c.Status != StatusFail {
			t.Errorf("%+v", c)
		}
	})
	t.Run("no vzhost", func(t *testing.T) {
		h := darwinHost()
		h.paths = nil
		b := backendNamed(t, Run(context.Background(), h), "vz")
		c := find(t, b, "backroom-vzhost")
		if b.Ready || c.Status != StatusFail || !strings.Contains(c.Hint, "make build") {
			t.Errorf("%+v", b)
		}
		for _, c := range b.Checks {
			if c.Name == "vz-entitlement" {
				t.Error("entitlement checked without a helper")
			}
		}
	})
	t.Run("env override", func(t *testing.T) {
		h := darwinHost()
		h.paths = map[string]bool{"/x/vzhost": true}
		h.env = map[string]string{"BACKROOM_VZHOST": "/x/vzhost"}
		if c := find(t, backendNamed(t, Run(context.Background(), h), "vz"), "backroom-vzhost"); c.Status != StatusOK || c.Detail != "/x/vzhost" {
			t.Errorf("%+v", c)
		}
	})
	t.Run("env override missing", func(t *testing.T) {
		h := darwinHost()
		h.env = map[string]string{"BACKROOM_VZHOST": "/nope"}
		if c := find(t, backendNamed(t, Run(context.Background(), h), "vz"), "backroom-vzhost"); c.Status != StatusFail {
			t.Errorf("%+v", c)
		}
	})
	t.Run("on PATH", func(t *testing.T) {
		h := darwinHost()
		h.paths = nil
		h.tools["backroom-vzhost"] = "/usr/local/bin/backroom-vzhost"
		if c := find(t, backendNamed(t, Run(context.Background(), h), "vz"), "backroom-vzhost"); c.Status != StatusOK {
			t.Errorf("%+v", c)
		}
	})
	t.Run("signed without entitlement", func(t *testing.T) {
		h := darwinHost()
		h.outputs["codesign"] = "<dict></dict>"
		c := find(t, backendNamed(t, Run(context.Background(), h), "vz"), "vz-entitlement")
		if c.Status != StatusFail || !strings.Contains(c.Hint, "packaging/vz.entitlements") {
			t.Errorf("%+v", c)
		}
	})
	t.Run("unsigned", func(t *testing.T) {
		h := darwinHost()
		h.outputs["codesign"] = "code object is not signed at all"
		h.outErr = map[string]error{"codesign": errors.New("exit status 1")}
		c := find(t, backendNamed(t, Run(context.Background(), h), "vz"), "vz-entitlement")
		if c.Status != StatusFail || !strings.Contains(c.Detail, "unsigned") {
			t.Errorf("%+v", c)
		}
	})
	t.Run("no rosetta", func(t *testing.T) {
		h := darwinHost()
		h.paths = map[string]bool{filepath.Join("/opt/bk", "backroom-vzhost"): true}
		b := backendNamed(t, Run(context.Background(), h), "vz")
		c := find(t, b, "rosetta")
		if !b.Ready || c.Status != StatusWarn || !strings.Contains(c.Hint, "install-rosetta") {
			t.Errorf("%+v", b)
		}
	})
}

func TestDarwinQEMUOptional(t *testing.T) {
	h := darwinHost()
	h.tools = tools("qemu-system-aarch64", "qemu-img")
	h.uefi = false
	b := backendNamed(t, Run(context.Background(), h), "qemu")
	if !b.Ready {
		t.Fatalf("optional parts must not block: %+v", b)
	}
	for _, n := range []string{"swtpm", "packer", "uefi-firmware"} {
		c := find(t, b, n)
		if c.Status != StatusWarn || c.Required || c.Hint == "" {
			t.Errorf("%s = %+v", n, c)
		}
	}
	if c := find(t, b, "swtpm"); c.Hint != "brew install swtpm" {
		t.Errorf("hint = %q", c.Hint)
	}
}

func TestLinuxAMD64QEMUWarnsAboutMissingOVMF(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	b := backendNamed(t, Run(context.Background(), h), "qemu")
	c := find(t, b, "uefi-firmware")
	if !b.Ready || c.Status != StatusWarn || c.Required || !strings.Contains(c.Hint, "apt install ovmf") {
		t.Errorf("ready=%v check=%+v", b.Ready, c)
	}
	h.uefi = true
	if c := find(t, backendNamed(t, Run(context.Background(), h), "qemu"), "uefi-firmware"); c.Status != StatusOK {
		t.Errorf("with OVMF: %+v", c)
	}
}

func TestDarwinNoQEMU(t *testing.T) {
	h := darwinHost()
	h.tools = tools()
	h.uefi = false
	r := Run(context.Background(), h)
	if b := backendNamed(t, r, "qemu"); b.Ready || !r.Ready {
		t.Errorf("qemu should fail while vz keeps the host ready: %+v", r)
	}
	if c := find(t, backendNamed(t, r, "qemu"), "uefi-firmware"); c.Status != StatusWarn {
		t.Errorf("%+v", c)
	}
}

func windowsHost() *fakeHost {
	return &fakeHost{
		os: "windows", arch: "amd64", tools: tools("powershell.exe"),
		hv: hyperv.Preflight{ServiceRunning: true, CanManage: true},
	}
}

func TestWindows(t *testing.T) {
	r := Run(context.Background(), windowsHost())
	if !r.Ready || backendNamed(t, r, "hyperv").Reason != "" {
		t.Fatalf("%+v", r)
	}

	h := windowsHost()
	h.hv = hyperv.Preflight{}
	b := backendNamed(t, Run(context.Background(), h), "hyperv")
	if b.Ready || find(t, b, "hyper-v").Status != StatusFail || find(t, b, "hyper-v-access").Status != StatusFail {
		t.Errorf("%+v", b)
	}
	if !strings.Contains(find(t, b, "hyper-v").Hint, "Enable-WindowsOptionalFeature") {
		t.Errorf("hint missing")
	}

	h = windowsHost()
	h.hvErr = errors.New("denied")
	if b := backendNamed(t, Run(context.Background(), h), "hyperv"); b.Ready || !strings.Contains(b.Reason, "denied") {
		t.Errorf("%+v", b)
	}

	h = windowsHost()
	h.tools = tools()
	if b := backendNamed(t, Run(context.Background(), h), "hyperv"); b.Ready || len(b.Checks) != 1 {
		t.Errorf("%+v", b)
	}
}

func TestUnsupportedOS(t *testing.T) {
	r := Run(context.Background(), &fakeHost{os: "plan9", arch: "amd64"})
	if r.Ready || len(r.Backends) != 1 || !strings.Contains(r.Backends[0].Reason, "plan9") {
		t.Errorf("%+v", r)
	}
}

func TestSystemHost(t *testing.T) {
	var h SystemHost
	if h.OS() != runtime.GOOS || h.Arch() != runtime.GOARCH {
		t.Error("OS or Arch")
	}
	t.Setenv("BACKROOM_DOCTOR_TEST", "x")
	if h.Getenv("BACKROOM_DOCTOR_TEST") != "x" {
		t.Error("Getenv")
	}
	if p, err := h.Executable(); err != nil || p == "" {
		t.Error("Executable")
	}
	if _, err := h.LookPath("backroom-no-such-tool"); err == nil {
		t.Error("LookPath found a missing tool")
	}
	dir := t.TempDir()
	if !h.Exists(dir) || h.Exists(dir+"/nope") {
		t.Error("Exists")
	}
	if err := h.OpenRW(dir + "/nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("OpenRW missing = %v", err)
	}
	f := dir + "/f"
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.OpenRW(f); err != nil {
		t.Errorf("OpenRW = %v", err)
	}
	if runtime.GOOS != "windows" {
		out, err := h.Output(context.Background(), "echo", "hi")
		if err != nil || strings.TrimSpace(out) != "hi" {
			t.Errorf("Output = %q, %v", out, err)
		}
	}
	_, _, _ = h.FindUEFI("")
	_, _, _ = h.FindOVMF("")
	if runtime.GOOS != "windows" {
		_, _ = h.HyperV(context.Background())
	}
}

// A backend whose settings are half done makes `up` refuse every definition,
// because it might hold the VM; one with no settings is not asked.
func TestSystemHostFindVM(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BACKROOM_HOME", home)
	for _, k := range []string{"BACKROOM_PROXMOX_URL", "BACKROOM_LIBVIRT_URI", remote.EnvCredentials} {
		t.Setenv(k, "")
	}
	h := SystemHost{}
	if got, err := h.Home(); err != nil || got != home {
		t.Errorf("Home = %q, %v", got, err)
	}
	c := config.Config{Name: "box", Image: config.ImageRef{Name: "base", Tag: "latest"}}
	if found, err := h.FindVM(context.Background(), c.Name); err != nil || found {
		t.Errorf("no VM and no remote settings: found=%v err=%v", found, err)
	}
	if err := h.PreflightStart(context.Background(), c, ""); err != nil {
		t.Errorf("nothing in the way of a new VM: %v", err)
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" { // the default drivers that bind ports
		busy, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = busy.Close() }()
		c.Ports = []config.Port{{Host: config.Single(busy.Addr().(*net.TCPAddr).Port), Guest: config.Single(80)}}
		if err := h.PreflightStart(context.Background(), c, ""); err == nil || preflightHint(err) != preflightHint(&net.OpError{Op: "listen"}) {
			t.Errorf("a taken port: %v", err)
		}
	}
	t.Setenv("BACKROOM_PROXMOX_URL", "https://127.0.0.1:1")
	if _, err := h.FindVM(context.Background(), c.Name); err == nil || !strings.Contains(err.Error(), "BACKROOM_PROXMOX_TOKEN_ID") {
		t.Errorf("half of the Proxmox settings: %v", err)
	}
}

func TestSystemHostDiskSize(t *testing.T) {
	p := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(p, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := (SystemHost{}).DiskSize(context.Background(), p, "raw"); err != nil || n != 4096 {
		t.Errorf("raw size = %d, %v", n, err)
	}
	if _, err := (SystemHost{}).DiskSize(context.Background(), p, "qcow2"); err == nil {
		t.Error("read a size from a file that is no qcow2 image")
	}
}

func wslHost() *fakeHost {
	h := windowsHost()
	h.tools = tools("powershell.exe", "wsl.exe")
	h.outputs = map[string]string{"wsl.exe": "Default Version: 2\n"}
	return h
}

func TestWindowsWSL2(t *testing.T) {
	r := Run(context.Background(), wslHost())
	b := backendNamed(t, r, "wsl2")
	if !b.Ready || b.Default || find(t, b, "wsl").Status != StatusOK || find(t, b, "wsl-status").Status != StatusOK {
		t.Fatalf("%+v", b)
	}
	if !backendNamed(t, r, "hyperv").Default {
		t.Error("hyperv is no longer the Windows default")
	}

	// No wsl.exe.
	h := wslHost()
	h.tools = tools("powershell.exe")
	b = backendNamed(t, Run(context.Background(), h), "wsl2")
	if b.Ready || !strings.Contains(find(t, b, "wsl").Hint, "wsl --install") || len(b.Checks) != 1 {
		t.Errorf("%+v", b)
	}

	// wsl.exe answers with an error, in UTF-16 as it does to a pipe.
	h = wslHost()
	h.outErr = map[string]error{"wsl.exe": errors.New("exit status 1")}
	h.outputs["wsl.exe"] = "T\x00h\x00e\x00 \x00f\x00e\x00a\x00t\x00u\x00r\x00e\x00 \x00i\x00s\x00 \x00o\x00f\x00f\x00\r\x00\n\x00x\x00"
	b = backendNamed(t, Run(context.Background(), h), "wsl2")
	c := find(t, b, "wsl-status")
	if b.Ready || c.Status != StatusFail || !strings.Contains(c.Detail, "The feature is off") || strings.Contains(c.Detail, "\n") || !strings.Contains(c.Hint, "wsl --update") {
		t.Errorf("%+v", c)
	}
	// No output at all.
	h.outputs["wsl.exe"] = ""
	if c := find(t, backendNamed(t, Run(context.Background(), h), "wsl2"), "wsl-status"); !strings.Contains(c.Detail, "exit status 1") || strings.HasSuffix(c.Detail, ": ") {
		t.Errorf("%+v", c)
	}
}

func TestSaveStateChecks(t *testing.T) {
	ctx := context.Background()
	t.Run("vz on a Mac that can save", func(t *testing.T) {
		c := saveStateVZ(ctx, darwinHost())
		if c.Status != StatusOK || c.Required || c.For != "pause --save" || !strings.Contains(c.Detail, "macOS 15.1") {
			t.Errorf("%+v", c)
		}
	})
	t.Run("vz on macOS 13", func(t *testing.T) {
		h := darwinHost()
		h.outputs["sw_vers"] = "13.6\n"
		if c := saveStateVZ(ctx, h); c.Status != StatusWarn || c.Required || !strings.Contains(c.Detail, "need 14 or newer") {
			t.Errorf("%+v", c)
		}
		// Other drivers still work, so it never makes the backend not ready.
		if b := backendNamed(t, Run(ctx, h), "vz"); !b.Ready {
			t.Errorf("macOS 13 still runs guests: %s", b.Reason)
		}
	})
	t.Run("vz without sw_vers or on Intel", func(t *testing.T) {
		h := darwinHost()
		h.outErr = map[string]error{"sw_vers": errors.New("no")}
		if c := saveStateVZ(ctx, h); c.Status != StatusWarn || !strings.Contains(c.Detail, "sw_vers") {
			t.Errorf("%+v", c)
		}
		h = darwinHost()
		h.arch = "amd64"
		if c := saveStateVZ(ctx, h); c.Status != StatusWarn || !strings.Contains(c.Detail, "Apple silicon") {
			t.Errorf("%+v", c)
		}
	})
	t.Run("qemu versions", func(t *testing.T) {
		h := darwinHost()
		h.outputs["qemu-system-aarch64"] = "QEMU emulator version 11.1.3\nCopyright (c) 2003-2026\n"
		if c := saveStateQEMU(ctx, h, "qemu-system-aarch64"); c.Status != StatusOK || c.Required || !strings.Contains(c.Detail, "11.1 saves a guest straight to a file") {
			t.Errorf("%+v", c)
		}
		h.outputs["qemu-system-aarch64"] = "QEMU emulator version 8.2.0\n"
		if c := saveStateQEMU(ctx, h, "qemu-system-aarch64"); !strings.Contains(c.Detail, "straight to a file") {
			t.Errorf("8.2 is the first with file: %+v", c)
		}
		h.outputs["qemu-system-aarch64"] = "QEMU emulator version 6.2.0 (Debian 1:6.2+dfsg-2ubuntu6)\n"
		if c := saveStateQEMU(ctx, h, "qemu-system-aarch64"); c.Status != StatusOK || !strings.Contains(c.Detail, "through cat") {
			t.Errorf("%+v", c)
		}
		h.outputs["qemu-system-aarch64"] = "something unexpected\n"
		if c := saveStateQEMU(ctx, h, "qemu-system-aarch64"); c.Status != StatusOK || !strings.Contains(c.Detail, "not reported") {
			t.Errorf("%+v", c)
		}
		h.outErr = map[string]error{"qemu-system-aarch64": errors.New("exec format error")}
		if c := saveStateQEMU(ctx, h, "qemu-system-aarch64"); c.Status != StatusWarn || c.Required {
			t.Errorf("%+v", c)
		}
	})
	t.Run("the checks are on the reports", func(t *testing.T) {
		r := Run(ctx, darwinHost())
		if c := find(t, backendNamed(t, r, "vz"), "save-state"); c.For != "pause --save" {
			t.Errorf("vz: %+v", c)
		}
		if c := find(t, backendNamed(t, r, "qemu"), "save-state"); c.For != "pause --save" {
			t.Errorf("qemu: %+v", c)
		}
		cr := RunConfig(ctx, darwinHost(), cfgFor("qemu"), bundle("linux", "arm64", "qcow2", true))
		if c := find(t, cr.Backends[0], "save-state"); c.Required {
			t.Errorf("config report: %+v", c)
		}
	})
}
