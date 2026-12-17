package doctor

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/remote"
)

func linuxHost() *fakeHost {
	return &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64", "qemu-img", "virsh"), remotes: map[string]RemoteProbe{}}
}

func goodProbe() RemoteProbe {
	return RemoteProbe{Configured: true, Origin: "environment", Now: time.Unix(1000, 0)}
}

func TestRunOmitsUnconfiguredRemoteBackends(t *testing.T) {
	r := Run(context.Background(), linuxHost())
	for _, b := range r.Backends {
		if b.Name == config.BackendProxmox || b.Name == config.BackendLibvirt {
			t.Fatalf("unconfigured remote backend listed: %+v", b)
		}
	}
}

func TestRunReportsConfiguredRemoteBackends(t *testing.T) {
	h := linuxHost()
	p := goodProbe()
	p.Guests = []remote.Guest{
		{Name: "a", Labels: remote.Labels{Expires: time.Unix(10, 0)}},
		{Name: "b", Labels: remote.Labels{Expires: time.Unix(5000, 0)}},
	}
	h.remotes[config.BackendProxmox] = p
	h.remotes[config.BackendLibvirt] = RemoteProbe{Err: errors.New("BACKROOM_LIBVIRT_URI is missing")}
	r := Run(context.Background(), h)
	px, lv := backendNamed(t, r, config.BackendProxmox), backendNamed(t, r, config.BackendLibvirt)
	if px.Name != "proxmox" || !px.Ready || px.Default {
		t.Errorf("proxmox = %+v", px)
	}
	leak := find(t, px, "leaked-guests")
	if leak.Status != StatusWarn || leak.Required || !strings.Contains(leak.Detail, "a") || !strings.Contains(leak.Hint, "reap") {
		t.Errorf("leak = %+v", leak)
	}
	if lv.Ready || find(t, lv, "settings").Status != StatusFail {
		t.Errorf("libvirt = %+v", lv)
	}
}

func TestRemoteChecks(t *testing.T) {
	cases := map[string]struct {
		kind   string
		probe  func(*RemoteProbe)
		check  string
		status string
		in     string
	}{
		"verified":       {config.BackendProxmox, func(*RemoteProbe) {}, "tls", StatusOK, "system roots"},
		"pinned":         {config.BackendProxmox, func(p *RemoteProbe) { p.Pinned = true }, "tls", StatusOK, "pinned"},
		"ca":             {config.BackendProxmox, func(p *RemoteProbe) { p.CAFile = true }, "tls", StatusOK, "CA file"},
		"insecure":       {config.BackendProxmox, func(p *RemoteProbe) { p.Insecure = true }, "tls", StatusWarn, "OFF"},
		"down":           {config.BackendProxmox, func(p *RemoteProbe) { p.CheckErr = errors.New("401 unauthorized") }, "control-plane", StatusFail, "401"},
		"libvirt down":   {config.BackendLibvirt, func(p *RemoteProbe) { p.CheckErr = errors.New("ssh: denied") }, "control-plane", StatusFail, "ssh"},
		"list failed":    {config.BackendProxmox, func(p *RemoteProbe) { p.ListErr = errors.New("403") }, "leaked-guests", StatusWarn, "403"},
		"none leaked":    {config.BackendProxmox, func(p *RemoteProbe) { p.Guests = []remote.Guest{{Name: "x"}} }, "leaked-guests", StatusOK, "none past"},
		"many leaked":    {config.BackendProxmox, func(p *RemoteProbe) { p.Guests = manyExpired(7) }, "leaked-guests", StatusWarn, "and 2 more"},
		"zero time":      {config.BackendProxmox, func(p *RemoteProbe) { p.Now = time.Time{}; p.Guests = manyExpired(1) }, "leaked-guests", StatusWarn, "g0"},
		"libvirt leaked": {config.BackendLibvirt, func(p *RemoteProbe) { p.Guests = manyExpired(1) }, "leaked-guests", StatusWarn, "g0"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := linuxHost()
			p := goodProbe()
			tc.probe(&p)
			c := find(t, finish(tc.kind, false, checkRemote(h, tc.kind, p)), tc.check)
			if c.Status != tc.status || !strings.Contains(c.Detail, tc.in) {
				t.Errorf("%s = %+v", tc.check, c)
			}
		})
	}
}

func manyExpired(n int) []remote.Guest {
	var gs []remote.Guest
	for i := range n {
		gs = append(gs, remote.Guest{Name: "g" + string(rune('0'+i)), Labels: remote.Labels{Expires: time.Unix(1, 0)}})
	}
	return gs
}

func TestRemoteLibvirtNeedsVirshAndUnix(t *testing.T) {
	h := &fakeHost{os: "darwin", arch: "arm64", tools: tools()}
	b := finish("libvirt", false, checkRemote(h, "libvirt", goodProbe()))
	c := find(t, b, "virsh")
	if c.Status != StatusFail || !strings.Contains(c.Hint, "brew install libvirt") {
		t.Errorf("virsh = %+v", c)
	}
	h = &fakeHost{os: "linux", arch: "amd64", tools: tools()}
	if c := find(t, finish("libvirt", false, checkRemote(h, "libvirt", goodProbe())), "virsh"); !strings.Contains(c.Hint, "libvirt-clients") {
		t.Errorf("linux hint = %+v", c)
	}
	h = &fakeHost{os: "windows", arch: "amd64", tools: tools("virsh")}
	if c := find(t, finish("libvirt", false, checkRemote(h, "libvirt", goodProbe())), "host-os"); c.Status != StatusFail {
		t.Errorf("host-os = %+v", c)
	}
}

func TestRemoteNotConfiguredHints(t *testing.T) {
	for kind, want := range map[string]string{config.BackendProxmox: "BACKROOM_PROXMOX_URL", config.BackendLibvirt: "BACKROOM_LIBVIRT_URI"} {
		b := finish(kind, false, checkRemote(linuxHost(), kind, RemoteProbe{}))
		c := find(t, b, "settings")
		if b.Ready || !strings.Contains(c.Hint, want) {
			t.Errorf("%s: %+v", kind, c)
		}
	}
}

func TestConfigRemoteBackend(t *testing.T) {
	h := linuxHost()
	h.remotes[config.BackendProxmox] = goodProbe()
	c := cfgFor("proxmox")
	r := RunConfig(context.Background(), h, c, bundle("linux", "amd64", "qcow2", false))
	if !r.Ready || r.Backends[0].Name != "proxmox" || r.Config.BackendFrom != "config" {
		t.Fatalf("%+v", r)
	}
	if ib := find(t, r.Backends[0], "image-backend"); ib.Status != StatusOK {
		t.Errorf("image-backend = %+v", ib)
	}
	// The remote drivers are offered on every OS, even one with no local backend.
	h = &fakeHost{os: "plan9", arch: "amd64", tools: tools(), remotes: map[string]RemoteProbe{config.BackendProxmox: goodProbe()}}
	if r := RunConfig(context.Background(), h, c, bundle("linux", "amd64", "qcow2", false)); !r.Ready {
		t.Errorf("proxmox on an OS with no local backend: %+v", r)
	}
	for name, img := range map[string]ImageInfo{
		"kernel only": bundle("linux", "amd64", "", false),
		"vhdx":        bundle("linux", "amd64", "vhdx", false),
		"arm64":       bundle("linux", "arm64", "qcow2", false),
	} {
		if name == "kernel only" {
			img.Manifest.Disk = ""
		}
		r := RunConfig(context.Background(), h, c, img)
		if r.Ready {
			t.Errorf("%s: should not be ready: %+v", name, r.Backends[0].Checks)
		}
		if ib := find(t, r.Backends[0], "image-backend"); ib.Status != StatusFail || !strings.Contains(ib.Hint, "qcow2 or raw") {
			t.Errorf("%s: image-backend = %+v", name, ib)
		}
	}
}

func TestSystemHostRemoteNotConfigured(t *testing.T) {
	for _, k := range []string{"BACKROOM_PROXMOX_URL", "BACKROOM_LIBVIRT_URI", remote.EnvCredentials} {
		t.Setenv(k, "")
	}
	for _, kind := range []string{config.BackendProxmox, config.BackendLibvirt} {
		if p := (SystemHost{}).Remote(context.Background(), kind); p.Configured || p.Err != nil {
			t.Errorf("%s probe = %+v", kind, p)
		}
	}
	t.Setenv("BACKROOM_PROXMOX_URL", "https://pve.invalid:8006")
	if p := (SystemHost{}).Remote(context.Background(), config.BackendProxmox); p.Err == nil || p.Configured {
		t.Errorf("incomplete settings = %+v", p)
	}
}

func TestSystemHostRemoteUnreachable(t *testing.T) {
	t.Setenv("BACKROOM_PROXMOX_URL", "https://127.0.0.1:1")
	t.Setenv("BACKROOM_PROXMOX_TOKEN_ID", "u@pve!t")
	t.Setenv("BACKROOM_PROXMOX_TOKEN_SECRET", "s3cret-value")
	t.Setenv("BACKROOM_PROXMOX_NODE", "pve")
	t.Setenv("BACKROOM_PROXMOX_STORAGE", "local-lvm")
	t.Setenv(remote.EnvCredentials, "")
	p := (SystemHost{}).Remote(context.Background(), config.BackendProxmox)
	if !p.Configured || p.CheckErr == nil || p.Origin != "environment" {
		t.Fatalf("probe = %+v", p)
	}
	if strings.Contains(p.CheckErr.Error(), "s3cret-value") {
		t.Errorf("the secret leaked into %v", p.CheckErr)
	}
}

func kernelBundle(cmdline string) ImageInfo {
	return ImageInfo{Kind: ImageBundle, Manifest: &image.Manifest{Schema: 1, Arch: "amd64", Kernel: "vmlinuz", Initrd: "initrd.img", Cmdline: cmdline}}
}

func TestKernelOnlyBundleOnRemote(t *testing.T) {
	h := linuxHost()
	h.remotes[config.BackendProxmox] = goodProbe()
	h.remotes[config.BackendLibvirt] = goodProbe()

	t.Run("proxmox says why it cannot", func(t *testing.T) {
		r := RunConfig(context.Background(), h, cfgFor("proxmox"), kernelBundle("console=tty0"))
		if r.Ready {
			t.Fatal("a kernel-only bundle must not be ready on proxmox")
		}
		ib := find(t, r.Backends[0], "image-backend")
		if ib.Status != StatusFail {
			t.Fatalf("image-backend = %+v", ib)
		}
		for _, want := range []string{"args", "root@pam", "API token"} {
			if !strings.Contains(ib.Detail, want) {
				t.Errorf("detail lacks %q: %q", want, ib.Detail)
			}
		}
		if !strings.Contains(ib.Hint, "linux-amd64-disk-image") {
			t.Errorf("hint = %q", ib.Hint)
		}
	})
	t.Run("libvirt boots it", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("the libvirt driver needs a pty, so a Windows host is never ready")
		}
		r := RunConfig(context.Background(), h, cfgFor("libvirt"), kernelBundle("console=tty0"))
		if !r.Ready {
			t.Fatalf("not ready: %+v", r.Backends[0].Checks)
		}
		if ib := find(t, r.Backends[0], "image-backend"); ib.Status != StatusOK {
			t.Errorf("image-backend = %+v", ib)
		}
	})
	t.Run("a console on the agent port is caught", func(t *testing.T) {
		r := RunConfig(context.Background(), h, cfgFor("libvirt"), kernelBundle("console=ttyS0,115200"))
		ib := find(t, r.Backends[0], "image-backend")
		if r.Ready || ib.Status != StatusFail || !strings.Contains(ib.Detail, "console=tty0") {
			t.Errorf("ready %v, image-backend = %+v", r.Ready, ib)
		}
	})
	t.Run("the host report states the kernel-boot capability", func(t *testing.T) {
		r := Run(context.Background(), h)
		got := map[string]Check{}
		for _, b := range r.Backends {
			if b.Name == config.BackendProxmox || b.Name == config.BackendLibvirt {
				got[b.Name] = find(t, b, "kernel-boot")
			}
		}
		if c := got[config.BackendLibvirt]; c.Status != StatusOK {
			t.Errorf("libvirt kernel-boot = %+v", c)
		}
		c := got[config.BackendProxmox]
		if c.Status == StatusOK || c.Required || !strings.Contains(c.Detail, "root@pam") {
			t.Errorf("proxmox kernel-boot = %+v", c)
		}
	})
}

func TestConfigRemoteWindowsAndArm64(t *testing.T) {
	h := linuxHost()
	h.remotes[config.BackendProxmox] = goodProbe()
	h.remotes[config.BackendLibvirt] = goodProbe()
	ctx := context.Background()

	r := RunConfig(ctx, h, cfgFor("proxmox"), bundle("windows", "amd64", "qcow2", false))
	if !r.Ready {
		t.Fatalf("windows on proxmox: %+v", r.Backends[0].Checks)
	}
	if g := find(t, r.Backends[0], "guest-support"); g.Status != StatusOK || !strings.Contains(g.Detail, "windows/amd64") {
		t.Errorf("guest-support = %+v", g)
	}
	h.guestErr = map[string]error{config.BackendProxmox: errors.New("node \"pve\" offers no q35 machine type")}
	r = RunConfig(ctx, h, cfgFor("proxmox"), bundle("windows", "amd64", "qcow2", false))
	if r.Ready {
		t.Fatal("a hypervisor that cannot run Windows is ready")
	}
	if g := find(t, r.Backends[0], "guest-support"); g.Status != StatusFail || !strings.Contains(g.Hint, "pve-edk2-firmware") {
		t.Errorf("guest-support = %+v", g)
	}

	// arm64 runs on libvirt, not on proxmox.
	if r := RunConfig(ctx, h, cfgFor("libvirt"), bundle("linux", "arm64", "raw", false)); !r.Ready {
		t.Errorf("arm64 on libvirt: %+v", r.Backends[0].Checks)
	}
	r = RunConfig(ctx, h, cfgFor("proxmox"), bundle("linux", "arm64", "raw", false))
	if ib := find(t, r.Backends[0], "image-backend"); r.Ready || !strings.Contains(ib.Detail, "linux/arm64") {
		t.Errorf("arm64 on proxmox: %+v", ib)
	}
	r = RunConfig(ctx, h, cfgFor("libvirt"), bundle("windows", "arm64", "qcow2", false))
	if ib := find(t, r.Backends[0], "image-backend"); r.Ready || !strings.Contains(ib.Detail, "Windows arm64") {
		t.Errorf("windows arm64 on libvirt: %+v", ib)
	}
	h.guestErr = map[string]error{config.BackendLibvirt: errors.New("no UEFI firmware")}
	r = RunConfig(ctx, h, cfgFor("libvirt"), bundle("windows", "amd64", "qcow2", false))
	if g := find(t, r.Backends[0], "guest-support"); r.Ready || !strings.Contains(g.Hint, "swtpm") {
		t.Errorf("libvirt guest-support = %+v", g)
	}

	// A node that gives an API token no serial console refuses every guest, a
	// Linux amd64 one too, and the fix is on the node.
	h.guestErr = map[string]error{config.BackendProxmox: fmt.Errorf("node %q: %w", "pve", remote.ErrTokenConsole)}
	r = RunConfig(ctx, h, cfgFor("proxmox"), bundle("linux", "amd64", "qcow2", false))
	if g := find(t, r.Backends[0], "guest-support"); r.Ready || g.Status != StatusFail || !strings.Contains(g.Hint, "pve-xtermjs") {
		t.Errorf("guest-support = %+v", g)
	}
	h.guestErr = nil
	if r = RunConfig(ctx, h, cfgFor("proxmox"), bundle("linux", "amd64", "qcow2", false)); !r.Ready {
		t.Errorf("linux/amd64 on a good node: %+v", r.Backends[0].Checks)
	}
	// An unreachable host is not asked again, about the guest or by the questions
	// of up.
	h.finds, h.preflights = nil, nil
	h.remotes[config.BackendProxmox] = RemoteProbe{Configured: true, CheckErr: errors.New("connection refused")}
	r = RunConfig(ctx, h, cfgFor("proxmox"), bundle("windows", "amd64", "qcow2", false))
	for _, c := range r.Backends[0].Checks {
		if c.Name == "guest-support" {
			t.Errorf("asked an unreachable hypervisor: %+v", c)
		}
	}
	if len(h.finds)+len(h.preflights) != 0 {
		t.Error("asked the backends although the definition's own one does not answer")
	}
}

func TestSystemHostRemoteGuest(t *testing.T) {
	for _, k := range []string{"BACKROOM_PROXMOX_URL", "BACKROOM_LIBVIRT_URI", remote.EnvCredentials} {
		t.Setenv(k, "")
	}
	if err := (SystemHost{}).RemoteGuest(context.Background(), config.BackendProxmox, "windows", "amd64"); err == nil {
		t.Error("an unconfigured host answered")
	}
	t.Setenv("BACKROOM_PROXMOX_URL", "https://127.0.0.1:1")
	t.Setenv("BACKROOM_PROXMOX_TOKEN_ID", "u@pve!t")
	t.Setenv("BACKROOM_PROXMOX_TOKEN_SECRET", "s3cret-value")
	t.Setenv("BACKROOM_PROXMOX_NODE", "pve")
	t.Setenv("BACKROOM_PROXMOX_STORAGE", "local-lvm")
	t.Setenv("BACKROOM_PROXMOX_INSECURE", "1")
	err := (SystemHost{}).RemoteGuest(context.Background(), config.BackendProxmox, "windows", "amd64")
	if err == nil || strings.Contains(err.Error(), "s3cret-value") {
		t.Errorf("unreachable host: %v", err)
	}
}

func TestRemoteProxmoxControlHintNamesImportStorages(t *testing.T) {
	p := goodProbe()
	p.CheckErr = errors.New(`import working storage "local" does not allow content type "images"`)
	b := finish(config.BackendProxmox, false, checkRemote(linuxHost(), config.BackendProxmox, p))
	c := find(t, b, "control-plane")
	for _, want := range []string{"Datastore.AllocateTemplate", "BACKROOM_PROXMOX_IMPORT_WORKING_STORAGE", "Import content type"} {
		if c.Status != StatusFail || !strings.Contains(c.Hint, want) {
			t.Errorf("control-plane = %+v, want hint with %q", c, want)
		}
	}
}
