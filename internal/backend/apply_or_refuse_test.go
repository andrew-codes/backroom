//go:build linux || darwin

package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/remote"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// driverCase is one driver with one kind of guest, and which settings it
// applies. What it does not apply it must refuse.
type driverCase struct {
	driver, guest string
	size          bool // display.width and display.height
	scale2        bool // display.scale: 2
	owner         bool // owner of a copy mount
	setup         func(t *testing.T) driverUnderTest
}

type driverUnderTest struct {
	b    Backend
	spec CreateSpec
	home string // the driver's state directory
	// calls is what the driver asked of its hypervisor so far. The drivers
	// that run no program before they write their state leave it nil.
	calls func() []string
}

// namedDesktop is the fake desktop hypervisor under a real driver's name.
type namedDesktop struct {
	*fakeDesktop
	name string
}

func (d namedDesktop) Name() string { return d.name }

func driverCases() []driverCase {
	qemuCase := func(guest string, size, owner bool, img func(*testing.T) string) driverCase {
		return driverCase{config.BackendQEMU, guest, size, false, owner, func(t *testing.T) driverUnderTest {
			fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
			fakeBin(t, "qemu-system-x86_64", `exit 0`)
			fakeOVMF(t)
			b := newTestBackend(t)
			return driverUnderTest{b: b, home: b.home, spec: CreateSpec{ImagePath: img(t), Config: winAMD64Config("web", 4*config.GiB)}}
		}}
	}
	hypervCase := func(guest, manifest string, owner bool) driverCase {
		return driverCase{config.BackendHyperV, guest, true, false, owner, func(t *testing.T) driverUnderTest {
			b, f := newTestHyperV(t, deadDial)
			s := hvSpec(t, "web")
			s.ImagePath = vhdxImage(t, manifest)
			return driverUnderTest{b: b, home: b.home, spec: s, calls: func() []string { return f.calls }}
		}}
	}
	desktopCase := func(driver, guest, manifest string, owner bool) driverCase {
		return driverCase{driver, guest, false, false, owner, func(t *testing.T) driverUnderTest {
			b, f := newTestDesktop(t, deadDial)
			b.ctl = namedDesktop{f, driver}
			s := dtSpec(t, "web")
			s.ImagePath = vmdkImage(t, manifest)
			return driverUnderTest{b: b, home: b.home, spec: s, calls: func() []string { return f.calls }}
		}}
	}
	remoteCase := func(kind, guest, manifest string, owner bool) driverCase {
		return driverCase{kind, guest, false, false, owner, func(t *testing.T) driverUnderTest {
			f := newFakeRemoteHost()
			f.kind = kind
			b := newTestRemoteBackend(t.TempDir(), f, "ann", 0)
			s := rSpec(t, "web")
			s.ImagePath = qcowImage(t, manifest)
			return driverUnderTest{b: b, home: b.home, spec: s, calls: func() []string { return f.calls }}
		}}
	}
	windows := func(manifest string) string {
		return strings.Replace(manifest, `"schema":1`, `"schema":1,"os":"windows"`, 1)
	}

	return []driverCase{
		qemuCase("linux amd64", true, true, testBundle),
		qemuCase("linux arm64", true, true, func(t *testing.T) string {
			return bundle(t, directManifest, map[string]string{"vmlinux": "k", "initrd.img": "i"})
		}),
		qemuCase("windows amd64", false, false, windowsAMD64Bundle),
		qemuCase("windows arm64", false, false, func(t *testing.T) string { return windowsBundle(t, true) }),
		{config.BackendVZ, "macos", true, true, false, func(t *testing.T) driverUnderTest {
			v, _ := fixture(t, true)
			return driverUnderTest{b: v, home: v.store.Root, spec: spec("web")}
		}},
		{config.BackendVZ, "linux arm64", true, false, false, func(t *testing.T) driverUnderTest {
			v, _ := fixture(t, true)
			img := bundle(t, directManifest, map[string]string{"vmlinux": "k", "initrd.img": "i"})
			return driverUnderTest{b: v, home: v.store.Root, spec: linuxSpec("web", img)}
		}},
		hypervCase("linux amd64", vhdxManifest, true),
		hypervCase("windows amd64", windows(vhdxManifest), false),
		{config.BackendContainer, "linux", false, false, true, func(t *testing.T) driverUnderTest {
			home := t.TempDir()
			f := newFakeCLI()
			return driverUnderTest{b: newContainerBackend(f, home), home: home, spec: CreateSpec{Config: testContainerConfig("web")},
				calls: func() []string {
					var out []string
					for _, c := range f.calls {
						out = append(out, strings.Join(c, " "))
					}
					return out
				}}
		}},
		{config.BackendFirecracker, "linux", false, false, true, func(t *testing.T) driverUnderTest {
			r := newFCRig(t)
			return driverUnderTest{b: r, home: r.home, spec: fcSpec(t, "web", goodBundle(t))}
		}},
		{config.BackendWSL2, "linux amd64", false, false, true, func(t *testing.T) driverUnderTest {
			b, f, _ := newTestWSL2(t)
			return driverUnderTest{b: b, home: b.home, spec: wslSpec(t, "web"), calls: func() []string { return f.calls }}
		}},
		{config.BackendUTM, "linux arm64", false, false, true, func(t *testing.T) driverUnderTest {
			b, f, _ := newTestUTM(t)
			return driverUnderTest{b: b, home: b.home, spec: utmSpec(t, "web"), calls: func() []string { return f.calls }}
		}},
		desktopCase(config.BackendVirtualBox, "linux amd64", vmdkManifest, true),
		desktopCase(config.BackendVirtualBox, "windows amd64", windows(vmdkManifest), false),
		desktopCase(config.BackendVMware, "linux amd64", vmdkManifest, true),
		desktopCase(config.BackendVMware, "windows amd64", windows(vmdkManifest), false),
		remoteCase(remote.KindProxmox, "linux amd64", qcowManifest, true),
		remoteCase(remote.KindProxmox, "windows amd64", windows(qcowManifest), false),
		remoteCase(remote.KindLibvirt, "linux amd64", qcowManifest, true),
		remoteCase(remote.KindLibvirt, "windows amd64", windows(qcowManifest), false),
	}
}

// A backend applies a display setting or the owner of a copy mount, or refuses
// the definition before it creates anything; it never ignores one. The rule is
// agent-docs/decisions/0029-pause-resume-and-display.md for display and
// docs/concepts/config-versus-image.md for what each driver applies. Every
// driver and guest meets every combination of size, scale and owner.
func TestEveryDriverAppliesOrRefusesDisplayAndOwner(t *testing.T) {
	const width, height, owner = 1024, 768, "builder"
	covered := map[string]bool{}
	for _, dc := range driverCases() {
		covered[dc.driver] = true
		for _, size := range []bool{false, true} {
			for scale := 0; scale <= 2; scale++ {
				for _, owned := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/size=%t,scale=%d,owner=%t", dc.driver, dc.guest, size, scale, owned), func(t *testing.T) {
						d := dc.setup(t)
						c := &d.spec.Config
						c.Display.Scale = scale
						if size {
							c.Display.Width, c.Display.Height = width, height
						}
						m := config.Mount{Source: t.TempDir(), Target: "/opt/app", Mode: config.MountCopy}
						if owned {
							m.Owner = owner
						}
						c.Mounts = []config.Mount{m}

						before := tree(t, d.home)
						_, err := d.b.Create(context.Background(), d.spec)

						badDisplay := size && !dc.size || scale == 2 && !dc.scale2
						badOwner := owned && !dc.owner
						if !badDisplay && !badOwner {
							if err != nil {
								t.Fatalf("refused settings the driver applies: %v", err)
							}
							rec := savedRecord(t, d.home)
							if size && (!holds(rec, "width", float64(width)) || !holds(rec, "height", float64(height))) {
								t.Errorf("created without keeping the %dx%d size: %v", width, height, rec)
							}
							if owned && !holds(rec, "owner", owner) {
								t.Errorf("created without keeping the owner: %v", rec)
							}
							return
						}
						if err == nil {
							t.Fatal("created the VM and ignored a setting the driver cannot apply")
						}
						if badDisplay && (!errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "display.")) {
							t.Errorf("err = %v, want ErrNotSupported naming the display field", err)
						}
						if !badDisplay && !strings.Contains(err.Error(), "owner") {
							t.Errorf("err = %v, want it to name owner", err)
						}
						if after := tree(t, d.home); !slices.Equal(before, after) {
							t.Errorf("a refused create changed the state directory:\nbefore %v\nafter  %v", before, after)
						}
						if d.calls != nil && len(d.calls()) != 0 {
							t.Errorf("a refused create reached the hypervisor: %v", d.calls())
						}
					})
				}
			}
		}
	}
	for _, name := range config.Backends {
		if !covered[name] {
			t.Errorf("the %s driver has no row in driverCases", name)
		}
	}
}

// Doctor answers with CheckDefinition what the drivers refuse at create, so for
// every driver and guest the two must give the same verdict in the same words.
// See agent-docs/decisions/0055-doctor-asks-what-up-asks.md.
func TestEveryDriverRefusesWhatCheckDefinitionRefuses(t *testing.T) {
	port := func(proto string) config.Port {
		return config.Port{Host: config.Single(18080), Guest: config.Single(80), Protocol: proto}
	}
	variants := map[string]func(t *testing.T, c *config.Config){
		"as is":        func(*testing.T, *config.Config) {},
		"tcp port":     func(_ *testing.T, c *config.Config) { c.Ports = []config.Port{port("tcp")} },
		"udp port":     func(_ *testing.T, c *config.Config) { c.Ports = []config.Port{port("udp")} },
		"network none": func(_ *testing.T, c *config.Config) { c.Network.Mode = config.NetworkNone },
		"share mount": func(t *testing.T, c *config.Config) {
			c.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/w", Mode: config.MountShare}}
		},
		"share of a missing directory": func(t *testing.T, c *config.Config) {
			c.Mounts = []config.Mount{{Source: filepath.Join(t.TempDir(), "gone"), Target: "/w", Mode: config.MountShare}}
		},
		"copy of a missing directory": func(t *testing.T, c *config.Config) {
			c.Mounts = []config.Mount{{Source: filepath.Join(t.TempDir(), "gone"), Target: "/w", Mode: config.MountCopy}}
		},
		"comma in a share target": func(t *testing.T, c *config.Config) {
			c.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/a,b", Mode: config.MountShare}}
		},
		"sh step": func(_ *testing.T, c *config.Config) {
			c.Provision = []config.Provision{{Name: "p", Run: "true", Shell: config.ShellSh}}
		},
		"cmd step": func(_ *testing.T, c *config.Config) {
			c.Provision = []config.Provision{{Name: "p", Run: "ver", Shell: config.ShellCmd}}
		},
		"display size": func(_ *testing.T, c *config.Config) { c.Display.Width, c.Display.Height = 1024, 768 },
		"scale 2":      func(_ *testing.T, c *config.Config) { c.Display.Scale = 2 },
		"owner of a copy mount": func(t *testing.T, c *config.Config) {
			c.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/w", Mode: config.MountCopy, Owner: "builder"}}
		},
		"one cpu and 1GiB": func(_ *testing.T, c *config.Config) {
			c.Resources.CPUs, c.Resources.Memory = 1, config.GiB
		},
	}
	for _, dc := range driverCases() {
		for name, change := range variants {
			t.Run(dc.driver+"/"+dc.guest+"/"+name, func(t *testing.T) {
				d := dc.setup(t)
				change(t, &d.spec.Config)
				want := FirstDefinitionError(dc.driver, guestOf(t, d), d.spec.Config)
				_, err := d.b.Create(context.Background(), d.spec)
				if (err == nil) != (want == nil) || err != nil && err.Error() != want.Error() {
					t.Errorf("Create = %v\nCheckDefinition = %v", err, want)
				}
			})
		}
	}
}

// guestOf reads the guest of a driver case from its image, as doctor does.
func guestOf(t *testing.T, d driverUnderTest) Guest {
	t.Helper()
	if v, ok := d.b.(*vz); ok && d.spec.ImagePath == "" {
		var img vzstore.Image
		dir := v.store.ImageDir(d.spec.Config.Image.Name, d.spec.Config.Image.Tag)
		if err := vzstore.ReadJSON(filepath.Join(dir, vzstore.ImageFile), &img); err != nil {
			t.Fatal(err)
		}
		return MacOSGuest(img)
	}
	if d.spec.ImagePath == "" {
		return ContainerGuest()
	}
	m, err := image.LoadManifest(d.spec.ImagePath)
	if err != nil {
		t.Fatal(err)
	}
	return BundleGuest(m)
}

// tree lists everything below dir.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		out = append(out, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// savedRecord is the one VM record a driver wrote below home. It is the only
// thing a later start reads, so a setting that is not in it is lost.
func savedRecord(t *testing.T, home string) any {
	t.Helper()
	var found []string
	for _, p := range tree(t, home) {
		if n := filepath.Base(p); n == "vm.json" || n == "spec.json" {
			found = append(found, p)
		}
	}
	if len(found) != 1 {
		t.Fatalf("records below %s: %v, want one", home, found)
	}
	data, err := os.ReadFile(found[0])
	if err != nil {
		t.Fatal(err)
	}
	var rec any
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// holds says whether key has the value want anywhere in a decoded record.
func holds(v any, key string, want any) bool {
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			if k == key && e == want || holds(e, key, want) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, func(e any) bool { return holds(e, key, want) })
	}
	return false
}

// A yes from PreflightStart lets `up` go on, and doctor repeats it, so each
// driver answers for what its own Create or Start would refuse: a host port it
// binds itself and a name it shares with VMs backroom did not make.
func TestEveryDriverPreflightsPortsAndNames(t *testing.T) {
	bindsPorts := []string{config.BackendQEMU, config.BackendVZ, config.BackendFirecracker, config.BackendProxmox, config.BackendLibvirt}
	sharesNames := []string{config.BackendHyperV, config.BackendContainer, config.BackendWSL2, config.BackendVirtualBox, config.BackendVMware, config.BackendProxmox, config.BackendLibvirt}
	ctx := context.Background()
	for _, dc := range driverCases() {
		t.Run(dc.driver+"/"+dc.guest, func(t *testing.T) {
			d := dc.setup(t)
			p, ok := d.b.(StartPreflighter)
			if !ok {
				if dc.driver != config.BackendUTM {
					t.Fatal("the driver answers nothing before create")
				}
				return
			}
			busy, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			port := config.Port{Host: config.Single(busy.Addr().(*net.TCPAddr).Port), Guest: config.Single(80)}
			d.spec.Config.Ports = []config.Port{port}
			before := tree(t, d.home)

			err = p.PreflightStart(ctx, d.spec)
			if slices.Contains(bindsPorts, dc.driver) != (err != nil) {
				t.Errorf("with the port taken: %v", err)
			}
			var bind *net.OpError
			if err != nil && (!errors.As(err, &bind) || !strings.Contains(err.Error(), port.Host.String())) {
				t.Errorf("err = %v, want the bind error naming port %s", err, port.Host)
			}
			_ = busy.Close()
			if err := p.PreflightStart(ctx, d.spec); err != nil {
				t.Errorf("with the port free: %v", err)
			}
			again, err := net.Listen("tcp", busy.Addr().String())
			if err != nil {
				t.Fatalf("the preflight kept the port: %v", err)
			}
			_ = again.Close()
			if after := tree(t, d.home); !slices.Equal(before, after) {
				t.Errorf("the preflight changed the state directory:\nbefore %v\nafter  %v", before, after)
			}

			if !slices.Contains(sharesNames, dc.driver) {
				return
			}
			d.spec.Config.Ports = nil
			if _, err := d.b.Create(ctx, d.spec); err != nil {
				t.Fatal(err)
			}
			if err := p.PreflightStart(ctx, d.spec); !errors.Is(err, ErrExists) {
				t.Errorf("with the name taken: %v, want ErrExists", err)
			}
		})
	}
}
