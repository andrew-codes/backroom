package doctor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

func hypervHost() *fakeHost {
	h := &fakeHost{os: "windows", arch: "amd64", tools: tools("powershell.exe")}
	h.hv.ServiceRunning, h.hv.CanManage = true, true
	return h
}

func withDef(c config.Config, mounts []config.Mount, ports []config.Port, prov []config.Provision) config.Config {
	c.Mounts, c.Ports, c.Provision = mounts, ports, prov
	return c
}

func TestDefinitionChecksPassAndCount(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	c := withDef(cfgFor(""), []config.Mount{{Source: t.TempDir(), Target: "/b"}}, nil, nil)
	r := RunConfig(context.Background(), h, c, bundle("", "amd64", "qcow2", true))
	b := r.Backends[0]
	if !r.Ready {
		t.Fatalf("%+v", r)
	}
	if d := find(t, b, "mounts"); d.Status != StatusOK || !strings.Contains(d.Detail, "(1)") {
		t.Errorf("mounts = %+v", d)
	}
	if d := find(t, b, "ports"); d.Status != StatusOK || d.Detail != "the definition has no ports" {
		t.Errorf("ports = %+v", d)
	}
	find(t, b, "provision")
}

func TestDefinitionChecksQEMUWindowsShare(t *testing.T) {
	h := darwinHost()
	c := withDef(cfgFor("qemu"), []config.Mount{{Source: t.TempDir(), Target: "C:/w", Mode: config.MountShare}}, nil, nil)
	r := RunConfig(context.Background(), h, c, bundle("windows", "arm64", "qcow2", false))
	d := find(t, r.Backends[0], "mounts")
	if d.Status != StatusFail || !strings.Contains(d.Detail, "share mount needs a Linux guest") || d.Hint == "" {
		t.Fatalf("%+v", d)
	}
	if r.Ready {
		t.Error("a refused mount must make the definition not ready")
	}
	if !strings.Contains(r.Backends[0].Reason, "mounts:") {
		t.Errorf("reason = %q", r.Backends[0].Reason)
	}
}

func TestDefinitionChecksProvisionShell(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	c := withDef(cfgFor(""), nil, nil, []config.Provision{{Name: "x", Run: "y", Shell: config.ShellCmd}})
	r := RunConfig(context.Background(), h, c, bundle("", "amd64", "qcow2", true))
	if d := find(t, r.Backends[0], "provision"); d.Status != StatusFail || d.Hint == "" {
		t.Fatalf("%+v", d)
	}
}

func TestDefinitionChecksHyperVPorts(t *testing.T) {
	h := hypervHost()
	c := withDef(cfgFor(""), nil, []config.Port{{Protocol: "udp"}}, nil)
	r := RunConfig(context.Background(), h, c, bundle("windows", "arm64", "vhdx", false))
	if d := find(t, r.Backends[0], "ports"); r.Ready || d.Status != StatusFail || !strings.Contains(d.Detail, "tcp only") {
		t.Fatalf("%+v", d)
	}
	c = withDef(cfgFor(""), nil, []config.Port{{Protocol: "tcp"}}, nil)
	if r := RunConfig(context.Background(), h, c, bundle("windows", "arm64", "vhdx", false)); !r.Ready {
		t.Fatalf("tcp is forwarded: %+v", r)
	}
}

func TestDefinitionChecksHyperVWindowsShare(t *testing.T) {
	h := hypervHost()
	c := withDef(cfgFor(""), []config.Mount{{Source: t.TempDir(), Target: "/b"}}, nil, nil)
	r := RunConfig(context.Background(), h, c, bundle("windows", "arm64", "vhdx", false))
	if d := find(t, r.Backends[0], "mounts"); r.Ready || !strings.Contains(d.Detail, "cifs") {
		t.Fatalf("%+v", d)
	}
}

func TestDefinitionChecksVZMacOSAgent(t *testing.T) {
	h := darwinHost()
	c := withDef(cfgFor(""), []config.Mount{{Source: t.TempDir(), Target: "/b", Mode: config.MountCopy}}, nil,
		[]config.Provision{{Name: "x", Run: "y"}})
	r := RunConfig(context.Background(), h, c, ImageInfo{Kind: ImageMacOS})
	b := r.Backends[0]
	if r.Ready || find(t, b, "mounts").Status != StatusFail || find(t, b, "provision").Status != StatusFail {
		t.Fatalf("%+v", b.Checks)
	}
	if h := find(t, b, "mounts").Hint; !strings.Contains(h, "guest-install.sh") {
		t.Errorf("hint = %q", h)
	}
	r = RunConfig(context.Background(), h, c, ImageInfo{Kind: ImageMacOS, MacOS: vzstore.Image{AgentReady: true}})
	if !r.Ready {
		t.Fatalf("agent present: %+v", r.Backends[0].Checks)
	}
	// A share mount needs no agent.
	c = withDef(cfgFor(""), []config.Mount{{Source: t.TempDir(), Target: "/b"}}, nil, nil)
	if r := RunConfig(context.Background(), h, c, ImageInfo{Kind: ImageMacOS}); !r.Ready {
		t.Fatalf("share without agent: %+v", r.Backends[0].Checks)
	}
}

func TestDefinitionChecksVZLinuxBundleHasAgent(t *testing.T) {
	h := darwinHost()
	c := withDef(cfgFor(""), []config.Mount{{Source: t.TempDir(), Target: "/b", Mode: config.MountCopy}}, nil,
		[]config.Provision{{Name: "x", Run: "y"}})
	if r := RunConfig(context.Background(), h, c, bundle("", "arm64", "raw", false)); !r.Ready {
		t.Fatalf("%+v", r.Backends[0].Checks)
	}
}

func TestDefinitionChecksSkippedWithoutGuest(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	r := RunConfig(context.Background(), h, withDef(cfgFor(""), []config.Mount{{Source: t.TempDir(), Target: "/b"}}, nil, nil), ImageInfo{})
	for _, c := range r.Backends[0].Checks {
		if c.Name == "mounts" {
			t.Errorf("no guest, no mounts check: %+v", c)
		}
	}
	// A macOS image on qemu is an image-backend failure; no guest to judge.
	r = RunConfig(context.Background(), darwinHost(), cfgFor("qemu"), ImageInfo{Kind: ImageMacOS})
	for _, c := range r.Backends[0].Checks {
		if c.Name == "mounts" {
			t.Errorf("macOS image on qemu: %+v", c)
		}
	}
}

// checkNamed is the check of that name, or false when the report has none.
func checkNamed(r Report, name string) (Check, bool) {
	for _, c := range r.Backends[0].Checks {
		if c.Name == name {
			return c, true
		}
	}
	return Check{}, false
}

// Every refusal of `up` that doctor can read before a VM exists makes the
// definition not ready, whichever backend it is for.
func TestDefinitionRefusedByUp(t *testing.T) {
	linux := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	tpm := true
	withTPM := bundle("windows", "arm64", "qcow2", false)
	withTPM.Manifest.TPM = &tpm
	inRegistry := func(img ImageInfo, size uint64) ImageInfo {
		img.Registry, img.DiskBytes = "reg.example/team/img:1", size
		return img
	}
	onHost := func(img ImageInfo) ImageInfo { img.Dir = "/images/x"; return img }
	sized := func(h *fakeHost, n uint64, err error) *fakeHost { h.diskSize, h.diskErr = n, err; return h }
	for _, tc := range []struct {
		name    string
		h       *fakeHost
		backend string
		img     ImageInfo
		change  func(c *config.Config)
		check   string
		detail  string
	}{
		{"display scale on qemu", linux, "", bundle("", "amd64", "qcow2", false),
			func(c *config.Config) { c.Display.Scale = 2 }, "display", "scale"},
		{"windows memory on qemu", darwinHost(), "qemu", bundle("windows", "arm64", "qcow2", false),
			func(c *config.Config) { c.Resources.Memory = config.GiB }, "resources", "2GiB"},
		{"no network on utm", utmHost(), "utm", bundle("", "arm64", "qcow2", false),
			func(c *config.Config) { c.Network.Mode = config.NetworkNone }, "network-mode", "network device"},
		{"share mount on utm", utmHost(), "utm", bundle("", "arm64", "qcow2", false),
			func(c *config.Config) { c.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/w"}} }, "mounts", "share"},
		{"bigger raw disk on utm", sized(utmHost(), 10<<30, nil), "utm", onHost(bundle("", "arm64", "raw", false)),
			func(c *config.Config) { c.Resources.Disk = 30 * config.GiB }, "resources", "qcow2 drives only"},
		{"bigger raw disk on utm, image in a registry", utmHost(), "utm", inRegistry(bundle("", "arm64", "raw", false), 10<<30),
			func(c *config.Config) { c.Resources.Disk = 30 * config.GiB }, "resources", "qcow2 drives only"},
		{"smaller disk on qemu", sized(&fakeHost{os: "linux", arch: "amd64", tools: linux.tools}, 20<<30, nil), "", onHost(bundle("", "amd64", "qcow2", false)),
			func(c *config.Config) { c.Resources.Disk = 10 * config.GiB }, "resources", "smaller than the image's disk (20GiB)"},
		{"smaller disk on qemu, image in a registry", linux, "", inRegistry(bundle("", "amd64", "qcow2", false), 20<<30),
			func(c *config.Config) { c.Resources.Disk = 10 * config.GiB }, "resources", "smaller than the image's disk (20GiB)"},
		{"unreadable disk on qemu", sized(&fakeHost{os: "linux", arch: "amd64", tools: linux.tools}, 0, errors.New("not a qcow2 image")), "", onHost(bundle("", "amd64", "qcow2", false)),
			nil, "resources", "not a qcow2 image"},
		{"bigger disk on hyperv", sized(hypervHost(), 10<<30, nil), "", onHost(bundle("", "amd64", "vhdx", false)),
			nil, "resources", "larger than the image's base disk"},
		{"unreadable disk on hyperv", sized(hypervHost(), 0, errors.New("Get-VHD failed")), "", onHost(bundle("", "amd64", "vhdx", false)),
			nil, "resources", "Get-VHD failed"},
		{"missing mount source", linux, "", bundle("", "amd64", "qcow2", false),
			func(c *config.Config) {
				c.Mounts = []config.Mount{{Source: "/no/such/dir", Target: "/w", Mode: config.MountCopy}}
			}, "mounts", "does not exist on this host"},
		{"tpm under hvf", darwinHost(), "qemu", withTPM, nil, "image-backend", "TPM"},
		{"container without a network", containerHost(), "container", ImageInfo{},
			func(c *config.Config) { c.Network.Mode = config.NetworkNone }, "network-mode", "always attaches a network"},
		{"container display", containerHost(), "container", ImageInfo{},
			func(c *config.Config) { c.Display.Scale = 2 }, "display", "display.scale 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cfgFor(tc.backend)
			if r := RunConfig(context.Background(), tc.h, c, tc.img); tc.change != nil && !r.Ready {
				t.Fatalf("not ready before the change: %+v", r.Backends[0])
			}
			if tc.change != nil {
				tc.change(&c)
			}
			r := RunConfig(context.Background(), tc.h, c, tc.img)
			got := find(t, r.Backends[0], tc.check)
			if r.Ready || got.Status != StatusFail || got.Hint == "" || !strings.Contains(got.Detail, tc.detail) {
				t.Errorf("ready=%v, %s = %+v, want a failure that says %q", r.Ready, tc.check, got, tc.detail)
			}
		})
	}
}

// With no resources.disk the guest gets the image's own size when that is over
// the default, and doctor names the size the guest will have.
func TestOmittedDiskReportsTheImageSize(t *testing.T) {
	img := bundle("windows", "amd64", "qcow2", false)
	img.Dir = "/images/x"
	c := cfgFor("")
	c.Resources.DiskOmitted = true
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img", "swtpm"), uefi: true}
	for size, want := range map[uint64]string{64 << 30: "a 64GiB disk (the image's own size)", 4 << 30: "a 20GiB disk"} {
		h.diskSize = size
		r := RunConfig(context.Background(), h, c, img)
		if d := find(t, r.Backends[0], "resources"); !r.Ready || !strings.HasSuffix(d.Detail, want) {
			t.Errorf("image of %d bytes: ready=%v resources = %+v, want %q", size, r.Ready, d, want)
		}
	}
}

// BACK-164: doctor reads libvirt's disk the way qemu's is read, so a written
// size below the image's is refused and an omitted one reports the image's own.
func TestLibvirtDiskNeverSmallerThanTheImage(t *testing.T) {
	h := linuxHost()
	h.remotes[config.BackendLibvirt] = goodProbe()
	h.diskSize = 24 << 30
	img := bundle("", "amd64", "qcow2", false)
	img.Dir = "/images/x"
	c := cfgFor("libvirt")
	c.Resources.Disk = 20 * config.GiB
	r := RunConfig(context.Background(), h, c, img)
	if d := find(t, r.Backends[0], "resources"); r.Ready || d.Status != StatusFail || !strings.Contains(d.Detail, "smaller than the image's disk (24GiB)") {
		t.Errorf("written 20GiB: ready=%v resources = %+v", r.Ready, d)
	}
	c.Resources.DiskOmitted = true
	r = RunConfig(context.Background(), h, c, img)
	if d := find(t, r.Backends[0], "resources"); !r.Ready || !strings.HasSuffix(d.Detail, "a 24GiB disk (the image's own size)") {
		t.Errorf("omitted: ready=%v resources = %+v", r.Ready, d)
	}
}

// A vhdx or vmdk keeps its size deep inside the file, so for one that is still in
// a registry doctor says what it could not judge.
func TestDiskSizeUnknownUntilPulled(t *testing.T) {
	img := bundle("", "amd64", "vhdx", false)
	img.Registry = "reg.example/team/img:1"
	r := RunConfig(context.Background(), hypervHost(), cfgFor(""), img)
	if c := find(t, r.Backends[0], "resources"); !r.Ready || !strings.Contains(c.Detail, "known only once `up` has pulled it") {
		t.Errorf("ready=%v resources = %+v", r.Ready, c)
	}
	if c := find(t, r.Backends[0], "image"); !strings.Contains(c.Detail, "`up` pulls it from reg.example/team/img:1") {
		t.Errorf("image = %+v", c)
	}
	linux := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	for _, tc := range []struct {
		name string
		img  ImageInfo
		size uint64
		gap  bool
	}{
		{"vmdk", bundle("", "amd64", "vmdk", false), 0, true},
		{"qcow2", bundle("", "amd64", "qcow2", false), 5 << 30, false},
		// A guest that boots a kernel with no image disk has no size to compare.
		{"no disk", ImageInfo{Kind: ImageBundle, Manifest: &image.Manifest{Schema: 1, Arch: "amd64", Kernel: "vmlinuz"}}, 0, false},
	} {
		tc.img.Registry, tc.img.DiskBytes = "reg.example/team/img:1", tc.size
		r = RunConfig(context.Background(), linux, cfgFor(""), tc.img)
		if c := find(t, r.Backends[0], "resources"); c.Status != StatusOK || strings.Contains(c.Detail, "known only") != tc.gap {
			t.Errorf("%s on qemu: resources = %+v, want the gap named: %t", tc.name, c, tc.gap)
		}
	}
}

func TestStatePathCheck(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	img := bundle("", "amd64", "qcow2", false)
	if r := RunConfig(context.Background(), h, cfgFor(""), img); !r.Ready || find(t, r.Backends[0], "state-path").Status != StatusOK {
		t.Errorf("short home: %+v", r.Backends[0])
	}
	h.home = "/" + strings.Repeat("d", 100)
	r := RunConfig(context.Background(), h, cfgFor(""), img)
	if c := find(t, r.Backends[0], "state-path"); r.Ready || c.Status != StatusFail || !strings.Contains(c.Hint, "BACKROOM_HOME") {
		t.Errorf("long home: %+v", c)
	}
	h.home, h.homeErr = "", errors.New("no home directory")
	if r := RunConfig(context.Background(), h, cfgFor(""), img); r.Ready {
		t.Errorf("no home: %+v", r.Backends[0])
	}
	// The Hyper-V driver keeps no socket.
	if c, has := checkNamed(RunConfig(context.Background(), hypervHost(), cfgFor(""), bundle("", "amd64", "vhdx", false)), "state-path"); has {
		t.Errorf("hyperv: %+v", c)
	}
}

func TestUpPreflight(t *testing.T) {
	img := bundle("", "amd64", "qcow2", false)
	img.Dir = "/images/abc"
	all := tools("qemu-system-x86_64", "qemu-img")
	incomplete := errors.New("proxmox: proxmox is incomplete: set BACKROOM_PROXMOX_NODE")
	for name, tc := range map[string]struct {
		h          fakeHost
		ready      bool
		hint       string
		preflights int
	}{
		"nothing in the way":     {fakeHost{tools: all}, true, "", 1},
		"the VM exists":          {fakeHost{tools: all, found: true, preErr: backend.ErrExists}, true, "", 0},
		"a backend is half set":  {fakeHost{tools: all, findErr: incomplete}, false, "unset its settings", 0},
		"two macOS guests run":   {fakeHost{tools: all, preErr: fmt.Errorf("%w (running: a, b)", vzstore.ErrGuestLimit)}, false, "backroom down", 1},
		"the name is taken":      {fakeHost{tools: all, preErr: fmt.Errorf("%w: web", backend.ErrExists)}, false, "another name", 1},
		"a port is taken":        {fakeHost{tools: all, preErr: fmt.Errorf("ports: %w", &net.OpError{Op: "listen", Err: errors.New("in use")})}, false, "another host port", 1},
		"the hypervisor refuses": {fakeHost{tools: all, preErr: errors.New("access denied")}, false, "fix what the detail names", 1},
	} {
		t.Run(name, func(t *testing.T) {
			h := tc.h
			h.os, h.arch = "linux", "amd64"
			r := RunConfig(context.Background(), &h, cfgFor(""), img)
			c := find(t, r.Backends[0], "up-preflight")
			if r.Ready != tc.ready || !strings.Contains(c.Hint, tc.hint) || (c.Hint == "") != tc.ready {
				t.Errorf("ready=%v check=%+v", r.Ready, c)
			}
			if len(h.finds) != 1 || h.finds[0] != cfgFor("").Name {
				t.Errorf("looked for %q", h.finds)
			}
			if len(h.preflights) != tc.preflights || tc.preflights == 1 && h.preflights[0] != img.Dir {
				t.Errorf("preflights with images %q, want %d", h.preflights, tc.preflights)
			}
		})
	}
	// A driver whose tool is missing would fail the preflight for that again, but
	// the other backends still have to answer.
	h := &fakeHost{os: "linux", arch: "amd64", preErr: errors.New("no qemu")}
	if c, has := checkNamed(RunConfig(context.Background(), h, cfgFor(""), img), "up-preflight"); has {
		t.Errorf("without the tool: %+v", c)
	}
	h.findErr = incomplete
	if c, has := checkNamed(RunConfig(context.Background(), h, cfgFor(""), img), "up-preflight"); !has || c.Status != StatusFail {
		t.Errorf("without the tool and with a half set backend: %+v", c)
	}
}

func TestRegistryImageThatCannotBeRead(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	r := RunConfig(context.Background(), h, cfgFor(""), ImageInfo{Registry: "reg.example/team/img:1", Err: errors.New("MANIFEST_UNKNOWN")})
	if c := find(t, r.Backends[0], "image"); r.Ready || !strings.Contains(c.Hint, "backroom image pull reg.example/team/img:1") {
		t.Errorf("image = %+v", c)
	}
}
