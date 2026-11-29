package doctor

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
)

func fcHost() *fakeHost {
	return &fakeHost{
		os: "linux", arch: "amd64",
		tools:   tools("firecracker", "ip", "iptables", "qemu-system-x86_64", "qemu-img"),
		outputs: map[string]string{"id": "0\n"},
	}
}

func fcCfg(mode string) config.Config {
	c := cfgFor("firecracker")
	c.Network.Mode = mode
	return c
}

func fcBundle(arch, format string, kernel bool) ImageInfo {
	m := &image.Manifest{Schema: 1, Arch: arch, Disk: "d", DiskFormat: format}
	if kernel {
		m.Kernel = "vmlinux"
	}
	return ImageInfo{Kind: ImageBundle, Manifest: m}
}

func TestRunListsFirecrackerOnLinux(t *testing.T) {
	r := Run(context.Background(), fcHost())
	b := backendNamed(t, r, "firecracker")
	if b.Default || !b.Ready {
		t.Fatalf("%+v", b)
	}
	for _, name := range []string{"firecracker", "kvm", "ip", "net-admin", "iptables"} {
		find(t, b, name)
	}
}

func TestFirecrackerNeedsBinaryAndKVM(t *testing.T) {
	h := fcHost()
	h.tools = tools("ip", "iptables")
	h.kvm = fs.ErrNotExist
	r := RunConfig(context.Background(), h, fcCfg(""), fcBundle("amd64", "raw", true))
	b := r.Backends[0]
	if r.Ready || b.Name != "firecracker" {
		t.Fatalf("%+v", r)
	}
	if c := find(t, b, "firecracker"); c.Status != StatusFail || !strings.Contains(c.Hint, "releases") {
		t.Errorf("binary: %+v", c)
	}
	if c := find(t, b, "kvm"); c.Status != StatusFail || !strings.Contains(c.Detail, "no software fallback") {
		t.Errorf("kvm: %+v", c)
	}
	h.kvm = os.ErrPermission
	r = RunConfig(context.Background(), h, fcCfg(""), fcBundle("amd64", "raw", true))
	if c := find(t, r.Backends[0], "kvm"); c.Status != StatusFail || !strings.Contains(c.Hint, "usermod") {
		t.Errorf("kvm denied: %+v", c)
	}
}

func TestFirecrackerBinaryEnv(t *testing.T) {
	h := fcHost()
	h.tools = tools("ip")
	h.env = map[string]string{"BACKROOM_FIRECRACKER_BIN": "/opt/fc"}
	h.paths = map[string]bool{"/opt/fc": true}
	if c := firecrackerBinary(h); c.Status != StatusOK || !strings.Contains(c.Detail, "/opt/fc") {
		t.Errorf("%+v", c)
	}
	h.paths = nil
	if c := firecrackerBinary(h); c.Status != StatusFail || !strings.Contains(c.Detail, "does not exist") {
		t.Errorf("%+v", c)
	}
}

func TestFirecrackerNetworkChecks(t *testing.T) {
	h := fcHost()
	h.outputs = map[string]string{"id": "1000\n"}
	h.outErr = map[string]error{"sudo": errors.New("a password is required")}
	r := RunConfig(context.Background(), h, fcCfg(""), fcBundle("amd64", "raw", true))
	if c := find(t, r.Backends[0], "net-admin"); r.Ready || c.Status != StatusFail || !strings.Contains(c.Hint, "network.mode: none") {
		t.Errorf("unprivileged: ready=%v %+v", r.Ready, c)
	}
	// network.mode none needs neither the tools nor the privilege.
	r = RunConfig(context.Background(), h, fcCfg("none"), fcBundle("amd64", "raw", true))
	if !r.Ready {
		t.Errorf("none: %+v", r.Backends[0])
	}
	for _, c := range r.Backends[0].Checks {
		if c.Name == "ip" || c.Name == "net-admin" {
			t.Errorf("none still checks %s", c.Name)
		}
	}
	// Passwordless sudo is enough.
	h.outErr = nil
	r = RunConfig(context.Background(), h, fcCfg(""), fcBundle("amd64", "raw", true))
	if c := find(t, r.Backends[0], "net-admin"); !r.Ready || !strings.Contains(c.Detail, "sudo") {
		t.Errorf("sudo: %+v", c)
	}
	// Missing iptables only warns: the guest still reaches the host.
	h.tools = tools("firecracker", "ip")
	r = RunConfig(context.Background(), h, fcCfg(""), fcBundle("amd64", "raw", true))
	if c := find(t, r.Backends[0], "iptables"); !r.Ready || c.Status != StatusWarn || c.Required {
		t.Errorf("iptables: ready=%v %+v", r.Ready, c)
	}
}

func TestFirecrackerImageChecks(t *testing.T) {
	h := fcHost()
	cases := []struct {
		name string
		img  ImageInfo
		want string
	}{
		{"arch", fcBundle("arm64", "raw", true), "runs guests natively only"},
		{"no kernel", fcBundle("amd64", "raw", false), "needs a kernel"},
		{"qcow2", fcBundle("amd64", "qcow2", true), "raw disks only"},
		{"windows", bundle("windows", "arm64", "qcow2", false), "Linux guests only"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := RunConfig(context.Background(), h, fcCfg(""), tc.img)
			if r.Ready {
				t.Fatalf("ready: %+v", r.Backends[0])
			}
			var found bool
			for _, c := range r.Backends[0].Checks {
				if c.Status == StatusFail && strings.Contains(c.Detail, tc.want) {
					found = true
				}
			}
			if !found {
				t.Errorf("no failing check mentions %q: %+v", tc.want, r.Backends[0].Checks)
			}
		})
	}
	r := RunConfig(context.Background(), h, fcCfg(""), fcBundle("amd64", "raw", true))
	if !r.Ready || r.Config.Backend != "firecracker" {
		t.Errorf("%+v", r)
	}
	// An initramfs-only image has no disk and boots.
	img := fcBundle("amd64", "", true)
	img.Manifest.Disk = ""
	if r := RunConfig(context.Background(), h, fcCfg(""), img); !r.Ready {
		t.Errorf("initramfs only: %+v", r.Backends[0])
	}
}

func TestFirecrackerNotOnMac(t *testing.T) {
	r := RunConfig(context.Background(), darwinHost(), fcCfg(""), fcBundle("arm64", "raw", true))
	if r.Ready || !strings.Contains(r.Backends[0].Checks[0].Detail, "not available on darwin") {
		t.Fatalf("%+v", r)
	}
}
