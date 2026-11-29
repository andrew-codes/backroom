package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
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
	c := withDef(cfgFor(""), []config.Mount{{Source: "/a", Target: "/b"}}, nil, nil)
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
	c := withDef(cfgFor("qemu"), []config.Mount{{Source: "/a", Target: "C:/w", Mode: config.MountShare}}, nil, nil)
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
	c := withDef(cfgFor(""), []config.Mount{{Source: "/a", Target: "/b"}}, nil, nil)
	r := RunConfig(context.Background(), h, c, bundle("windows", "arm64", "vhdx", false))
	if d := find(t, r.Backends[0], "mounts"); r.Ready || !strings.Contains(d.Detail, "cifs") {
		t.Fatalf("%+v", d)
	}
}

func TestDefinitionChecksVZMacOSAgent(t *testing.T) {
	h := darwinHost()
	c := withDef(cfgFor(""), []config.Mount{{Source: "/a", Target: "/b", Mode: config.MountCopy}}, nil,
		[]config.Provision{{Name: "x", Run: "y"}})
	r := RunConfig(context.Background(), h, c, ImageInfo{Kind: ImageMacOS})
	b := r.Backends[0]
	if r.Ready || find(t, b, "mounts").Status != StatusFail || find(t, b, "provision").Status != StatusFail {
		t.Fatalf("%+v", b.Checks)
	}
	if h := find(t, b, "mounts").Hint; !strings.Contains(h, "guest-install.sh") {
		t.Errorf("hint = %q", h)
	}
	r = RunConfig(context.Background(), h, c, ImageInfo{Kind: ImageMacOS, AgentReady: true})
	if !r.Ready {
		t.Fatalf("agent present: %+v", r.Backends[0].Checks)
	}
	// A share mount needs no agent.
	c = withDef(cfgFor(""), []config.Mount{{Source: "/a", Target: "/b"}}, nil, nil)
	if r := RunConfig(context.Background(), h, c, ImageInfo{Kind: ImageMacOS}); !r.Ready {
		t.Fatalf("share without agent: %+v", r.Backends[0].Checks)
	}
}

func TestDefinitionChecksVZLinuxBundleHasAgent(t *testing.T) {
	h := darwinHost()
	c := withDef(cfgFor(""), []config.Mount{{Source: "/a", Target: "/b", Mode: config.MountCopy}}, nil,
		[]config.Provision{{Name: "x", Run: "y"}})
	if r := RunConfig(context.Background(), h, c, bundle("", "arm64", "raw", false)); !r.Ready {
		t.Fatalf("%+v", r.Backends[0].Checks)
	}
}

func TestDefinitionChecksSkippedWithoutGuest(t *testing.T) {
	h := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img")}
	r := RunConfig(context.Background(), h, withDef(cfgFor(""), []config.Mount{{Source: "/a", Target: "/b"}}, nil, nil), ImageInfo{})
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
