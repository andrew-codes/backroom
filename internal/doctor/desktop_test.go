package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
)

func TestDesktopBackendsInHostReport(t *testing.T) {
	for _, os := range []string{"linux", "darwin", "windows"} {
		h := darwinHost()
		h.os = os
		r := Run(context.Background(), h)
		vb, vm := backendNamed(t, r, "virtualbox"), backendNamed(t, r, "vmware")
		if vb.Default || vm.Default || vb.Ready || vm.Ready {
			t.Errorf("%s: %+v %+v", os, vb, vm)
		}
		if c := find(t, vb, "VBoxManage"); c.Status != StatusFail || c.Hint == "" {
			t.Errorf("%s: %+v", os, c)
		}
		if c := find(t, vm, "vmrun"); c.Status != StatusFail || c.Hint == "" {
			t.Errorf("%s: %+v", os, c)
		}
	}
	// With the tools installed, they are ready and the host is ready through them.
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("VBoxManage", "vmrun"), outputs: map[string]string{"/p/VBoxManage": "7.1.4r1\n"}}
	h.tools["VBoxManage"] = "/p/VBoxManage"
	r := Run(context.Background(), h)
	if !backendNamed(t, r, "virtualbox").Ready || !backendNamed(t, r, "vmware").Ready || !r.Ready {
		t.Errorf("%+v", r)
	}
	if c := find(t, backendNamed(t, r, "virtualbox"), "virtualbox"); !strings.Contains(c.Detail, "7.1.4r1") {
		t.Errorf("version: %+v", c)
	}
}

func TestVirtualBoxChecks(t *testing.T) {
	ctx := context.Background()
	h := &fakeHost{os: "windows", arch: "amd64", paths: map[string]bool{`C:\Program Files\Oracle\VirtualBox\VBoxManage.exe`: true}}
	c := checkVirtualBox(ctx, h, nil)
	if c[0].Status != StatusOK || !strings.Contains(c[0].Detail, "VBoxManage.exe") {
		t.Errorf("install location: %+v", c)
	}
	// A broken tool is a failure with the install hint.
	h.outErr = map[string]error{`C:\Program Files\Oracle\VirtualBox\VBoxManage.exe`: errors.New("exit 1")}
	c = checkVirtualBox(ctx, h, nil)
	if last := c[len(c)-1]; last.Status != StatusFail || !strings.Contains(last.Hint, "winget") {
		t.Errorf("broken tool: %+v", c)
	}
	// An override that does not exist fails.
	h.env = map[string]string{"BACKROOM_VBOXMANAGE": "/nope"}
	if c := checkVirtualBox(ctx, h, nil); c[0].Status != StatusFail || !strings.Contains(c[0].Detail, "/nope") {
		t.Errorf("override: %+v", c)
	}
	for os, want := range map[string]string{"darwin": "brew install --cask virtualbox", "linux": "virtualbox.org"} {
		h := &fakeHost{os: os, arch: "amd64"}
		if c := checkVirtualBox(ctx, h, nil); !strings.Contains(c[0].Hint, want) {
			t.Errorf("%s hint = %q", os, c[0].Hint)
		}
	}
}

func TestVMwareChecks(t *testing.T) {
	for os, want := range map[string]string{"darwin": "vmware.com/products/desktop-hypervisor/workstation-and-fusion", "windows": "vmware.com/products/desktop-hypervisor/workstation-and-fusion", "linux": "vmware.com/products/desktop-hypervisor/workstation-and-fusion"} {
		h := &fakeHost{os: os, arch: "amd64"}
		if c := checkVMware(h, nil); !strings.Contains(c[0].Hint, want) {
			t.Errorf("%s hint = %q", os, c[0].Hint)
		}
	}
	h := &fakeHost{os: "darwin", arch: "arm64", paths: map[string]bool{"/Applications/VMware Fusion.app/Contents/Library/vmrun": true}, env: map[string]string{"BACKROOM_VMWARE_PRODUCT": "player"}}
	c := checkVMware(h, nil)
	if c[0].Status != StatusOK || len(c) != 2 || c[1].Name != "vmware-product" || c[1].Status != StatusFail {
		t.Errorf("%+v", c)
	}
	h.env["BACKROOM_VMWARE_PRODUCT"] = "fusion"
	if c := checkVMware(h, nil); len(c) != 1 {
		t.Errorf("%+v", c)
	}
}

func desktopHost(os, arch string) *fakeHost {
	return &fakeHost{os: os, arch: arch, tools: tools("VBoxManage", "vmrun"), outputs: map[string]string{}}
}

func TestDesktopConfigScope(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"virtualbox", "vmware"} {
		format := map[string]string{"virtualbox": "vdi", "vmware": "vmdk"}[name]
		h := desktopHost("linux", "amd64")
		r := RunConfig(ctx, h, cfgFor(name), bundle("linux", "amd64", format, false))
		if !r.Ready || r.Backends[0].Name != name || r.Backends[0].Default {
			t.Fatalf("%s: %+v", name, r)
		}
		if find(t, r.Backends[0], "guest-arch").Status != StatusOK || find(t, r.Backends[0], "image-backend").Status != StatusOK {
			t.Errorf("%s: %+v", name, r.Backends[0].Checks)
		}
		// An image of another architecture cannot run: no emulation.
		r = RunConfig(ctx, h, cfgFor(name), bundle("linux", "arm64", format, false))
		if r.Ready || find(t, r.Backends[0], "guest-arch").Hint == "" {
			t.Errorf("%s arm64 image on amd64 host: %+v", name, r)
		}
		// A disk the tool cannot open fails with the conversion command.
		r = RunConfig(ctx, h, cfgFor(name), bundle("linux", "amd64", "qcow2", false))
		c := find(t, r.Backends[0], "image-backend")
		if r.Ready || !strings.Contains(c.Hint, "qemu-img convert") {
			t.Errorf("%s qcow2: %+v", name, c)
		}
		kernel := bundle("linux", "amd64", "", true)
		kernel.Manifest.Disk = ""
		r = RunConfig(ctx, h, cfgFor(name), kernel)
		if r.Ready || !strings.Contains(find(t, r.Backends[0], "image-backend").Detail, "boots a disk") {
			t.Errorf("%s kernel only: %+v", name, r.Backends[0].Checks)
		}
	}
}

func TestDesktopConfigRefusals(t *testing.T) {
	ctx := context.Background()
	h := desktopHost("darwin", "amd64")
	c := cfgFor("virtualbox")
	c.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/b"}}
	r := RunConfig(ctx, h, c, bundle("linux", "amd64", "vdi", false))
	if r.Ready || find(t, r.Backends[0], "mounts").Hint == "" {
		t.Errorf("share mount: %+v", r.Backends[0].Checks)
	}
	c.Mounts[0].Mode = config.MountCopy
	if r := RunConfig(ctx, h, c, bundle("linux", "amd64", "vdi", false)); !r.Ready {
		t.Errorf("copy mount: %+v", r.Backends[0].Checks)
	}
	// Ports work on VirtualBox and not on VMware.
	c.Ports = []config.Port{{}}
	if r := RunConfig(ctx, h, c, bundle("linux", "amd64", "vdi", false)); !r.Ready {
		t.Errorf("virtualbox ports: %+v", r.Backends[0].Checks)
	}
	c.Backend = "vmware"
	r = RunConfig(ctx, h, c, bundle("linux", "amd64", "vmdk", false))
	if r.Ready || !strings.Contains(find(t, r.Backends[0], "ports").Detail, "per-VM port forwarding") {
		t.Errorf("vmware ports: %+v", r.Backends[0].Checks)
	}
}

func TestDesktopBackendOfferedEverywhere(t *testing.T) {
	for _, os := range []string{"linux", "darwin", "windows"} {
		var found int
		for _, n := range backendsOf(os) {
			if n == config.BackendVirtualBox || n == config.BackendVMware {
				found++
			}
		}
		if found != 2 {
			t.Errorf("%s offers %v", os, backendsOf(os))
		}
	}
}
